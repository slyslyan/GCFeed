package infracache

import (
	applicationinteraction "GCFeed/internal/application/interaction"
	domainfeed "GCFeed/internal/domain/feed"
	domaininteraction "GCFeed/internal/domain/interaction"
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func followingTestMember(videoID, authorID int64, publishedAt time.Time) string {
	return fmt.Sprintf("%d:%d:%s", videoID, authorID, publishedAt.UTC().Format(time.RFC3339Nano))
}

func followingTestStreamItems(streams [][]string, authorIDs []int64, limit int) []*domainfeed.FeedPageItem {
	parsed := make([][]*domainfeed.FeedPageItem, len(streams))
	for i, rows := range streams {
		for _, row := range rows {
			if item, ok := feedPageItemFromFollowingMember(row); ok {
				parsed[i] = append(parsed[i], item)
			}
		}
	}
	return mergeFollowingIndexes(parsed, authorIDs, limit)
}

func followingTestVideoIDs(items []*domainfeed.FeedPageItem) []int64 {
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.VideoID)
	}
	return ids
}

func TestMergeFollowingIndexes(t *testing.T) {
	// 每个源已按完整发布时间、视频 ID 降序。
	t1 := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	inbox := []string{
		followingTestMember(202, 2, t1),
		followingTestMember(101, 1, t1),
	}
	// 大 V 10 的 outbox: 101 与 inbox 同视频同时间(score 相同); 303 是最旧的视频。
	outboxA := []string{
		followingTestMember(101, 10, t1),
		followingTestMember(303, 10, t2),
	}
	// 作者 99 不在关注列表,应被过滤。
	outboxB := []string{
		followingTestMember(404, 99, t1),
	}
	streams := [][]string{inbox, outboxA, outboxB}
	authorIDs := []int64{10}

	t.Run("按score降序合并,去重保留inbox版,过滤非关注作者", func(t *testing.T) {
		items := followingTestStreamItems(streams, authorIDs, 5)
		want := []int64{202, 101, 303}
		if got := followingTestVideoIDs(items); !slices.Equal(got, want) {
			t.Fatalf("merge order = %v, want %v", got, want)
		}
		if len(items) != 3 {
			t.Fatalf("len = %d, want 3", len(items))
		}
		if items[1].AuthorID != 1 {
			t.Fatalf("video 101 kept outbox copy (author=%d), want inbox copy (author=1)", items[1].AuthorID)
		}
	})

	t.Run("limit截断并提前终止", func(t *testing.T) {
		items := followingTestStreamItems(streams, authorIDs, 2)
		if got := followingTestVideoIDs(items); !slices.Equal(got, []int64{202, 101}) {
			t.Fatalf("limit merge = %v, want [202 101]", got)
		}
	})

	t.Run("空流返回空", func(t *testing.T) {
		items := followingTestStreamItems([][]string{{}, {}}, nil, 5)
		if len(items) != 0 {
			t.Fatalf("empty streams got %v, want empty", items)
		}
	})

	t.Run("limit<=0返回空", func(t *testing.T) {
		items := followingTestStreamItems(streams, authorIDs, 0)
		if len(items) != 0 {
			t.Fatalf("limit 0 got %v, want empty", items)
		}
	})
}

func TestSingleVideoActionHash(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for Redis Lua tests")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	ctx := context.Background()
	cache := NewFeedCache(client)
	const like = domaininteraction.ActionTypeLike
	const favorite = domaininteraction.ActionTypeFavorite
	videoID := time.Now().UnixMicro()
	key := feedStatKey(videoID)
	defer client.Del(ctx, key, interactionActionKey(42, videoID, like), interactionActionKey(43, videoID, favorite), interactionActionKey(43, videoID, like))
	initial := &domaininteraction.ActionSnapshot{VideoStat: domaininteraction.VideoStat{VideoID: videoID, LikeCount: 20, FavoriteCount: 6, CommentCount: 3}, Status: domaininteraction.ActionStatusCanceled}
	write := func(uid int64, kind string, active bool, idem string) *applicationinteraction.ActionStateResult {
		t.Helper()
		result, err := cache.SetActionState(ctx, uid, videoID, kind, active, idem, initial)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	check := func(likes, favorites, comments int) {
		t.Helper()
		stats, err := cache.GetStats(ctx, []int64{videoID, videoID + 1})
		if err != nil {
			t.Fatal(err)
		}
		v := stats[videoID]
		if len(stats) != 1 || v == nil || v.LikeCount != likes || v.FavoriteCount != favorites || v.CommentCount != comments {
			t.Fatalf("stat=%+v want %d/%d/%d", v, likes, favorites, comments)
		}
	}
	first := write(42, like, true, "A")
	if !first.Active || first.LikeCount != 21 || first.Delta != 1 {
		t.Fatalf("first %+v", first)
	}
	if retry := write(42, like, true, "A"); retry.Delta != 0 || retry.LikeCount != 21 {
		t.Fatalf("retry %+v", retry)
	}
	if r := write(42, like, false, "A"); !r.Active || r.Delta != 0 {
		t.Fatalf("same key %+v", r)
	}
	// 旧回源和评论写入不能覆盖在途点赞；另一用户的收藏也不能被清掉。
	if err := cache.SetStats(ctx, map[int64]*domainfeed.FeedStat{videoID: {VideoID: videoID, LikeCount: 1}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cache.SetCommentCount(ctx, videoID, 4); err != nil {
		t.Fatal(err)
	}
	f := write(43, favorite, true, "F")
	if f.FavoriteCount != 7 || f.Delta != 1 {
		t.Fatalf("favorite %+v", f)
	}
	check(21, 7, 4)
	// 不同用户的赞直接累加到同一份总数，取消只影响本人的那一次。
	if got := write(43, like, true, "C"); got.LikeCount != 22 || got.FavoriteCount != 7 {
		t.Fatalf("second user %+v", got)
	}
	if n, err := client.HLen(ctx, key).Result(); err != nil || n != 3 {
		t.Fatalf("expected exactly three counter fields, got %d, err=%v", n, err)
	}
	if undo := write(42, like, false, "B"); undo.Delta != -1 || undo.Active || undo.LikeCount != 21 {
		t.Fatalf("undo %+v", undo)
	}
	check(21, 7, 4)
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	// 视频统计过期但个人状态仍在，以已落库的统计重建，重复点赞不再增加。
	initial.LikeCount, initial.FavoriteCount, initial.CommentCount = 21, 7, 4
	if r := write(43, like, true, "C"); r.Delta != 0 || r.LikeCount != 21 {
		t.Fatalf("rebuild %+v", r)
	}
	check(21, 7, 4)
	if r := write(43, favorite, false, "G"); r.Delta != -1 || r.FavoriteCount != 6 {
		t.Fatalf("unfavorite %+v", r)
	}
	check(21, 6, 4)
}

func TestConcurrentActionLua(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for Redis Lua tests")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	ctx := context.Background()
	videoID := time.Now().UnixMicro()
	key := feedStatKey(videoID)
	defer client.Del(ctx, key, interactionActionKey(42, videoID, domaininteraction.ActionTypeLike), interactionActionKey(43, videoID, domaininteraction.ActionTypeFavorite))
	cache := NewFeedCache(client)
	initial := &domaininteraction.ActionSnapshot{VideoStat: domaininteraction.VideoStat{VideoID: videoID}, Status: domaininteraction.ActionStatusCanceled}
	const workers = 32
	var wg sync.WaitGroup
	deltas := make(chan int, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := cache.SetActionState(ctx, 42, videoID, domaininteraction.ActionTypeLike, true, "", initial)
			if err != nil {
				t.Error(err)
				return
			}
			deltas <- r.Delta
		}()
	}
	wg.Wait()
	close(deltas)
	total := 0
	for n := range deltas {
		total += n
	}
	if total != 1 || client.HGet(ctx, key, "like_count").Val() != "1" {
		t.Fatalf("duplicate concurrent likes, total %d", total)
	}
	// 从未收藏的用户取消，不改计数。
	r, err := cache.SetActionState(ctx, 43, videoID, domaininteraction.ActionTypeFavorite, false, "Z", initial)
	if err != nil || r.Active || r.Delta != 0 || r.FavoriteCount != 0 {
		t.Fatalf("first cancel %+v err=%v", r, err)
	}
}

// TestHotSnapshotRedis 使用独立空库，避免污染当前分钟的实际热榜。
func TestHotEventDedupRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for Redis tests")
	}
	ctx := t.Context()
	client := redis.NewClient(&redis.Options{Addr: addr, DB: 14})
	defer client.Close()
	if n, err := client.DBSize(ctx).Result(); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Skip("hot dedup test requires an empty Redis DB 14")
	}
	cache := NewFeedCache(client)
	now := time.Now().UTC().Truncate(time.Minute)
	at := now.Add(-5 * time.Minute)
	bucket, member := hotMinuteKey(at), hotRankMember(123)
	windows := []string{hotWindowKey(now), hotWindowKey(now.Add(time.Minute))}
	defer client.Del(ctx, bucket, bucket+":events", windows[0], windows[1])
	// 窗口损坏时不能先写分钟桶，修复后重投只计一次。覆盖测试恰好跨分钟的情况。
	for _, key := range windows {
		if err := client.Set(ctx, key, "invalid", time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := cache.AddHotScore(ctx, 123, 3, at, "like"); err == nil || client.Exists(ctx, bucket).Val() != 0 {
		t.Fatal("bad window should fail before changing the bucket")
	}
	for _, key := range windows {
		client.Del(ctx, key)
		if err := client.ZAdd(ctx, key, redis.Z{Member: member}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			if err := cache.AddHotScore(ctx, 123, 3, at, "like"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if score, err := client.ZScore(ctx, bucket, member).Result(); err != nil || score != 3 {
		t.Fatalf("event minute score=%v err=%v", score, err)
	}
	if total := client.ZScore(ctx, windows[0], member).Val() + client.ZScore(ctx, windows[1], member).Val(); total != 3 {
		t.Fatalf("cached window received %v points", total)
	}
	if ttl := client.TTL(ctx, bucket+":events").Val(); ttl <= 0 || ttl > hotMinuteBucketTTL {
		t.Fatalf("invalid dedup TTL: %s", ttl)
	}
	for i := 0; i < 2; i++ {
		if err := cache.AddHotScore(ctx, 123, -3, at, "unlike"); err != nil {
			t.Fatal(err)
		}
	}
	if score, err := client.ZScore(ctx, bucket, member).Result(); err != nil || score != 0 {
		t.Fatalf("duplicate cancellation: score=%v err=%v", score, err)
	}
	if err := cache.AddHotScore(ctx, 123, 3, now.Add(-time.Hour), "expired"); err != nil || client.Exists(ctx, hotMinuteKey(now.Add(-time.Hour))).Val() != 0 {
		t.Fatal("late event re-entered the ranking")
	}
}

func TestHotSnapshotRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set, skip Redis integration test")
	}
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr, DB: 15})
	t.Cleanup(func() { _ = client.Close() })
	if n, err := client.DBSize(ctx).Result(); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Skip("hot snapshot test requires an empty Redis DB 15")
	}
	cache := NewFeedCache(client)
	const list = "feed:hot:snapshot:v1:user:42"
	const version = list + ":version"
	keys := []string{list, version}
	t.Cleanup(func() { client.Del(ctx, keys...) })
	add := func(id int64, delta int, at time.Time) {
		t.Helper()
		keys = append(keys, hotMinuteKey(at))
		if err := cache.AddHotScore(ctx, id, delta, at, ""); err != nil {
			t.Fatal(err)
		}
	}
	page := func(id string, offset, count int) []int64 {
		t.Helper()
		if offset == 0 {
			keys = append(keys, hotWindowKey(time.Now()))
		}
		rows, err := cache.ListHotSnapshotPage(ctx, "user:42", domainfeed.HotCursor{SnapshotID: id, Offset: offset}, count)
		if err != nil {
			t.Fatal(err)
		}
		var result []int64
		for _, row := range rows {
			result = append(result, row.VideoID)
		}
		return result
	}

	// 跨桶抵消、负分和窗口外的数据都不入榜。
	now := time.Now()
	add(200, 1000, now.Add(-65*time.Minute))
	add(201, 3, now.Add(-2*time.Minute))
	add(201, -3, now)
	add(202, -5, now)
	if got := page("empty", 0, 10); len(got) != 0 {
		t.Fatalf("unexpected nonpositive or expired rows: %v", got)
	}
	add(202, 4, time.Now())
	for i := int64(1); i <= 101; i++ {
		add(i, 3, time.Now())
	}
	if got := page("first", 0, 10); len(got) != 10 || got[0] != 101 || got[9] != 92 {
		t.Fatalf("tie order: %v", got)
	}
	if n, err := client.LLen(ctx, list).Result(); err != nil || n != 100 {
		t.Fatalf("snapshot size = %d, err = %v", n, err)
	}

	// 更新当分钟分数，同时缩短过期时间，旧榜要保持顺序并续期。
	add(1, 500, time.Now().Add(-time.Minute))
	add(200, 1000, time.Now().Add(-65*time.Minute))
	add(101, -3, time.Now())
	for _, key := range []string{list, version} {
		if !client.Expire(ctx, key, time.Minute).Val() {
			t.Fatalf("missing %s", key)
		}
	}
	if got := page("first", 90, 11); len(got) != 10 || got[0] != 11 || got[9] != 2 {
		t.Fatalf("unexpected tail: %v", got)
	}
	for _, key := range []string{list, version} {
		if ttl := client.TTL(ctx, key).Val(); ttl < hotSnapshotTTL-time.Minute || ttl > hotSnapshotTTL {
			t.Fatalf("ttl(%s) = %s", key, ttl)
		}
	}

	if got := page("second", 0, 3); !slices.Equal(got, []int64{1, 100, 99}) {
		t.Fatalf("refresh: %v", got)
	}
	if got := page("first", 1, 3); len(got) != 0 {
		t.Fatalf("stale cursor read new list: %v", got)
	}
	// 读与刷新并发时，旧游标只允许返回旧结果或失效信号。
	const largeID int64 = 9007199254740993
	add(largeID, 10000, time.Now())
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 16 {
		wg.Go(func() {
			<-start
			rows, err := cache.ListHotSnapshotPage(ctx, "user:42", domainfeed.HotCursor{SnapshotID: "second", Offset: 1}, 1)
			if err != nil || (len(rows) > 0 && rows[0].VideoID != 100) {
				t.Errorf("cross-version read: rows=%v err=%v", rows, err)
			}
		})
	}
	close(start)
	got := page("third", 0, 2)
	wg.Wait()
	if !slices.Equal(got, []int64{largeID, 1}) {
		t.Fatalf("large video ID or new order lost: %v", got)
	}

	client.Del(ctx, list)
	if got := page("third", 1, 3); len(got) != 0 || client.Exists(ctx, list).Val() != 0 {
		t.Fatalf("missing snapshot must not rebuild on continuation: %v", got)
	}
}

func TestRedisFirstMissAndRepair(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for Lua")
	}
	ctx := t.Context()
	c := redis.NewClient(&redis.Options{Addr: addr})
	defer c.Close()
	cache := NewFeedCache(c)
	id := time.Now().UnixMicro()
	const kind = domaininteraction.ActionTypeLike
	key, state := feedStatKey(id), interactionActionKey(42, id, kind)
	defer c.Del(ctx, key, state, deletedVideoKey(id))
	write := func(active bool, s *domaininteraction.ActionSnapshot) (*applicationinteraction.ActionStateResult, error) {
		return cache.SetActionState(ctx, 42, id, kind, active, "", s)
	}
	if r, err := write(true, nil); r != nil || err != nil || c.Exists(ctx, key, state).Val() != 0 {
		t.Fatalf("miss must be read only: %+v %v", r, err)
	}
	snap := &domaininteraction.ActionSnapshot{VideoStat: domaininteraction.VideoStat{VideoID: id, CommentCount: 4}, Status: domaininteraction.ActionStatusCanceled}
	if r, err := write(true, snap); err != nil || r == nil || r.LikeCount != 1 {
		t.Fatalf("fill: %+v %v", r, err)
	}
	if r, err := write(true, snap); err != nil || r == nil || r.Delta != 0 || r.LikeCount != 1 {
		t.Fatalf("delayed fill overwrote a newer like: %+v %v", r, err)
	}
	if err := c.HDel(ctx, key, "favorite_count").Err(); err != nil {
		t.Fatal(err)
	}
	if r, err := write(false, nil); err != nil || r != nil || c.HGet(ctx, key, "like_count").Val() != "1" {
		t.Fatalf("partial miss: %+v %v", r, err)
	}
	if r, err := write(true, snap); err != nil || r == nil || r.LikeCount != 1 {
		t.Fatalf("partial restore: %+v %v", r, err)
	}
	repair := []domaininteraction.VideoStat{{VideoID: id, LikeCount: 0, FavoriteCount: 2}, {VideoID: id + 1, LikeCount: 1}}
	if err := cache.RepairCounts(ctx, repair); err != nil || c.HGet(ctx, key, "like_count").Val() != "1" || c.Exists(ctx, feedStatKey(id+1)).Val() != 0 {
		t.Fatalf("pending or absent key touched: %v", err)
	}
	if err := c.Expire(ctx, key, time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	if r, err := write(true, nil); err != nil || r == nil || r.Delta != 0 || c.TTL(ctx, key).Val() > time.Hour {
		t.Fatalf("retry delayed reconciliation: %+v %v", r, err)
	}
	if err := cache.RepairCounts(ctx, repair); err != nil {
		t.Fatal(err)
	}
	stats, err := cache.GetStats(ctx, []int64{id})
	got := stats[id]
	if err != nil || got == nil || got.LikeCount != 0 || got.FavoriteCount != 2 || got.CommentCount != 4 || c.TTL(ctx, key).Val() > time.Hour || c.TTL(ctx, key).Val() <= 0 {
		t.Fatalf("repair changed comments/TTL or left stale counts: %+v %v", got, err)
	}
	if err := c.HSet(ctx, state, "verified_until", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if r, err := write(false, nil); r != nil || err != nil {
		t.Fatalf("expired state must recheck publication: %+v %v", r, err)
	}
	if err := c.Expire(ctx, state, time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	if r, err := write(false, snap); err != nil || r == nil || r.Active || r.Delta != 0 {
		t.Fatalf("expired state must use committed cancellation: %+v %v", r, err)
	}
	if err := cache.MarkVideoDeleted(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := write(true, snap); err != domaininteraction.ErrVideoNotFound {
		t.Fatalf("delete during SQL read: %v", err)
	}
}
