package test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	video "GCFeed/internal/application/video"
	store "GCFeed/internal/infra/persistence/video"
)

type offlineVideoPublisher struct {
	events  []*video.PublishedEvent
	offline bool
}

func (p *offlineVideoPublisher) PublishVideoPublished(_ context.Context, event *video.PublishedEvent) error {
	p.events = append(p.events, event)
	if p.offline {
		return errors.New("connection dropped")
	}
	return nil
}

func TestVideoPublicationRecovery(t *testing.T) {
	db, _ := actionTestDB(t)
	ctx := t.Context()
	pub := &offlineVideoPublisher{offline: true}
	if err := db.AutoMigrate(&store.PendingPublication{}); err != nil {
		t.Fatal(err)
	}
	repo := store.NewWithOutbox(db)
	relay := video.NewPublicationRelay(repo, pub)
	svc := video.New(repo, video.WithPublishedEventPublisher(relay))
	create := func(key string) *video.CreateResult {
		t.Helper()
		p, err := svc.CreatePublished(ctx, 42, "new", "description", "https://example.com/v.mp4", "https://example.com/c.jpg", key)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	v := create("a")
	if !v.Created || len(pub.events) != 1 {
		t.Fatal("first publish")
	}
	pub.offline = false
	if create("a").Created {
		t.Fatal("duplicated video")
	}
	if len(pub.events) != 1 {
		t.Fatal("duplicate HTTP request must not publish twice")
	}
	due := func() {
		if err := db.Exec("UPDATE video_publish_outbox SET retry_at=DATE_SUB(UTC_TIMESTAMP(3),INTERVAL 1 MINUTE)").Error; err != nil {
			t.Fatal(err)
		}
	}
	if found, err := relay.RetryOne(ctx); found || err != nil {
		t.Fatal("unexpected early retry", err)
	}
	due()
	if found, err := relay.RetryOne(ctx); !found || err != nil {
		t.Fatal("retry did not run", err)
	}
	if found, err := relay.RetryOne(ctx); found || err != nil {
		t.Fatal("confirmed record retained", err)
	}
	if len(pub.events) != 2 {
		t.Fatalf("publication lost: got %d attempts", len(pub.events))
	}
	if pub.events[1].EventID != pub.events[0].EventID || !pub.events[0].PublishedAt.Equal(pub.events[1].PublishedAt) {
		t.Fatal("unstable event on replay")
	}

	pub.offline = true
	deleted := create("deleted")
	if err := svc.Delete(ctx, 42, deleted.Video.ID); err != nil {
		t.Fatal(err)
	}
	pub.offline = false
	due()
	if found, err := relay.RetryOne(ctx); !found || err != nil || len(pub.events) != 3 {
		t.Fatal("deleted video replayed", err)
	}
	if found, err := relay.RetryOne(ctx); found || err != nil {
		t.Fatal("deleted record retained", err)
	}
	if err := db.Migrator().DropTable(&store.PendingPublication{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreatePublished(ctx, 42, "rollback", "", "https://example.com/v.mp4", "https://example.com/c.jpg", "rollback"); err == nil {
		t.Fatal("save must fail when outbox is unavailable")
	}
	var count int64
	if err := db.Model(&store.VideoModel{}).Where("idempotency_key=?", "rollback").Count(&count).Error; err != nil || count != 0 {
		t.Fatal("video committed without outbox", count, err)
	}
}

func TestOnlyOneWorkerClaimsDuePublication(t *testing.T) {
	db, id := actionTestDB(t)
	ctx := t.Context()
	repo := store.NewWithOutbox(db)
	if err := db.AutoMigrate(&store.PendingPublication{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO video_publish_outbox (video_id,retry_at) VALUES (?,UTC_TIMESTAMP(3))", id).Error; err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		var wins atomic.Int32
		var wg sync.WaitGroup
		ready := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Go(func() {
				<-ready
				got, err := repo.ClaimPublication(ctx)
				if err != nil || got != 0 && got != id {
					t.Error(got, err)
				}
				if got == id {
					wins.Add(1)
				}
			})
		}
		close(ready)
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("attempt %d: %d workers claimed one event", attempt, wins.Load())
		}
		// 模拟认领者退出，租期届满后可重新认领。
		if err := db.Exec("UPDATE video_publish_outbox SET retry_at=UTC_TIMESTAMP(3) WHERE video_id=?", id).Error; err != nil {
			t.Fatal(err)
		}
	}
}
