package applicationinteraction

import (
	domaininteraction "GCFeed/internal/domain/interaction"
	"context"
	"testing"
)

type countTestStore struct {
	busy     bool
	probeErr error
	writes   int
}

func (s *countTestStore) ReconcileCounts(_ context.Context, after int64, limit int) ([]domaininteraction.VideoStat, int64, error) {
	return []domaininteraction.VideoStat{{VideoID: after + 1}}, after + 1, nil
}
func (s *countTestStore) HasReadyActions() (bool, error) { return s.busy, s.probeErr }
func (s *countTestStore) RepairCounts(_ context.Context, stats []domaininteraction.VideoStat) error {
	s.writes += len(stats)
	return nil
}

func TestReconcileDefersCacheOnBacklog(t *testing.T) {
	s := &countTestStore{busy: true}
	next, err := reconcilePage(t.Context(), s, s, s, 42)
	if err != nil || s.writes != 0 || next != 43 {
		t.Fatalf("backlog: writes=%d next=%d err=%v", s.writes, next, err)
	}
	s.busy = false
	s.probeErr = context.DeadlineExceeded
	if _, err = reconcilePage(t.Context(), s, s, s, next); err != s.probeErr || s.writes != 0 {
		t.Fatalf("probe error: writes=%d err=%v", s.writes, err)
	}
	s.probeErr = nil
	if _, err = reconcilePage(t.Context(), s, s, s, next); err != nil || s.writes != 1 {
		t.Fatalf("drained: writes=%d err=%v", s.writes, err)
	}
}
