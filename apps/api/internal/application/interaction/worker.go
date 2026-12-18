package applicationinteraction

import (
	domaininteraction "GCFeed/internal/domain/interaction"
	inframetrics "GCFeed/internal/infra/metrics"
	"context"
	"errors"
	"time"
)

type ActionEventConsumer interface {
	ConsumeActionChanged(ctx context.Context, handler func(context.Context, *ActionChangedEvent) error) error
}

type ActionWorker struct {
	repo     domaininteraction.Repository
	consumer ActionEventConsumer
	cache    ActionCacheCleaner
}

func NewActionWorker(repo domaininteraction.Repository, consumer ActionEventConsumer, cache ActionCacheCleaner) *ActionWorker {
	return &ActionWorker{
		repo:     repo,
		consumer: consumer,
		cache:    cache,
	}
}

func (w *ActionWorker) Start(ctx context.Context) error {
	if w == nil || w.consumer == nil {
		return nil
	}
	return w.consumer.ConsumeActionChanged(ctx, w.HandleActionChanged)
}

func (w *ActionWorker) HandleActionChanged(ctx context.Context, event *ActionChangedEvent) error {
	start := time.Now()
	var err error
	defer func() {
		inframetrics.ObserveWorkerJob("interaction_action_changed", time.Since(start), err)
	}()

	if event == nil || event.UserID <= 0 || event.VideoID <= 0 {
		return nil
	}

	// 兼容升级前已经入队的消息。新消息不使用事件时间与数据库更新时间比较。
	version := event.Version
	if version == 0 && !event.OccurredAt.IsZero() {
		version = event.OccurredAt.UnixMicro()
	}
	if version <= 0 {
		return nil
	}
	_, _, _, err = w.repo.SetAction(ctx, event.UserID, event.VideoID, event.ActionType, event.Active, event.IdempotencyKey, version)
	// 入队后视频已删除或消息类型无效，重复入队无法恢复。数据库故障仍由 MQ 重试。
	if errors.Is(err, domaininteraction.ErrVideoNotFound) || errors.Is(err, domaininteraction.ErrInvalidActionType) {
		err = nil
	}
	if err == nil && w.cache != nil {
		// 缓存清理失败时由短 TTL 兜底，无需重复消费。
		_ = w.cache.ClearAction(ctx, event)
	}
	return err
}
