package test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	interaction "GCFeed/internal/application/interaction"
	domaininteraction "GCFeed/internal/domain/interaction"
	cache "GCFeed/internal/infra/cache"
	account "GCFeed/internal/infra/persistence/account"
	store "GCFeed/internal/infra/persistence/interaction"

	"github.com/redis/go-redis/v9"
)

func TestActionRetryAfterLostLuaResponse(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR to test Redis")
	}
	db, id := actionTestDB(t)
	if err := db.AutoMigrate(&account.UserModel{}); err != nil {
		t.Fatal(err)
	}
	repo := store.New(db)
	ctx := context.Background()
	cli := redis.NewClient(&redis.Options{Addr: addr})
	defer cli.Close()
	defer cli.Del(ctx, fmt.Sprintf("video:stat:v2:%d", id))
	c := cache.NewFeedCache(cli)
	const uid = 42
	for _, fallback := range []bool{false, true} {
		user := int64(uid)
		if fallback {
			user++
		}
		q := newMemoryActionPipeline()
		failed := &uncertainActionPublisher{}
		var pub interaction.ActionEventPublisher = q
		if fallback {
			pub = failed
		}
		writer := newMemoryInteractionMessageWriter()
		score := newMemoryHotScoreRecorder()
		options := []interaction.Option{interaction.WithHotScoreRecorder(score), interaction.WithMessageWriter(writer)}
		svc := interaction.New(repo, append(options, interaction.WithAsyncActionPipeline(c, pub))...)
		worker := interaction.NewActionWorker(repo, q, c, options...)
		snapshot, err := repo.GetActionSnapshot(ctx, user, id, domaininteraction.ActionTypeLike)
		if err != nil {
			t.Fatal(err)
		}
		// 模拟 Lua 已完成，应用在发送 MQ 前丢失响应。同键请求沿用同一行为版本。
		state, err := c.SetActionState(ctx, user, id, domaininteraction.ActionTypeLike, true, "a", snapshot)
		if err != nil || state.Delta != 1 {
			t.Fatal(state, err)
		}
		if _, err = svc.Like(ctx, user, id, "a"); err != nil {
			t.Fatal(err)
		}
		event := failed.event
		if !fallback {
			if len(q.events) != 1 {
				t.Fatal("retry not published")
			}
			event = q.events[0]
		}
		if event == nil || event.Version != state.Version {
			t.Fatalf("changed version: %v", event)
		}
		for i := 0; i < 2; i++ {
			if err = worker.HandleActionChanged(ctx, event); err != nil {
				t.Fatal(err)
			}
		}
		if score.Score(id) != 3 || len(writer.Messages()) != 1 {
			t.Errorf("sync fallback=%t score=%d msgs=%d", fallback, score.Score(id), len(writer.Messages()))
		}
	}
}

type retryNotice struct{ attempts int }

func (n *retryNotice) CreateFromEvent(_ context.Context, _ int64, _, _, _, id, key string) (any, error) {
	n.attempts++
	if n.attempts == 1 {
		return nil, errors.New("temporary notification outage")
	}
	if id != "interaction:like:1001:77" || id != key {
		return nil, errors.New("unstable event key")
	}
	return nil, nil
}

func TestNotificationRedeliveryDoesNotDoubleScore(t *testing.T) {
	ctx := t.Context()
	repo := newMemoryInteractionRepo()
	score := newMemoryHotScoreRecorder()
	notices := &retryNotice{}
	worker := interaction.NewActionWorker(repo, nil, nil, interaction.WithHotScoreRecorder(score), interaction.WithMessageWriter(notices))
	event := interaction.NewActionChangedEvent(77, 1001, domaininteraction.ActionTypeLike, true, "like")
	event.Version = 1
	event.EffectsOnCommit = true
	if err := worker.HandleActionChanged(ctx, event); err == nil {
		t.Fatal("worker must retry notification failure")
	}
	event.Redelivered = true
	if err := worker.HandleActionChanged(ctx, event); err != nil {
		t.Fatal(err)
	}
	if score.Score(1001) != 3 || notices.attempts != 2 {
		t.Fatal(score.Score(1001), notices.attempts)
	}
	cancel := interaction.NewActionChangedEvent(77, 1001, domaininteraction.ActionTypeLike, false, "cancel")
	cancel.Version = 2
	cancel.EffectsOnCommit = true
	for _, e := range []*interaction.ActionChangedEvent{cancel, event} {
		if err := worker.HandleActionChanged(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if score.Score(1001) != 0 || notices.attempts != 2 {
		t.Fatal("old delivery changed newer state")
	}
	event.Version = 3
	event.EffectsOnCommit = false
	if err := worker.HandleActionChanged(ctx, event); err != nil || score.Score(1001) != 0 || notices.attempts != 2 {
		t.Fatal("legacy message repeated old effects", err)
	}
}
