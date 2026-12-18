package test

import (
	"context"
	"errors"
	"testing"

	interaction "GCFeed/internal/application/interaction"
)

func TestActionRedeliveryDoesNotDoubleScore(t *testing.T) {
	ctx := t.Context()
	repo := newMemoryInteractionRepo()
	score := newMemoryHotScoreRecorder()
	notices := newMemoryInteractionMessageWriter()
	queue := newMemoryActionPipeline()
	svc := interaction.New(repo, interaction.WithAsyncActionPipeline(queue, queue),
		interaction.WithHotScoreRecorder(score), interaction.WithMessageWriter(notices))
	for i := 0; i < 2; i++ {
		if _, err := svc.Like(ctx, 77, 1001, "like"); err != nil {
			t.Fatal(err)
		}
	}
	if score.Score(1001) != 0 || len(notices.Messages()) != 0 || queue.EventCount() != 1 {
		t.Fatal(score.Score(1001), notices.Messages(), queue.EventCount())
	}
	worker := interaction.NewActionWorker(repo, queue)
	for i := 0; i < 2; i++ {
		if err := worker.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if score.EventCount() != 0 || len(notices.Messages()) != 0 || repo.ActionCountForTest(1001, "LIKE") != 1 {
		t.Fatal("persistence worker should only update MySQL")
	}
	event := queue.events[0]
	if event.Delta != 1 || !event.Active || event.EventID == "" || event.OccurredAt.IsZero() {
		t.Fatalf("missing fanout fields: %+v", event)
	}
	if err := svc.HandleActionHotScore(ctx, event); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleLikeNotification(ctx, event); err != nil {
		t.Fatal(err)
	}
	if score.Score(1001) != 3 || len(notices.Messages()) != 1 || notices.Messages()[0].UserID != 42 {
		t.Fatal("unexpected effects", score.Score(1001), notices.Messages())
	}
}

func TestActionEffectFilters(t *testing.T) {
	ctx := t.Context()
	repo := newMemoryInteractionRepo()
	score := newMemoryHotScoreRecorder()
	notices := newMemoryInteractionMessageWriter()
	svc := interaction.New(repo, interaction.WithHotScoreRecorder(score), interaction.WithMessageWriter(notices))
	legacy := interaction.NewActionChangedEvent(77, 1001, "LIKE", 1, "old")
	legacy.Delta = 0
	if err := interaction.NewActionWorker(repo, nil).HandleActionChanged(ctx, legacy); err != nil || repo.ActionCountForTest(1001, "LIKE") != 1 {
		t.Fatal("old producer still requires persistence", err)
	}
	for _, tc := range []struct {
		event  *interaction.ActionChangedEvent
		change int
	}{
		{nil, 0},
		{legacy, 0},
		{interaction.NewActionChangedEvent(77, 1001, "OTHER", 1, "bad"), 0},
		{interaction.NewActionChangedEvent(77, 1001, "LIKE", -1, "undo"), -3},
		{interaction.NewActionChangedEvent(77, 1001, "FAVORITE", 1, "fav"), 4},
		{interaction.NewActionChangedEvent(77, 1001, "FAVORITE", -1, "cancel"), -4},
		{interaction.NewActionChangedEvent(42, 1001, "LIKE", 1, "self"), 3},
	} {
		before := score.Score(1001)
		if err := svc.HandleActionHotScore(ctx, tc.event); err != nil || score.Score(1001)-before != tc.change {
			t.Fatalf("event=%+v score=%d err=%v", tc.event, score.Score(1001), err)
		}
		if err := svc.HandleLikeNotification(ctx, tc.event); err != nil || len(notices.Messages()) != 0 {
			t.Fatalf("unexpected notification for %+v: %v", tc.event, err)
		}
	}
	if err := svc.HandleLikeNotification(ctx, interaction.NewActionChangedEvent(77, 404, "LIKE", 1, "deleted")); err != nil {
		t.Fatalf("deleted video should not be retried: %v", err)
	}
}

type failingNoticeWriter struct{ err error }

func (w failingNoticeWriter) CreateFromEvent(context.Context, int64, string, string, string, string, string) (any, error) {
	return nil, w.err
}

func TestNotificationFailureReachesConsumer(t *testing.T) {
	failure := errors.New("message write failed")
	svc := interaction.New(newMemoryInteractionRepo(), interaction.WithMessageWriter(failingNoticeWriter{failure}))
	if err := svc.HandleLikeNotification(t.Context(), interaction.NewActionChangedEvent(77, 1001, "LIKE", 1, "A")); !errors.Is(err, failure) {
		t.Fatalf("expected retryable message error, got %v", err)
	}
}
