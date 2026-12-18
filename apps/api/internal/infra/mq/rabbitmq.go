package inframq

import (
	applicationexposure "GCFeed/internal/application/exposure"
	applicationinteraction "GCFeed/internal/application/interaction"
	applicationvideo "GCFeed/internal/application/video"
	infraconfig "GCFeed/internal/infra/config"
	inframetrics "GCFeed/internal/infra/metrics"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const defaultInteractionExchange = "gcfeed.interaction"
const defaultActionChangedQueue = "gcfeed.interaction.action_changed"
const defaultActionChangedRouting = "interaction.action_changed"
const actionHotSuffix = ".hot"
const actionNotifySuffix = ".notify"
const defaultVideoExchange = "gcfeed.video"
const defaultVideoPublishedQueue = "gcfeed.video.published"
const defaultVideoEmbeddingQueue = "gcfeed.video.embedding"
const defaultVideoPublishedRouting = "video.published"
const defaultExposureExchange = "gcfeed.exposure"
const defaultViewEventRecordedQueue = "gcfeed.exposure.view_event_recorded"
const defaultViewEventRecordedRouting = "exposure.view_event_recorded"

var ErrEmptyRabbitMQURL = errors.New("rabbitmq url is empty")

type routeCheck struct {
	id     string
	result chan bool
}

type RabbitMQ struct {
	publishSeq      atomic.Uint64
	routes          chan routeCheck
	publisherDone   chan struct{}
	stopped         chan struct{}
	conn            *amqp.Connection
	publishChannel  *amqp.Channel
	consumerChannel *amqp.Channel
	config          infraconfig.RabbitMQConfig
}

func NewRabbitMQ(cfg infraconfig.RabbitMQConfig) (*RabbitMQ, error) {
	cfg = normalizeRabbitMQConfig(cfg)
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, ErrEmptyRabbitMQURL
	}

	conn, err := amqp.Dial(cfg.URL)
	if err != nil {
		return nil, err
	}
	channel, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err = channel.Confirm(false); err != nil {
		_ = channel.Close()
		_ = conn.Close()
		return nil, err
	}
	consumerChannel, err := conn.Channel()
	if err != nil {
		_ = channel.Close()
		_ = conn.Close()
		return nil, err
	}

	client := &RabbitMQ{
		conn:            conn,
		publishChannel:  channel,
		consumerChannel: consumerChannel,
		config:          cfg,
		routes:          make(chan routeCheck),
		publisherDone:   make(chan struct{}),
		stopped:         make(chan struct{}, 1),
	}
	// 限制单个订阅预取，故障和发布期间不把全部积压搬到 Worker 内存。
	if err := consumerChannel.Qos(32, 0, false); err != nil {
		_ = client.Close()
		return nil, err
	}
	if err := client.ensureTopology(); err != nil {
		_ = client.Close()
		return nil, err
	}
	// 必须在开始发布前监听。无缓冲，确保 basic.return 先交给跟踪协程，之后才处理 ACK。
	go client.trackReturns(channel.NotifyReturn(make(chan amqp.Return)))
	return client, nil
}

func (r *RabbitMQ) Close() error {
	if r == nil || r.conn == nil {
		return nil
	}
	// 连接会一并关闭通道，避免与多个订阅的 Cancel 在同一通道上并发等待响应。
	return r.conn.Close()
}

// 对每次发送单独判定退回，避免同一业务事件重试或并发发布时互相误判。
func (r *RabbitMQ) trackReturns(returns <-chan amqp.Return) {
	defer close(r.publisherDone)
	pending := map[string]bool{}
	for {
		select {
		case ret, ok := <-returns:
			if !ok {
				return
			}
			if _, exists := pending[ret.CorrelationId]; exists {
				pending[ret.CorrelationId] = true
			}
		case c := <-r.routes:
			if c.result == nil {
				pending[c.id] = false
				continue
			}
			c.result <- pending[c.id]
			delete(pending, c.id)
		}
	}
}

func (r *RabbitMQ) publishConfirmed(ctx context.Context, exchange, routing, id string, event any) (err error) {
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	corr := strconv.FormatUint(r.publishSeq.Add(1), 10)
	select {
	case r.routes <- routeCheck{id: corr}:
	case <-r.publisherDone:
		return amqp.ErrClosed
	case <-wait.Done():
		return wait.Err()
	}
	// ACK 只表示交换机接收了消息。超时、退回和关闭都不能当作已入队。
	defer func() {
		result := make(chan bool)
		select {
		case r.routes <- routeCheck{id: corr, result: result}:
			if <-result {
				err = errors.New("message was returned as unroutable")
			}
		case <-r.publisherDone:
			if err == nil {
				err = amqp.ErrClosed
			}
		}
	}()
	confirmation, err := r.publishChannel.PublishWithDeferredConfirmWithContext(wait, exchange, routing, true, false, amqp.Publishing{
		ContentType:   "application/json",
		DeliveryMode:  amqp.Persistent,
		MessageId:     id,
		CorrelationId: corr,
		Timestamp:     time.Now(),
		Body:          body,
	})
	if err != nil {
		return err
	}
	if confirmation == nil {
		return errors.New("publisher confirms disabled")
	}
	ok, err := confirmation.WaitContext(wait)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("publication rejected")
	}
	return nil
}

func (r *RabbitMQ) PublishActionChanged(ctx context.Context, event *applicationinteraction.ActionChangedEvent) error {
	if event == nil {
		return nil
	}
	return r.publishConfirmed(ctx, r.config.InteractionExchange, r.config.ActionChangedRouting, event.EventID, event)
}

func (r *RabbitMQ) PublishVideoPublished(ctx context.Context, event *applicationvideo.PublishedEvent) error {
	if event == nil {
		return nil
	}
	return r.publishConfirmed(ctx, r.config.VideoExchange, r.config.VideoPublishedRouting, event.EventID, event)
}

func (r *RabbitMQ) PublishViewEventRecorded(ctx context.Context, event *applicationexposure.ViewEventRecordedEvent) error {
	if event == nil {
		return nil
	}
	content, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return r.publishChannel.PublishWithContext(
		ctx,
		r.config.ExposureExchange,
		r.config.ViewEventRecordedRouting,
		false,
		false,
		amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent,
			MessageId:    event.EventID,
			Timestamp:    time.Now(),
			Body:         content,
		},
	)
}

// ConsumerStopped 让进程在非主动关闭的订阅中断后退出，由编排器重新拉起。
func (r *RabbitMQ) ConsumerStopped() <-chan struct{} { return r.stopped }
func (r *RabbitMQ) onConsumerExit(ctx context.Context) {
	if ctx.Err() == nil {
		select {
		case r.stopped <- struct{}{}:
		default:
		}
	}
}

// 依赖短暂故障时避免反复空转。退出时连接关闭会让未确认的消息重新入队。
func requeue(ctx context.Context, delivery amqp.Delivery) {
	select {
	case <-ctx.Done():
	case <-time.After(100 * time.Millisecond):
		_ = delivery.Nack(false, true)
	}
}

func (r *RabbitMQ) ConsumeActionChanged(ctx context.Context, handler func(context.Context, *applicationinteraction.ActionChangedEvent) error) error {
	return r.consumeActionQueue(ctx, r.config.ActionChangedQueue, "mq_action_changed", handler)
}

func (r *RabbitMQ) ConsumeActionHotScore(ctx context.Context, handler func(context.Context, *applicationinteraction.ActionChangedEvent) error) error {
	return r.consumeActionQueue(ctx, r.config.ActionChangedQueue+actionHotSuffix, "mq_action_hot", handler)
}

func (r *RabbitMQ) ConsumeLikeNotification(ctx context.Context, handler func(context.Context, *applicationinteraction.ActionChangedEvent) error) error {
	return r.consumeActionQueue(ctx, r.config.ActionChangedQueue+actionNotifySuffix, "mq_action_notify", handler)
}

func (r *RabbitMQ) consumeActionQueue(ctx context.Context, queue, metric string, handler func(context.Context, *applicationinteraction.ActionChangedEvent) error) error {
	deliveries, err := r.consumerChannel.ConsumeWithContext(
		ctx,
		queue,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		return err
	}

	go func() {
		defer r.onConsumerExit(ctx)
		for delivery := range deliveries {
			start := time.Now()
			var event applicationinteraction.ActionChangedEvent
			if err := json.Unmarshal(delivery.Body, &event); err != nil {
				inframetrics.ObserveWorkerJob(metric+"_decode", time.Since(start), err)
				_ = delivery.Nack(false, false)
				continue
			}
			if err := handler(ctx, &event); err != nil {
				inframetrics.ObserveWorkerJob(metric+"_consume", time.Since(start), err)
				requeue(ctx, delivery)
				continue
			}
			inframetrics.ObserveWorkerJob(metric+"_consume", time.Since(start), nil)
			_ = delivery.Ack(false)
		}
	}()
	return nil
}

func (r *RabbitMQ) ConsumeVideoPublished(ctx context.Context, handler func(context.Context, *applicationvideo.PublishedEvent) error) error {
	return r.consumeVideoPublishedQueue(ctx, r.config.VideoPublishedQueue, handler)
}

func (r *RabbitMQ) ConsumeVideoPublishedForEmbedding(ctx context.Context, handler func(context.Context, *applicationvideo.PublishedEvent) error) error {
	return r.consumeVideoPublishedQueue(ctx, r.config.VideoEmbeddingQueue, handler)
}

func (r *RabbitMQ) consumeVideoPublishedQueue(ctx context.Context, queue string, handler func(context.Context, *applicationvideo.PublishedEvent) error) error {
	deliveries, err := r.consumerChannel.ConsumeWithContext(
		ctx,
		queue,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		return err
	}

	go func() {
		defer r.onConsumerExit(ctx)
		for delivery := range deliveries {
			start := time.Now()
			var event applicationvideo.PublishedEvent
			if err := json.Unmarshal(delivery.Body, &event); err != nil {
				inframetrics.ObserveWorkerJob("mq_video_published_decode", time.Since(start), err)
				_ = delivery.Nack(false, false)
				continue
			}
			if err := handler(ctx, &event); err != nil {
				inframetrics.ObserveWorkerJob("mq_video_published_consume", time.Since(start), err)
				requeue(ctx, delivery)
				continue
			}
			inframetrics.ObserveWorkerJob("mq_video_published_consume", time.Since(start), nil)
			_ = delivery.Ack(false)
		}
	}()
	return nil
}

func (r *RabbitMQ) ConsumeViewEventRecorded(ctx context.Context, handler func(context.Context, *applicationexposure.ViewEventRecordedEvent) error) error {
	deliveries, err := r.consumerChannel.ConsumeWithContext(
		ctx,
		r.config.ViewEventRecordedQueue,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		return err
	}

	go func() {
		defer r.onConsumerExit(ctx)
		for delivery := range deliveries {
			start := time.Now()
			var event applicationexposure.ViewEventRecordedEvent
			if err := json.Unmarshal(delivery.Body, &event); err != nil {
				inframetrics.ObserveWorkerJob("mq_view_event_decode", time.Since(start), err)
				_ = delivery.Nack(false, false)
				continue
			}
			if err := handler(ctx, &event); err != nil {
				inframetrics.ObserveWorkerJob("mq_view_event_consume", time.Since(start), err)
				requeue(ctx, delivery)
				continue
			}
			inframetrics.ObserveWorkerJob("mq_view_event_consume", time.Since(start), nil)
			_ = delivery.Ack(false)
		}
	}()
	return nil
}

func (r *RabbitMQ) ensureTopology() error {
	if err := r.publishChannel.ExchangeDeclare(
		r.config.InteractionExchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return err
	}
	// 保留已有落库队列。每个订阅独立确认，避免三类消费者竞争同一份消息。
	for _, suffix := range []string{"", actionHotSuffix, actionNotifySuffix} {
		queue := r.config.ActionChangedQueue + suffix
		if _, err := r.publishChannel.QueueDeclare(queue, true, false, false, false, nil); err != nil {
			return err
		}
		if err := r.publishChannel.QueueBind(queue, r.config.ActionChangedRouting, r.config.InteractionExchange, false, nil); err != nil {
			return err
		}
	}
	if err := r.publishChannel.ExchangeDeclare(
		r.config.VideoExchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return err
	}
	if _, err := r.publishChannel.QueueDeclare(
		r.config.VideoPublishedQueue,
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return err
	}
	if err := r.publishChannel.QueueBind(
		r.config.VideoPublishedQueue,
		r.config.VideoPublishedRouting,
		r.config.VideoExchange,
		false,
		nil,
	); err != nil {
		return err
	}
	if err := r.publishChannel.ExchangeDeclare(
		r.config.ExposureExchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return err
	}
	if _, err := r.publishChannel.QueueDeclare(
		r.config.ViewEventRecordedQueue,
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return err
	}
	return r.publishChannel.QueueBind(
		r.config.ViewEventRecordedQueue,
		r.config.ViewEventRecordedRouting,
		r.config.ExposureExchange,
		false,
		nil,
	)
}

func normalizeRabbitMQConfig(cfg infraconfig.RabbitMQConfig) infraconfig.RabbitMQConfig {
	cfg.URL = strings.TrimSpace(cfg.URL)
	cfg.InteractionExchange = strings.TrimSpace(cfg.InteractionExchange)
	cfg.ActionChangedQueue = strings.TrimSpace(cfg.ActionChangedQueue)
	cfg.ActionChangedRouting = strings.TrimSpace(cfg.ActionChangedRouting)
	if cfg.InteractionExchange == "" {
		cfg.InteractionExchange = defaultInteractionExchange
	}
	if cfg.ActionChangedQueue == "" {
		cfg.ActionChangedQueue = defaultActionChangedQueue
	}
	if cfg.ActionChangedRouting == "" {
		cfg.ActionChangedRouting = defaultActionChangedRouting
	}
	if cfg.VideoExchange == "" {
		cfg.VideoExchange = defaultVideoExchange
	}
	if cfg.VideoPublishedQueue == "" {
		cfg.VideoPublishedQueue = defaultVideoPublishedQueue
	}
	cfg.VideoEmbeddingQueue = strings.TrimSpace(cfg.VideoEmbeddingQueue)
	if cfg.VideoEmbeddingQueue == "" {
		cfg.VideoEmbeddingQueue = defaultVideoEmbeddingQueue
	}
	if cfg.VideoPublishedRouting == "" {
		cfg.VideoPublishedRouting = defaultVideoPublishedRouting
	}
	cfg.ExposureExchange = strings.TrimSpace(cfg.ExposureExchange)
	cfg.ViewEventRecordedQueue = strings.TrimSpace(cfg.ViewEventRecordedQueue)
	cfg.ViewEventRecordedRouting = strings.TrimSpace(cfg.ViewEventRecordedRouting)
	if cfg.ExposureExchange == "" {
		cfg.ExposureExchange = defaultExposureExchange
	}
	if cfg.ViewEventRecordedQueue == "" {
		cfg.ViewEventRecordedQueue = defaultViewEventRecordedQueue
	}
	if cfg.ViewEventRecordedRouting == "" {
		cfg.ViewEventRecordedRouting = defaultViewEventRecordedRouting
	}
	return cfg
}

// 对账只看落库队列的待投递消息。独立 channel 避免检查失败关闭消费者。
func (r *RabbitMQ) HasReadyActions() (bool, error) {
	ch, err := r.conn.Channel()
	if err != nil {
		return false, err
	}
	defer ch.Close()
	q, err := ch.QueueDeclarePassive(r.config.ActionChangedQueue, true, false, false, false, nil)
	return q.Messages > 0, err
}
