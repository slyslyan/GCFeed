package test

import (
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
	if score.Score(1001) != 3 || len(notices.Messages()) != 1 || queue.EventCount() != 1 {
		t.Fatal(score.Score(1001), notices.Messages(), queue.EventCount())
	}
	worker := interaction.NewActionWorker(repo, queue)
	for i := 0; i < 2; i++ {
		if err := worker.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if score.Score(1001) != 3 || len(notices.Messages()) != 1 {
		t.Fatal("repeated delivery repeated the notification or hot score")
	}
}
