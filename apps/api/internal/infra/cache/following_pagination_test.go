package infracache

import (
	"context"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	domainfeed "GCFeed/internal/domain/feed"

	"github.com/redis/go-redis/v9"
)

func TestFollowingPageSortAndCursorRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR to test Redis indexes")
	}
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	cache := NewFeedCache(client)
	viewer := time.Now().UnixMicro()
	author := viewer + 1
	defer client.Del(ctx, followingInboxKey(viewer), followingAuthorOutboxKey(author))
	at := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	add := func(id int64, delta time.Duration, inbox, outbox bool) {
		t.Helper()
		item := &domainfeed.FeedPageItem{VideoID: id, PublishedAt: at.Add(delta)}
		if inbox {
			if err := cache.AddInboxItems(ctx, author, []int64{viewer}, item, 1000); err != nil {
				t.Fatal(err)
			}
		}
		if outbox {
			if err := cache.AddAuthorOutboxItem(ctx, author, item, 500); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 相同 member 重投、不同 ID 同分、同一视频在推拉两路重叠。
	add(105, 0, true, false)
	add(105, 0, true, false)
	add(1000105, 0, true, true)
	add(99, 0, true, false)
	add(4000001, 0, true, false)
	add(2, time.Millisecond, true, false)
	add(1, 2*time.Millisecond, false, true)
	add(10, -time.Second, true, true)
	add(3, time.Second, false, true)
	want := []int64{3, 1, 2, 4000001, 1000105, 105, 99, 10}
	for _, size := range []int{1, 2, 3, 4, 8, 9} {
		var cur *domainfeed.TimelineCursor
		var got []int64
		for len(got) <= len(want) {
			items, ok, err := cache.ListFollowingIndexPage(ctx, viewer, []int64{author}, cur, size)
			if !ok || err != nil || len(items) > size {
				t.Fatalf("size=%d ok=%t err=%v page=%v", size, ok, err, items)
			}
			if len(items) == 0 {
				break
			}
			got = append(got, followingTestVideoIDs(items)...)
			last := items[len(items)-1]
			cur = &domainfeed.TimelineCursor{PublishedAt: last.PublishedAt, VideoID: last.VideoID}
		}
		if !slices.Equal(got, want) {
			t.Errorf("limit %d: got %v, want %v", size, got, want)
		}
	}
}

func TestDeleteRemovesCardAndExpiresIndependently(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR to test Redis")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	ctx := t.Context()
	c := NewFeedCache(client)
	id := time.Now().UnixMicro()
	key := "video:deleted:v2:" + strconv.FormatInt(id, 10)
	defer client.Del(ctx, key, feedCardKey(id))
	if err := client.Set(ctx, feedCardKey(id), "stale", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkVideoDeleted(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n, err := client.Exists(ctx, feedCardKey(id)).Result(); err != nil || n != 0 {
		t.Fatal("stale card", n, err)
	}
	if ttl, err := client.TTL(ctx, key).Result(); err != nil || ttl <= time.Minute*29 || ttl > deletedVideoMarkerTTL {
		t.Fatal("independent expiration", ttl, err)
	}
	deleted, err := c.FilterDeletedVideos(ctx, []int64{id, id + 1})
	if err != nil || !deleted[id] || deleted[id+1] {
		t.Fatal(deleted, err)
	}
}
