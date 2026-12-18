package inframq

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	interaction "GCFeed/internal/application/interaction"
	video "GCFeed/internal/application/video"
	config "GCFeed/internal/infra/config"
)

func testBroker(t *testing.T) *RabbitMQ {
	url := os.Getenv("GCFEED_TEST_AMQP_URL")
	if url == "" {
		t.Skip("use an isolated GCFEED_TEST_AMQP_URL")
	}
	prefix := fmt.Sprintf("test.gcfeed.%d", time.Now().UnixNano())
	cfg := config.RabbitMQConfig{
		URL:                    url,
		InteractionExchange:    prefix + ".actions",
		ActionChangedQueue:     prefix + ".action",
		VideoExchange:          prefix + ".videos",
		VideoPublishedQueue:    prefix + ".video",
		VideoEmbeddingQueue:    prefix + ".embedding",
		ExposureExchange:       prefix + ".exposures",
		ViewEventRecordedQueue: prefix + ".exposure",
	}
	broker, err := NewRabbitMQ(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ch, e := broker.conn.Channel()
		if e == nil {
			for _, q := range []string{cfg.ActionChangedQueue, cfg.ActionChangedQueue + ".hot", cfg.ActionChangedQueue + ".notify", cfg.VideoPublishedQueue, cfg.ViewEventRecordedQueue} {
				_, _ = ch.QueueDelete(q, false, false, false)
			}
			for _, x := range []string{cfg.InteractionExchange, cfg.VideoExchange, cfg.ExposureExchange} {
				_ = ch.ExchangeDelete(x, false, false)
			}
		}
		_ = broker.Close()
	})
	return broker
}

func TestPublishRouting(t *testing.T) {
	r := testBroker(t)
	cfg := r.config
	ch, err := r.conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	// mandatory 只在没有任何匹配队列时退回，三个订阅都要解绑。
	for _, queue := range []string{cfg.ActionChangedQueue, cfg.ActionChangedQueue + ".hot", cfg.ActionChangedQueue + ".notify"} {
		if err = ch.QueueUnbind(queue, cfg.ActionChangedRouting, cfg.InteractionExchange, nil); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Go(func() {
			// 故意用同一业务 ID，退回只能影响自己的发送。
			if e := r.PublishActionChanged(ctx, &interaction.ActionChangedEvent{EventID: "retry", UserID: int64(i + 1), VideoID: 4}); e == nil {
				t.Error("unrouted action reported success")
			}
			if e := r.PublishVideoPublished(ctx, &video.PublishedEvent{EventID: "retry", VideoID: int64(i + 1)}); e != nil {
				t.Error("lost valid publish", e)
			}
		})
	}
	wg.Wait()
	if err = r.ensureTopology(); err != nil {
		t.Fatal(err)
	}
	if err = r.PublishActionChanged(ctx, &interaction.ActionChangedEvent{EventID: "retry"}); err != nil {
		t.Fatalf("routing restored: %v", err)
	}
	if err = ch.QueueUnbind(cfg.VideoPublishedQueue, cfg.VideoPublishedRouting, cfg.VideoExchange, nil); err != nil {
		t.Fatal(err)
	}
	if err = r.PublishVideoPublished(ctx, &video.PublishedEvent{EventID: "retry"}); err == nil {
		t.Fatal("unrouted fanout reported success")
	}
}

func TestActionBindingRecovery(t *testing.T) {
	r := testBroker(t)
	cfg, ctx := r.config, t.Context()
	if err := r.consumerChannel.QueueUnbind(cfg.ActionChangedQueue, cfg.ActionChangedRouting, cfg.InteractionExchange, nil); err != nil {
		t.Fatal(err)
	}
	// 其他队列仍能接收时，发布确认无法证明落库队列也拿到了事件。
	event := interaction.NewActionChangedEvent(42, 1001, "LIKE", 1, "A")
	if err := r.PublishActionChanged(ctx, event); err != nil {
		t.Fatal(err)
	}
	if busy, err := r.HasReadyActions(); err != nil || busy {
		t.Fatalf("side queues should not block reconciliation: %v, %v", busy, err)
	}
	if err := r.ensureTopology(); err != nil {
		t.Fatal(err)
	}
	if err := r.PublishActionChanged(ctx, event); err != nil {
		t.Fatal(err)
	}
	for suffix, want := range map[string]int{"": 1, ".hot": 2, ".notify": 2} {
		q, err := r.consumerChannel.QueueInspect(cfg.ActionChangedQueue + suffix)
		if err != nil || q.Messages != want {
			t.Fatalf("queue %q: got %d, want %d, err=%v", suffix, q.Messages, want, err)
		}
	}
}

func TestActionFanoutIndependentRetry(t *testing.T) {
	publisher := testBroker(t)
	r, err := NewRabbitMQ(publisher.config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer func() {
		// Worker 收到停止信号后会同时取消三个订阅并释放连接。
		cancel()
		done := make(chan error, 1)
		go func() { done <- r.Close() }()
		select {
		case err := <-done:
			if err != nil || !r.consumerChannel.IsClosed() || !r.publishChannel.IsClosed() {
				t.Errorf("incomplete shutdown: %v", err)
			}
		case <-time.After(2 * time.Second):
			_ = r.conn.CloseDeadline(time.Now().Add(time.Second))
			t.Error("consumer shutdown stalled")
		}
	}()
	event := interaction.NewActionChangedEvent(42, 1001, "LIKE", 1, "A")
	if err := publisher.PublishActionChanged(ctx, event); err != nil {
		t.Fatal(err)
	}
	var stored, scored, notified atomic.Int32
	done := make(chan string, 4)
	handler := func(label string, calls *atomic.Int32) func(context.Context, *interaction.ActionChangedEvent) error {
		return func(_ context.Context, got *interaction.ActionChangedEvent) error {
			if *got != *event {
				t.Errorf("%s: unexpected event %+v", label, got)
			}
			attempt := calls.Add(1)
			if label == "notify" && attempt == 1 {
				return errors.New("transient notification failure")
			}
			done <- label
			return nil
		}
	}
	if err := r.ConsumeLikeNotification(ctx, handler("notify", &notified)); err != nil {
		t.Fatal(err)
	}
	if err := r.ConsumeActionChanged(ctx, handler("persist", &stored)); err != nil {
		t.Fatal(err)
	}
	if err := r.ConsumeActionHotScore(ctx, handler("hot", &scored)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("one of the three queues did not finish", ctx.Err())
		}
	}
	if stored.Load() != 1 || scored.Load() != 1 || notified.Load() != 2 {
		t.Fatalf("persist=%d hot=%d notify=%d", stored.Load(), scored.Load(), notified.Load())
	}
}

func TestConsumerClosed(t *testing.T) {
	r := testBroker(t)
	if err := r.ConsumeActionChanged(t.Context(), func(context.Context, *interaction.ActionChangedEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := r.consumerChannel.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.ConsumerStopped():
	case <-time.After(3 * time.Second):
		t.Fatal("worker would run without consumers")
	}
	if err := r.publishChannel.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.PublishActionChanged(t.Context(), &interaction.ActionChangedEvent{EventID: "x"}); err == nil {
		t.Fatal("closed channel reported success")
	}
}

func TestHasReadyActions(t *testing.T) {
	r := testBroker(t)
	if busy, err := r.HasReadyActions(); err != nil || busy {
		t.Fatalf("empty: busy=%v err=%v", busy, err)
	}
	if err := r.PublishActionChanged(t.Context(), &interaction.ActionChangedEvent{EventID: "pending", UserID: 1, VideoID: 2}); err != nil {
		t.Fatal(err)
	}
	if busy, err := r.HasReadyActions(); err != nil || !busy {
		t.Fatalf("backlog: busy=%v err=%v", busy, err)
	}
}
