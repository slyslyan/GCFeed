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
	applicationmessage "GCFeed/internal/application/message"
	domaininteraction "GCFeed/internal/domain/interaction"
	domainvideo "GCFeed/internal/domain/video"
	infracache "GCFeed/internal/infra/cache"
	infraaccount "GCFeed/internal/infra/persistence/account"
	infrainteraction "GCFeed/internal/infra/persistence/interaction"
	inframessage "GCFeed/internal/infra/persistence/message"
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
			_, count, delta, err := repo.SetAction(ctx, int64(i+1), id+int64(i), kind, true, "")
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

func TestActionTransaction(t *testing.T) {
	db, id := actionTestDB(t)
	repo := infrainteraction.New(db)
	ctx := context.Background()
	const like = domaininteraction.ActionTypeLike
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, count, _, err := repo.SetAction(ctx, 1, id, like, true, "A"); err != nil || count != 1 {
				t.Errorf("duplicate: count=%d err=%v", count, err)
			}
		}()
	}
	wg.Wait()
	if _, count, delta, err := repo.SetAction(ctx, 1, id, like, false, "B"); err != nil || count != 0 || delta != -1 {
		t.Fatalf("unlike: count=%d delta=%d err=%v", count, delta, err)
	}
	// 让统计落库失败，验证行为记录也被回滚。
	if err := db.Where("video_id = ?", id).Delete(&infravideo.VideoStatModel{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := repo.SetAction(ctx, 1, id, like, true, "C"); err == nil {
		t.Fatal("missing stat must abort the transaction")
	}
	worker := applicationinteraction.NewActionWorker(repo, nil)
	event := &applicationinteraction.ActionChangedEvent{UserID: 1, VideoID: id, ActionType: like, Active: true, OccurredAt: time.Now().Add(time.Second)}
	if err := worker.HandleActionChanged(ctx, event); err == nil {
		t.Fatal("missing stat on a published video should be retried")
	}
	var row infrainteraction.ActionModel
	if err := db.Where("user_id = ?", 1).Take(&row).Error; err != nil || row.Status != domaininteraction.ActionStatusCanceled {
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

func TestActionEffectsAfterLostConfirmation(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for Redis tests")
	}
	db, id := actionTestDB(t)
	if err := db.AutoMigrate(&infraaccount.UserModel{}, &inframessage.MessageModel{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&infraaccount.UserModel{ID: 42, Account: "tester", Nickname: "Alice", Role: "user"}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	client := redis.NewClient(&redis.Options{Addr: addr, DB: 13})
	defer client.Close()
	if n, err := client.DBSize(ctx).Result(); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Skip("lost confirmation test requires an empty Redis DB 13")
	}
	defer client.Del(ctx, fmt.Sprintf("video:stat:v2:%d", id), fmt.Sprintf("interaction:action:v1:42:%d:like", id))
	cache := infracache.NewFeedCache(client)
	repo := infrainteraction.New(db)
	pub := &uncertainActionPublisher{}
	svc := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(cache, pub),
		applicationinteraction.WithHotScoreRecorder(cache),
		applicationinteraction.WithMessageWriter(applicationmessage.NewMessageWriter(applicationmessage.New(inframessage.New(db)))))
	if _, err := svc.Like(ctx, 42, id, "like"); err != nil || pub.event == nil {
		t.Fatal("expected publish and fallback", err)
	}
	bucket := "feed:hot:minute:v1:" + pub.event.OccurredAt.UTC().Format("200601021504")
	defer client.Del(ctx, bucket, bucket+":events")
	check := func() {
		t.Helper()
		if stat, err := repo.GetActionSnapshot(ctx, 42, id, "LIKE"); err != nil || stat.LikeCount != 1 {
			t.Fatalf("unexpected persisted count: %+v err=%v", stat, err)
		}
		if score, err := client.ZScore(ctx, bucket, fmt.Sprintf("%020d", id)).Result(); err != nil || score != 3 {
			t.Fatalf("score=%v err=%v", score, err)
		}
		var notices []inframessage.MessageModel
		if err := db.Find(&notices).Error; err != nil || len(notices) != 1 || notices[0].UserID != 99 || notices[0].ActorID != 42 || notices[0].ActorNickname != "Alice" {
			t.Fatalf("unexpected notifications: %+v err=%v", notices, err)
		}
	}
	check()
	worker := applicationinteraction.NewActionWorker(repo, nil)
	for i := 0; i < 2; i++ {
		if err := worker.HandleActionChanged(ctx, pub.event); err != nil {
			t.Fatal(err)
		}
		if err := svc.HandleActionHotScore(ctx, pub.event); err != nil {
			t.Fatal(err)
		}
		if err := svc.HandleLikeNotification(ctx, pub.event); err != nil {
			t.Fatal(err)
		}
	}
	check()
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
	worker := applicationinteraction.NewActionWorker(repo, queue)
	defer client.Del(ctx, fmt.Sprintf("video:stat:v2:%d", id), fmt.Sprintf("interaction:action:v1:42:%d:like", id))
	if _, err := svc.Like(ctx, 42, id, "A"); err != nil {
		t.Fatal(err)
	}
	if stat, err := repo.GetActionSnapshot(ctx, 42, id, domaininteraction.ActionTypeLike); err != nil || stat.LikeCount != 0 || len(queue.events) != 1 {
		t.Fatalf("before worker: %+v events=%d err=%v", stat, len(queue.events), err)
	}
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.Del(ctx, fmt.Sprintf("video:stat:v2:%d", id)).Err(); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Like(ctx, 42, id, "A"); err != nil || got.LikeCount != 1 || len(queue.events) != 1 {
		t.Fatalf("duplicate after counter expiry: %+v events=%d err=%v", got, len(queue.events), err)
	}
	// 模拟消息已入队但发布方没有收到确认。同步降级和重复消费只扣一次。
	pub := &uncertainActionPublisher{}
	fallback := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(cache, pub))
	if got, err := fallback.Unlike(ctx, 42, id, "B"); err != nil || got.Active || got.LikeCount != 0 {
		t.Fatalf("fallback %+v, %v", got, err)
	}
	if pub.event == nil {
		t.Fatal("expected publish attempt")
	}
	if err := worker.HandleActionChanged(ctx, pub.event); err != nil {
		t.Fatal(err)
	}
	if stat, err := repo.GetActionSnapshot(ctx, 42, id, domaininteraction.ActionTypeLike); err != nil || stat.LikeCount != 0 {
		t.Fatalf("duplicate cancellation: %+v err=%v", stat, err)
	}
}

func TestRedisFirstActions(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for interaction cache")
	}
	db, id := actionTestDB(t)
	ctx := t.Context()
	repo := infrainteraction.New(db)
	c := redis.NewClient(&redis.Options{Addr: addr})
	defer c.Close()
	cache := infracache.NewFeedCache(c)
	events := newMemoryActionPipeline()
	svc := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(cache, events))
	stat := fmt.Sprintf("video:stat:v2:%d", id)
	state := fmt.Sprintf("interaction:action:v1:42:%d:favorite", id)
	defer c.Del(ctx, stat, state, fmt.Sprintf("video:deleted:v2:%d", id))

	// 统计真实的 GORM 读取。这个测试不装配通知，Worker 使用独立的消费阶段。
	var reads atomic.Int32
	if err := db.Callback().Query().Before("gorm:query").Register("test:action_reads", func(*gorm.DB) { reads.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if r, err := svc.Favorite(ctx, 42, id, "A"); err != nil || !r.Active || r.FavoriteCount != 1 || reads.Load() != 1 {
		t.Fatalf("cold favorite: %+v, reads=%d, err=%v", r, reads.Load(), err)
	}
	if r, err := svc.Favorite(ctx, 42, id, "A"); err != nil || r.FavoriteCount != 1 || reads.Load() != 1 || events.EventCount() != 1 {
		t.Fatalf("retry: %+v, reads=%d, events=%d, err=%v", r, reads.Load(), events.EventCount(), err)
	}
	if r, err := svc.Unfavorite(ctx, 42, id, "B"); err != nil || r.Active || r.FavoriteCount != 0 || reads.Load() != 1 || events.EventCount() != 2 {
		t.Fatalf("hot cancellation: %+v, reads=%d, err=%v", r, reads.Load(), err)
	}
	// 模拟已提交的收藏，删除个人键。回源须查到用户状态和最近一次幂等键。
	if _, _, _, err := repo.SetAction(ctx, 42, id, domaininteraction.ActionTypeFavorite, true, "C"); err != nil {
		t.Fatal(err)
	}
	if err := c.HSet(ctx, stat, "favorite_count", 1, "like_count", 7).Err(); err != nil {
		t.Fatal(err)
	}
	if err := c.Del(ctx, state).Err(); err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	if r, err := svc.Unfavorite(ctx, 42, id, "C"); err != nil || !r.Active || r.FavoriteCount != 1 || r.LikeCount != 7 || reads.Load() != 1 || events.EventCount() != 2 {
		t.Fatalf("restore state incl. idempotency: %+v, reads=%d, err=%v", r, reads.Load(), err)
	}
	if err := c.Del(ctx, state).Err(); err != nil {
		t.Fatal(err)
	}
	if r, err := svc.Unfavorite(ctx, 42, id, "D"); err != nil || r.Active || r.FavoriteCount != 0 || r.LikeCount != 7 || reads.Load() != 2 || events.EventCount() != 3 {
		t.Fatalf("cold cancellation: %+v, reads=%d, err=%v", r, reads.Load(), err)
	}
	if err := applicationinteraction.NewActionWorker(repo, nil).HandleActionChanged(ctx, events.events[2]); err != nil {
		t.Fatal(err)
	}
	if snap, err := repo.GetActionSnapshot(ctx, 42, id, domaininteraction.ActionTypeFavorite); err != nil || snap.Status != domaininteraction.ActionStatusCanceled || snap.FavoriteCount != 0 {
		t.Fatalf("committed cancellation: %+v err=%v", snap, err)
	}
	if err := cache.MarkVideoDeleted(ctx, id); err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	if _, err := svc.Favorite(ctx, 42, id, "E"); !errors.Is(err, domaininteraction.ErrVideoNotFound) || events.EventCount() != 3 || reads.Load() != 0 {
		t.Fatalf("deleted video: err=%v events=%d reads=%d", err, events.EventCount(), reads.Load())
	}
}

func TestReconcileCounts(t *testing.T) {
	db, id := actionTestDB(t)
	ctx := t.Context()
	repo := infrainteraction.New(db)
	for _, uid := range []int64{1, 2} {
		if _, _, _, err := repo.SetAction(ctx, uid, id, domaininteraction.ActionTypeLike, true, "L"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := repo.SetAction(ctx, 1, id, domaininteraction.ActionTypeLike, false, "U"); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&infravideo.VideoStatModel{}).Where("video_id = ?", id).Updates(map[string]any{"like_count": 8, "favorite_count": 4, "comment_count": 5}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&infravideo.VideoStatModel{VideoID: id + 1, FavoriteCount: 2}).Error; err != nil {
		t.Fatal(err)
	}
	page, next, err := repo.ReconcileCounts(ctx, 0, 1)
	if err != nil || next != id || len(page) != 1 || page[0].LikeCount != 1 || page[0].FavoriteCount != 0 {
		t.Fatalf("first=%+v next=%d err=%v", page, next, err)
	}
	var row infravideo.VideoStatModel
	if err := db.First(&row, id).Error; err != nil || row.LikeCount != 1 || row.FavoriteCount != 0 || row.CommentCount != 5 {
		t.Fatalf("repaired=%+v err=%v", row, err)
	}
	page, next, err = repo.ReconcileCounts(ctx, next, 2)
	if err != nil || next != 0 || len(page) != 1 || page[0].VideoID != id+1 || page[0].FavoriteCount != 0 {
		t.Fatalf("second=%+v next=%d err=%v", page, next, err)
	}
	if err := db.First(&infravideo.VideoStatModel{}, "video_id = ? AND favorite_count=0", id+1).Error; err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := repo.ReconcileCounts(canceled, 0, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

// 在对账读完、回写前模拟正常消费提交。旧快照不得写回任一侧。
func TestReconcileSkipsConcurrentUpdate(t *testing.T) {
	db, id := actionTestDB(t)
	ctx := t.Context()
	repo := infrainteraction.New(db)
	if err := db.Exec("UPDATE video_stat SET like_count=5 WHERE video_id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	var written atomic.Bool
	if err := db.Callback().Update().Before("gorm:update").Register("test:new_like", func(tx *gorm.DB) {
		if tx.Statement.Table == "video_stat" && written.CompareAndSwap(false, true) {
			if _, _, _, err := repo.SetAction(ctx, 42, id, domaininteraction.ActionTypeLike, true, "A"); err != nil {
				tx.AddError(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	page, _, err := repo.ReconcileCounts(ctx, 0, 10)
	if err != nil || !written.Load() || len(page) != 0 {
		t.Fatalf("stale cache repair: %+v, err=%v", page, err)
	}
	if stat, err := repo.GetActionSnapshot(ctx, 42, id, domaininteraction.ActionTypeLike); err != nil || stat.LikeCount != 6 {
		t.Fatalf("concurrent like lost: %+v err=%v", stat, err)
	}
	if page, _, err = repo.ReconcileCounts(ctx, 0, 10); err != nil || len(page) != 1 || page[0].LikeCount != 1 {
		t.Fatalf("next reconciliation: %+v err=%v", page, err)
	}
}
