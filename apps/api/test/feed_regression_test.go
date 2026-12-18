package test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	feed "GCFeed/internal/application/feed"
	video "GCFeed/internal/application/video"
	domainfeed "GCFeed/internal/domain/feed"
	domainvideo "GCFeed/internal/domain/video"
)

type gatedPageRepo struct {
	*memoryFeedRepo
	calls   int
	release chan struct{}
}

func (r *gatedPageRepo) ListTimelinePage(ctx context.Context, c *domainfeed.TimelineCursor, limit int) ([]*domainfeed.FeedPageItem, error) {
	r.calls++
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.release:
		return r.memoryFeedRepo.ListTimelinePage(ctx, c, limit)
	}
}

func TestTimelineSharedLoadCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &gatedPageRepo{memoryFeedRepo: newMemoryFeedRepo(seedFeedItems()), release: make(chan struct{})}
		svc := feed.New(r, feed.WithFeedCache(newMemoryFeedCache()))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 2)
		get := func(ctx context.Context) {
			p, err := svc.GetTimelineFeed(ctx, "", 2)
			if err == nil && len(p.Items) != 2 {
				err = errors.New("empty page")
			}
			done <- err
		}
		go get(ctx)
		synctest.Wait()
		go get(context.Background())
		synctest.Wait()
		cancel()
		synctest.Wait()
		if r.calls != 1 || len(done) != 1 {
			t.Fatalf("calls=%d exits=%d, expected only the cancelled caller", r.calls, len(done))
		}
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("first caller should leave with its own cancellation")
		}
		close(r.release)
		if err := <-done; err != nil || r.calls != 1 {
			t.Fatalf("shared read: calls=%d err=%v", r.calls, err)
		}
	})
}

func TestTimelineDeletedPage(t *testing.T) {
	r := newMemoryFeedRepo(seedFeedItems())
	c := newMemoryFeedCache()
	svc := feed.New(r, feed.WithFeedCache(c))
	if _, err := svc.GetTimelineFeed(t.Context(), "", 2); err != nil {
		t.Fatal(err)
	}
	c.MarkVideoDeletedForTest(3)
	c.MarkVideoDeletedForTest(2)
	r.items = r.items[:1]
	p, err := svc.GetTimelineFeed(t.Context(), "", 2)
	if err != nil || len(p.Items) != 1 || p.Items[0].VideoID != 1 || p.HasMore {
		t.Fatalf("got %+v %v", p, err)
	}
}

type brokenFeedIndex struct{ *memoryFeedCache }

func (c brokenFeedIndex) ListFollowingIndexPage(context.Context, int64, []int64, *domainfeed.TimelineCursor, int) ([]*domainfeed.FeedPageItem, bool, error) {
	return nil, false, errors.New("redis offline")
}

func (c brokenFeedIndex) ListHotSnapshotPage(context.Context, string, domainfeed.HotCursor, int) ([]*domainfeed.FeedPageItem, error) {
	return nil, errors.New("redis offline")
}

func (c brokenFeedIndex) FilterDeletedVideos(context.Context, []int64) (map[int64]bool, error) {
	return nil, errors.New("redis offline")
}

func TestFeedIndexErrorAndRecovery(t *testing.T) {
	r := newMemoryFeedRepo(seedFollowingFeedItems())
	r.FollowForTest(42, 200)
	mem := newMemoryFeedCache()
	svc := feed.New(r, feed.WithFeedCache(brokenFeedIndex{mem}))
	p, err := svc.GetFeed(t.Context(), feed.FeedRequest{ViewerID: 42, Scene: domainfeed.SceneFollowing, Limit: 2})
	if err != nil || len(p.Items) != 1 || p.Items[0].VideoID != 2 {
		t.Errorf("following: %+v %v", p, err)
	}
	req := feed.FeedRequest{Scene: domainfeed.SceneHot, Limit: 1}
	fallback, err := svc.GetFeed(t.Context(), req)
	if err != nil || len(fallback.Items) != 1 || !fallback.HasMore {
		t.Fatalf("fallback: %+v %v", fallback, err)
	}
	req.Cursor = fallback.NextCursor
	page, err := feed.New(r, feed.WithFeedCache(mem)).GetFeed(t.Context(), req)
	if err != nil || len(page.Items) != 1 || page.Items[0].VideoID == fallback.Items[0].VideoID {
		t.Fatalf("continued cumulative ranking: %+v %v", page, err)
	}
}

func TestFollowingStaleInbox(t *testing.T) {
	items := seedFollowingFeedItems()
	r := newMemoryFeedRepo(items)
	r.FollowForTest(42, 200)
	c := newMemoryFeedCache()
	c.AddInboxItemsForTest([]int64{42}, feedPageItemFromFeedItem(items[2]))
	c.AddInboxItemsForTest([]int64{42}, feedPageItemFromFeedItem(items[1]))
	p, err := feed.New(r, feed.WithFeedCache(c)).GetFeed(t.Context(), feed.FeedRequest{ViewerID: 42, Scene: domainfeed.SceneFollowing, Limit: 1})
	if err != nil || len(p.Items) != 1 || p.Items[0].VideoID != 2 || p.HasMore {
		t.Fatalf("stale inbox: %+v %v", p, err)
	}
}

func TestDeletedMarkerReadFailure(t *testing.T) {
	r := newMemoryFeedRepo(seedFeedItems())
	c := newMemoryFeedCache()
	if _, err := feed.New(r, feed.WithFeedCache(c)).GetTimelineFeed(t.Context(), "", 3); err != nil {
		t.Fatal(err)
	}
	r.items = r.items[:1]
	p, err := feed.New(r, feed.WithFeedCache(brokenFeedIndex{c})).GetTimelineFeed(t.Context(), "", 3)
	if err != nil || len(p.Items) != 1 || p.Items[0].VideoID != 1 {
		t.Fatalf("stale cards: %+v %v", p, err)
	}
}

type failingWarmup struct{}

func (failingWarmup) PreheatFeedVideo(context.Context, int64, time.Duration) error {
	return errors.New("warmup failed")
}

func TestFanoutDespiteWarmupError(t *testing.T) {
	for _, n := range []int{9999, 10000} {
		r := &memoryFanoutRepo{followerCount: n, followerIDs: []int64{42}}
		c := &memoryFollowingIndex{}
		err := video.NewFanoutWorker(r, nil, c, failingWarmup{}).HandleVideoPublished(t.Context(), &video.PublishedEvent{VideoID: 7, AuthorID: 1, PublishedAt: time.Now()})
		if err != nil || n == 9999 && len(c.inboxUsers) != 1 || n == 10000 && c.outboxVideoID != 7 {
			t.Errorf("followers=%d cache=%+v err=%v", n, c, err)
		}
	}
}

type markerRetry struct{ calls int }

func (m *markerRetry) MarkVideoDeleted(context.Context, int64) error {
	m.calls++
	if m.calls == 1 {
		return errors.New("first attempt failed")
	}
	return nil
}

func TestDeleteRetryMarker(t *testing.T) {
	marker := &markerRetry{}
	s := video.New(newMemoryVideoRepo(), video.WithDeletedVideoMarker(marker))
	p, err := s.CreatePublished(t.Context(), 42, "video", "", "https://example.com/1.mp4", "https://example.com/1.jpg", "key")
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{42, 43, 42} {
		err = s.Delete(t.Context(), uid, p.Video.ID)
		if uid == 43 && !errors.Is(err, domainvideo.ErrVideoPermissionDenied) || uid == 42 && err != nil {
			t.Fatal(uid, err)
		}
	}
	if marker.calls != 2 {
		t.Fatalf("marker attempts: %d", marker.calls)
	}
}
