package inframq

import (
	"context"
	"fmt"
	"os"
	"sync"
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
			for _, q := range []string{cfg.ActionChangedQueue, cfg.VideoPublishedQueue, cfg.ViewEventRecordedQueue} {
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
	if err = ch.QueueUnbind(cfg.ActionChangedQueue, cfg.ActionChangedRouting, cfg.InteractionExchange, nil); err != nil {
		t.Fatal(err)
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
	if err = ch.QueueBind(cfg.ActionChangedQueue, cfg.ActionChangedRouting, cfg.InteractionExchange, false, nil); err != nil {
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
