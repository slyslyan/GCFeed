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
	service  *Service
	consumer ActionEventConsumer
	cache    ActionCacheCleaner
}

func NewActionWorker(repo domaininteraction.Repository, consumer ActionEventConsumer, cache ActionCacheCleaner, options ...Option) *ActionWorker {
	return &ActionWorker{
		service:  New(repo, options...),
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
	action, _, delta, err := w.service.repo.SetAction(ctx, event.UserID, event.VideoID, event.ActionType, event.Active, event.IdempotencyKey, version)
	// 入队后视频已删除或消息类型无效，重复入队无法恢复。数据库故障仍由 MQ 重试。
	if errors.Is(err, domaininteraction.ErrVideoNotFound) || errors.Is(err, domaininteraction.ErrInvalidActionType) {
		err = nil
	}
	if err == nil && event.EffectsOnCommit && action != nil {
		err = w.service.recordActionChange(ctx, action, delta, event.OccurredAt)
		// 通知失败后 MQ 重投，行为版本已提交。按原事件 ID 补通知，不重复计分。
		if delta == 0 && event.Redelivered && action.Version == version && action.Active() && action.ActionType == domaininteraction.ActionTypeLike {
			err = w.service.notifyLike(ctx, action)
		}
	}
	if w.cache != nil && (err == nil || action != nil) {
		// 缓存清理失败时由短 TTL 兜底，无需重复消费。
		_ = w.cache.ClearAction(ctx, event)
	}
	return err
}
