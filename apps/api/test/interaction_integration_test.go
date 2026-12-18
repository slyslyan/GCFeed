package test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	applicationinteraction "GCFeed/internal/application/interaction"
	domaininteraction "GCFeed/internal/domain/interaction"
	domainvideo "GCFeed/internal/domain/video"
	infracache "GCFeed/internal/infra/cache"
	infrainteraction "GCFeed/internal/infra/persistence/interaction"
	"GCFeed/internal/infra/persistence/migration"
	infravideo "GCFeed/internal/infra/persistence/video"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// 与曝光测试相同，只有显式指定测试 DSN 时才创建独立的临时库。
func actionTestDB(t *testing.T) (*gorm.DB, int64) {
	t.Helper()
	if os.Getenv("GCFEED_TEST_MYSQL_DSN") == "" {
		t.Skip("set GCFEED_TEST_MYSQL_DSN for MySQL tests")
	}
	cfg, err := mysqldriver.ParseDSN(os.Getenv("GCFEED_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = ""
	cfg.ParseTime = true
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := fmt.Sprintf("gcfeed_action_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	})
	cfg.DBName = name
	db, err := gorm.Open(gormmysql.Open(cfg.FormatDSN()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&infravideo.VideoModel{}, &infravideo.VideoStatModel{}, &infrainteraction.ActionModel{}); err != nil {
		t.Fatal(err)
	}
	id := time.Now().UnixMicro()
	if err := db.Create(&infravideo.VideoModel{ID: id, AuthorID: 99, Status: domainvideo.StatusPublished}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&infravideo.VideoStatModel{VideoID: id}).Error; err != nil {
		t.Fatal(err)
	}
	return db, id
}

func TestActionConcurrentFirstWritesOnDifferentVideos(t *testing.T) {
	db, id := actionTestDB(t)
	if err := db.Create(&infravideo.VideoModel{ID: id + 1, AuthorID: 99, Status: domainvideo.StatusPublished}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&infravideo.VideoStatModel{VideoID: id + 1}).Error; err != nil {
		t.Fatal(err)
	}

	// 在空行为表中，让两个事务都查空后再插入。若对不存在的行做 FOR UPDATE，
	// InnoDB 在默认的 REPEATABLE READ 下可能锁住同一索引间隙，导致插入死锁。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bothRead := make(chan struct{})
	var reads atomic.Int32
	if err := db.Callback().Query().After("gorm:query").Register("test:both_actions_missing", func(tx *gorm.DB) {
		if tx.Statement.Table != "interaction_action" || !errors.Is(tx.Error, gorm.ErrRecordNotFound) {
			return
		}
		if reads.Add(1) == 2 {
			close(bothRead)
		}
		select {
		case <-bothRead:
		case <-ctx.Done():
			tx.AddError(ctx.Err())
		}
	}); err != nil {
		t.Fatal(err)
	}

	repo := infrainteraction.New(db)
	var wg sync.WaitGroup
	for i, kind := range []string{domaininteraction.ActionTypeLike, domaininteraction.ActionTypeFavorite} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, count, delta, err := repo.SetAction(ctx, int64(i+1), id+int64(i), kind, true, "", 1)
			if err != nil || count != 1 || delta != 1 {
				t.Errorf("first %s: count=%d delta=%d err=%v", kind, count, delta, err)
			}
		}()
	}
	wg.Wait()
	if reads.Load() != 2 {
		t.Fatalf("expected two concurrent misses, got %d", reads.Load())
	}
}

func TestActionOrderedTransaction(t *testing.T) {
	db, id := actionTestDB(t)
	repo := infrainteraction.New(db)
	ctx := context.Background()
	const like = domaininteraction.ActionTypeLike
	// 并行投递重复、乱序事件。奇数版本点赞，偶数版本取消，所有用户最终都应为取消态。
	var wg sync.WaitGroup
	for user := int64(1); user <= 4; user++ {
		for _, v := range []int64{1, 3, 2, 3, 4, 2, 1} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, _, err := repo.SetAction(ctx, user, id, like, v%2 == 1, fmt.Sprint(v), v); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	for user := int64(1); user <= 4; user++ {
		snapshot, err := repo.GetActionSnapshot(ctx, user, id, like)
		if err != nil || snapshot.Status != domaininteraction.ActionStatusCanceled || snapshot.LikeCount != 0 || snapshot.Version != 4 || snapshot.NextVersion <= 4 {
			t.Fatalf("user %d: snapshot %+v err=%v", user, snapshot, err)
		}
	}
	// 让统计落库失败，验证行为记录也被回滚。
	if err := db.Where("video_id = ?", id).Delete(&infravideo.VideoStatModel{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := repo.SetAction(ctx, 1, id, like, true, "5", 5); err == nil {
		t.Fatal("missing stat must abort the transaction")
	}
	worker := applicationinteraction.NewActionWorker(repo, nil, nil)
	event := &applicationinteraction.ActionChangedEvent{UserID: 1, VideoID: id, ActionType: like, Active: true, Version: 5}
	if err := worker.HandleActionChanged(ctx, event); err == nil {
		t.Fatal("missing stat on a published video should be retried")
	}
	var row infrainteraction.ActionModel
	if err := db.Where("user_id = ?", 1).Take(&row).Error; err != nil || row.Version != 4 || row.Status != domaininteraction.ActionStatusCanceled {
		t.Fatalf("rollback %+v, %v", row, err)
	}
	if err := db.Model(&infravideo.VideoModel{}).Where("id = ?", id).Update("status", domainvideo.StatusDeleted).Error; err != nil {
		t.Fatal(err)
	}
	if err := worker.HandleActionChanged(ctx, event); err != nil {
		t.Fatalf("deleted video should not be requeued: %v", err)
	}
}

type uncertainActionPublisher struct {
	event *applicationinteraction.ActionChangedEvent
}

func (p *uncertainActionPublisher) PublishActionChanged(_ context.Context, e *applicationinteraction.ActionChangedEvent) error {
	p.event = e
	return errors.New("lost publisher confirmation")
}

func TestActionCacheLossAndFallback(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for Redis tests")
	}
	db, id := actionTestDB(t)
	repo := infrainteraction.New(db)
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	cache := infracache.NewFeedCache(client)
	queue := newMemoryActionPipeline()
	svc := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(cache, queue))
	worker := applicationinteraction.NewActionWorker(repo, queue, cache)
	key := fmt.Sprintf("video:stat:v2:%d", id)
	defer client.Del(ctx, key)
	const like = domaininteraction.ActionTypeLike
	if _, err := svc.Like(ctx, 42, id, "A"); err != nil {
		t.Fatal(err)
	}
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	// 尚未消费就丢失缓存，取消也要留下较新版本，避免迟到的点赞复活。
	if _, err := svc.Unlike(ctx, 42, id, "B"); err != nil {
		t.Fatal(err)
	}
	if len(queue.events) != 2 || queue.events[1].Version <= queue.events[0].Version {
		t.Fatal("missing newer cancellation")
	}
	for _, i := range []int{1, 0, 1} {
		if err := worker.HandleActionChanged(ctx, queue.events[i]); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := repo.GetActionSnapshot(ctx, 42, id, like)
	if err != nil || snap.Status != domaininteraction.ActionStatusCanceled || snap.LikeCount != 0 {
		t.Fatalf("unexpected snapshot %+v, %v", snap, err)
	}
	// 模拟消息已入队但发布方没有收到确认。同步落库和迟到消息共享同一版本。
	pub := &uncertainActionPublisher{}
	fallback := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(cache, pub))
	if got, err := fallback.Like(ctx, 42, id, "C"); err != nil || !got.Active || got.LikeCount != 1 {
		t.Fatalf("fallback %+v, %v", got, err)
	}
	if pub.event == nil {
		t.Fatal("expected publish attempt")
	}
	if err := worker.HandleActionChanged(ctx, pub.event); err != nil {
		t.Fatal(err)
	}
	snap, err = repo.GetActionSnapshot(ctx, 42, id, like)
	if err != nil || snap.Version != pub.event.Version || snap.LikeCount != 1 || snap.Status != domaininteraction.ActionStatusActive {
		t.Fatalf("double count %+v, %v", snap, err)
	}
	if got, err := svc.Unlike(ctx, 42, id, "D"); err != nil || got.Active || got.LikeCount != 0 {
		t.Fatalf("cold unlike %+v, %v", got, err)
	}
	if err := worker.HandleActionChanged(ctx, queue.events[2]); err != nil {
		t.Fatal(err)
	}
	if err := worker.HandleActionChanged(ctx, pub.event); err != nil {
		t.Fatal(err)
	}
	snap, err = repo.GetActionSnapshot(ctx, 42, id, like)
	if err != nil || snap.LikeCount != 0 || snap.Status != domaininteraction.ActionStatusCanceled {
		t.Fatalf("stale retry %+v, %v", snap, err)
	}
}

// 临时库回到旧表结构，检查自动迁移保留已有点赞，且 API 和 Worker 可重复执行。
func TestActionUpgrade(t *testing.T) {
	db, id := actionTestDB(t)
	if err := db.Exec("ALTER TABLE interaction_action DROP COLUMN action_version").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO interaction_action(user_id,video_id,action_type,status,created_at,updated_at) VALUES(42,?,'LIKE',1,NOW(),NOW())", id).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE video_stat SET like_count=1 WHERE video_id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migration.AutoMigrate(db); err != nil {
			t.Fatal(err)
		}
	}
	repo := infrainteraction.New(db)
	ctx := context.Background()
	got, err := repo.GetActionSnapshot(ctx, 42, id, "LIKE")
	if err != nil || got.LikeCount != 1 || got.Version != 0 || got.Status != 1 {
		t.Fatal(got, err)
	}
	a, n, d, err := repo.SetAction(ctx, 42, id, "LIKE", false, "new", got.NextVersion)
	if err != nil || a.Active() || n != 0 || d != -1 {
		t.Fatal(a, n, d, err)
	}
}
