package applicationinteraction

import (
	domaininteraction "GCFeed/internal/domain/interaction"
	inframetrics "GCFeed/internal/infra/metrics"
	"context"
	"log"
	"time"
)

type CountRepository interface {
	ReconcileCounts(ctx context.Context, after int64, limit int) ([]domaininteraction.VideoStat, int64, error)
}

type CountCache interface {
	RepairCounts(ctx context.Context, stats []domaininteraction.VideoStat) error
}

type ActionQueue interface {
	HasReadyActions() (bool, error)
}

// 每次只核对一页，沿主键向后走。失败保留上次游标，下轮重试。
func RunReconciliation(ctx context.Context, repo CountRepository, cache CountCache, queue ActionQueue) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	var cursor int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			start := time.Now()
			batch, cancel := context.WithTimeout(ctx, 15*time.Second)
			next, err := reconcilePage(batch, repo, cache, queue, cursor)
			cancel()
			inframetrics.ObserveWorkerJob("interaction_reconcile", time.Since(start), err)
			if err != nil {
				log.Printf("reconcile interactions after video %d: %v", cursor, err)
				continue
			}
			cursor = next
		}
	}
}

func reconcilePage(ctx context.Context, repo CountRepository, cache CountCache, queue ActionQueue, after int64) (int64, error) {
	stats, next, err := repo.ReconcileCounts(ctx, after, 100)
	if err != nil || len(stats) == 0 {
		return next, err
	}
	busy, err := queue.HasReadyActions()
	if err != nil || busy {
		return next, err
	}
	return next, cache.RepairCounts(ctx, stats)
}
