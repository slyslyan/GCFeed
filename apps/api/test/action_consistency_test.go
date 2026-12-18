package test

import (
	"context"
	"testing"
	"time"

	applicationinteraction "GCFeed/internal/application/interaction"
	domaininteraction "GCFeed/internal/domain/interaction"
)

func TestActionBacklogKeepsLatestIntent(t *testing.T) {
	ctx := context.Background()
	repo, pipeline := newMemoryInteractionRepo(), newMemoryActionPipeline()
	svc := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(pipeline, pipeline))
	if _, err := svc.Like(ctx, 42, 1001, "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Unlike(ctx, 42, 1001, "B"); err != nil {
		t.Fatal(err)
	}
	// 两条消息在开始消费前已发出，模拟队列积压，保持原来的投递顺序。
	for i, event := range pipeline.events {
		event.OccurredAt = time.Now().Add(-time.Hour + time.Duration(i)*time.Second)
	}
	if err := applicationinteraction.NewActionWorker(repo, pipeline, pipeline).Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := repo.ActionCountForTest(1001, domaininteraction.ActionTypeLike); got != 0 {
		t.Fatalf("like then unlike: stored count=%d, want 0", got)
	}
}

func TestActionColdCancellation(t *testing.T) {
	ctx := context.Background()
	repo, pipeline := newMemoryInteractionRepo(), newMemoryActionPipeline()
	if _, _, _, err := repo.SetAction(ctx, 42, 1001, domaininteraction.ActionTypeFavorite, true, "A", 1); err != nil {
		t.Fatal(err)
	}
	svc := applicationinteraction.New(repo, applicationinteraction.WithAsyncActionPipeline(pipeline, pipeline))
	got, err := svc.Unfavorite(ctx, 42, 1001, "B")
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || got.FavoriteCount != 0 {
		t.Errorf("cold cancellation: %+v, want inactive/count 0", got)
	}
	if err := applicationinteraction.NewActionWorker(repo, pipeline, pipeline).Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := repo.ActionCountForTest(1001, domaininteraction.ActionTypeFavorite); got != 0 {
		t.Fatalf("cold cancellation: stored count=%d, want 0", got)
	}
}
