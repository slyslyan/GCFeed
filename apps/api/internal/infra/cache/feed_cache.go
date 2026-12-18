package infracache

import (
	applicationfeed "GCFeed/internal/application/feed"
	applicationinteraction "GCFeed/internal/application/interaction"
	domainfeed "GCFeed/internal/domain/feed"
	domaininteraction "GCFeed/internal/domain/interaction"
	inframetrics "GCFeed/internal/infra/metrics"
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const hotWindowMinutes = 60
const hotMinuteBucketTTL = 2 * time.Hour
const hotWindowCacheTTL = 2 * time.Minute
const hotSnapshotTTL = 30 * time.Minute

// 计数用固定窗口，热点视频持续写入也不会让旧数据无限续期。
const actionStatTTL = 15 * time.Second
const followingIndexKeyTTL = 30 * 24 * time.Hour

// 删除标记 TTL 必须大于卡片缓存 TTL(15 分钟),否则标记先过期会重现残留窗口。
const deletedVideoMarkerTTL = 30 * time.Minute
const deletedVideoSetKey = "video:deleted:v1"

type redisCacheClient interface {
	redis.Cmdable
	Pipeline() redis.Pipeliner
}

// FeedCache 使用 Redis 保存 Feed 查询结果。
type FeedCache struct {
	client redisCacheClient
}

// NewFeedCache 创建 Feed 结果缓存。
func NewFeedCache(client redisCacheClient) *FeedCache {
	return &FeedCache{client: client}
}

// GetPage 读取缓存中的轻量 Feed 页。
func (c *FeedCache) GetPage(ctx context.Context, key string) (*applicationfeed.FeedPage, bool, error) {
	content, err := c.client.Get(ctx, key).Bytes()
	if err == redis.Nil {
		inframetrics.ObserveCacheRead("page", 1, 0, nil)
		return nil, false, nil
	}
	if err != nil {
		inframetrics.ObserveCacheRead("page", 1, 0, err)
		return nil, false, err
	}

	var page applicationfeed.FeedPage
	if err := json.Unmarshal(content, &page); err != nil {
		inframetrics.ObserveCacheRead("page", 1, 0, err)
		return nil, false, err
	}
	inframetrics.ObserveCacheRead("page", 1, 1, nil)
	return &page, true, nil
}

// SetPage 写入轻量 Feed 页，并设置过期时间。
func (c *FeedCache) SetPage(ctx context.Context, key string, page *applicationfeed.FeedPage, ttl time.Duration) error {
	content, err := json.Marshal(page)
	if err != nil {
		inframetrics.ObserveCacheWrite("page", 1, err)
		return err
	}
	err = c.client.Set(ctx, key, content, ttl).Err()
	inframetrics.ObserveCacheWrite("page", 1, err)
	return err
}

// GetCards 批量读取视频卡片缓存。
func (c *FeedCache) GetCards(ctx context.Context, videoIDs []int64) (map[int64]*domainfeed.FeedCard, error) {
	cards := map[int64]*domainfeed.FeedCard{}
	if len(videoIDs) == 0 {
		return cards, nil
	}

	values, err := c.client.MGet(ctx, cacheKeys(videoIDs, feedCardKey)...).Result()
	if err != nil {
		inframetrics.ObserveCacheRead("card", len(videoIDs), 0, err)
		return nil, err
	}
	for index, value := range values {
		content, ok := cacheValueBytes(value)
		if !ok {
			continue
		}
		var card domainfeed.FeedCard
		if err := json.Unmarshal(content, &card); err != nil {
			continue
		}
		if card.VideoID <= 0 {
			card.VideoID = videoIDs[index]
		}
		cards[card.VideoID] = &card
	}
	inframetrics.ObserveCacheRead("card", len(videoIDs), len(cards), nil)
	return cards, nil
}

// SetCards 批量写入视频卡片缓存。
func (c *FeedCache) SetCards(ctx context.Context, cards map[int64]*domainfeed.FeedCard, ttl time.Duration) error {
	pipe := c.client.Pipeline()
	queued := false

	for _, card := range cards {
		if card == nil || card.VideoID <= 0 {
			continue
		}
		content, err := json.Marshal(card)
		if err != nil {
			return err
		}
		pipe.Set(ctx, feedCardKey(card.VideoID), content, ttl)
		queued = true
	}
	if !queued {
		return nil
	}
	_, err := pipe.Exec(ctx)
	inframetrics.ObserveCacheWrite("card", len(cards), err)
	return err
}

// MarkVideoDeleted 把已删除视频写入 Redis 删除标记集合,Feed 组装时按标记过滤,
// 关闭软删后卡片缓存残留窗口。标记是尽力而为的缓存写,失败不影响删除本身。
// 注意: 若未来增加"恢复发布"流程,恢复时必须 SREM 移出标记,否则恢复后仍被过滤。
func (c *FeedCache) MarkVideoDeleted(ctx context.Context, videoID int64) error {
	if videoID <= 0 {
		return nil
	}
	pipe := c.client.Pipeline()
	pipe.SAdd(ctx, deletedVideoSetKey, videoID)
	pipe.Expire(ctx, deletedVideoSetKey, deletedVideoMarkerTTL)
	_, err := pipe.Exec(ctx)
	inframetrics.ObserveCacheWrite("deleted_video", 1, err)
	return err
}

// FilterDeletedVideos 批量检查 videoIDs 中哪些命中了删除标记集合。
func (c *FeedCache) FilterDeletedVideos(ctx context.Context, videoIDs []int64) (map[int64]bool, error) {
	deleted := map[int64]bool{}
	if len(videoIDs) == 0 {
		return deleted, nil
	}
	members := make([]interface{}, 0, len(videoIDs))
	for _, videoID := range videoIDs {
		members = append(members, videoID)
	}
	flags, err := c.client.SMIsMember(ctx, deletedVideoSetKey, members...).Result()
	if err != nil {
		inframetrics.ObserveCacheRead("deleted_video", len(videoIDs), 0, err)
		return nil, err
	}
	for index, flag := range flags {
		if flag {
			deleted[videoIDs[index]] = true
		}
	}
	inframetrics.ObserveCacheRead("deleted_video", len(videoIDs), len(deleted), nil)
	return deleted, nil
}

// GetStats 每条视频只读三个计数字段，不读取其他用户的临时操作。
func (c *FeedCache) GetStats(ctx context.Context, videoIDs []int64) (map[int64]*domainfeed.FeedStat, error) {
	stats := make(map[int64]*domainfeed.FeedStat, len(videoIDs))
	if len(videoIDs) == 0 {
		return stats, nil
	}
	pipe := c.client.Pipeline()
	cmds := make([]*redis.SliceCmd, len(videoIDs))
	for i, id := range videoIDs {
		cmds[i] = pipe.HMGet(ctx, feedStatKey(id), "like_count", "favorite_count", "comment_count")
	}
	if _, err := pipe.Exec(ctx); err != nil {
		inframetrics.ObserveCacheRead("stat", len(videoIDs), 0, err)
		return nil, err
	}
	for i, cmd := range cmds {
		var counts struct {
			Likes     int `redis:"like_count"`
			Favorites int `redis:"favorite_count"`
			Comments  int `redis:"comment_count"`
		}
		if v := cmd.Val(); len(v) != 3 || v[0] == nil || v[1] == nil || v[2] == nil {
			continue
		}
		if err := cmd.Scan(&counts); err != nil {
			continue
		}
		id := videoIDs[i]
		stats[id] = &domainfeed.FeedStat{VideoID: id, LikeCount: counts.Likes, FavoriteCount: counts.Favorites, CommentCount: counts.Comments}
	}
	inframetrics.ObserveCacheRead("stat", len(videoIDs), len(stats), nil)
	return stats, nil
}

// 旧的 Feed 回源或预热可能晚于 Lua，已有计数不能被回填覆盖。
const fillStatScript = `
if redis.call('EXISTS', KEYS[1]) == 0 then
    redis.call('HSET', KEYS[1], 'like_count', ARGV[1], 'favorite_count', ARGV[2], 'comment_count', ARGV[3])
    redis.call('PEXPIRE', KEYS[1], ARGV[4])
end
return 1
`

func (c *FeedCache) SetStats(ctx context.Context, stats map[int64]*domainfeed.FeedStat, ttl time.Duration) error {
	pipe := c.client.Pipeline()
	for _, stat := range stats {
		if stat == nil || stat.VideoID <= 0 {
			continue
		}
		pipe.Eval(ctx, fillStatScript, []string{feedStatKey(stat.VideoID)}, stat.LikeCount, stat.FavoriteCount, stat.CommentCount, ttl.Milliseconds())
	}
	if pipe.Len() == 0 {
		return nil
	}
	_, err := pipe.Exec(ctx)
	inframetrics.ObserveCacheWrite("stat", len(stats), err)
	return err
}

// 评论同步落库，只改现有缓存的评论数，不用较旧的 MySQL 快照覆盖待落库的赞和收藏。
var commentCountScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
    redis.call('HSET', KEYS[1], 'comment_count', ARGV[1])
end
return 1
`)

func (c *FeedCache) SetCommentCount(ctx context.Context, videoID int64, count int) error {
	err := commentCountScript.Run(ctx, c.client, []string{feedStatKey(videoID)}, count).Err()
	inframetrics.ObserveCacheWrite("stat", 1, err)
	return err
}

func (c *FeedCache) AddInboxItems(ctx context.Context, authorID int64, userIDs []int64, item *domainfeed.FeedPageItem, maxLen int64) error {
	if authorID <= 0 || item == nil || item.VideoID <= 0 || item.PublishedAt.IsZero() || len(userIDs) == 0 {
		return nil
	}
	if maxLen <= 0 {
		maxLen = 1000
	}
	pipe := c.client.Pipeline()
	score := followingIndexScore(item.PublishedAt, item.VideoID)
	member := followingIndexMember(item.VideoID, authorID, item.PublishedAt)
	for _, userID := range userIDs {
		if userID <= 0 {
			continue
		}
		key := followingInboxKey(userID)
		pipe.ZAdd(ctx, key, redis.Z{Score: score, Member: member})
		pipe.ZRemRangeByRank(ctx, key, 0, -maxLen-1)
		pipe.Expire(ctx, key, followingIndexKeyTTL)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (c *FeedCache) AddAuthorOutboxItem(ctx context.Context, authorID int64, item *domainfeed.FeedPageItem, maxLen int64) error {
	if authorID <= 0 || item == nil || item.VideoID <= 0 || item.PublishedAt.IsZero() {
		return nil
	}
	if maxLen <= 0 {
		maxLen = 500
	}
	key := followingAuthorOutboxKey(authorID)
	score := followingIndexScore(item.PublishedAt, item.VideoID)
	member := followingIndexMember(item.VideoID, authorID, item.PublishedAt)
	pipe := c.client.Pipeline()
	pipe.ZAdd(ctx, key, redis.Z{Score: score, Member: member})
	pipe.ZRemRangeByRank(ctx, key, 0, -maxLen-1)
	pipe.Expire(ctx, key, followingIndexKeyTTL)
	_, err := pipe.Exec(ctx)
	return err
}

func (c *FeedCache) ListFollowingIndexPage(ctx context.Context, viewerID int64, authorIDs []int64, cursor *domainfeed.TimelineCursor, limit int) ([]*domainfeed.FeedPageItem, bool, error) {
	if viewerID <= 0 || limit <= 0 {
		return []*domainfeed.FeedPageItem{}, false, nil
	}
	keys := []string{followingInboxKey(viewerID)}
	for _, authorID := range authorIDs {
		if authorID > 0 {
			keys = append(keys, followingAuthorOutboxKey(authorID))
		}
	}

	pipe := c.client.Pipeline()
	cardinalityCommands := make([]*redis.IntCmd, 0, len(keys))
	rangeCommands := make([]*redis.StringSliceCmd, 0, len(keys))
	minScore := "-inf"
	maxScore := "+inf"
	if cursor != nil {
		maxScore = fmt.Sprintf("(%f", followingIndexScore(cursor.PublishedAt, cursor.VideoID))
	}
	for _, key := range keys {
		cardinalityCommands = append(cardinalityCommands, pipe.ZCard(ctx, key))
		rangeCommands = append(rangeCommands, pipe.ZRevRangeByScore(ctx, key, &redis.ZRangeBy{
			Min:   minScore,
			Max:   maxScore,
			Count: int64(limit),
		}))
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, false, err
	}

	hasIndex := false
	for _, cmd := range cardinalityCommands {
		count, err := cmd.Result()
		if err != nil && err != redis.Nil {
			return nil, false, err
		}
		if count > 0 {
			hasIndex = true
			break
		}
	}
	if !hasIndex {
		return nil, false, nil
	}

	// 每源已按 score 降序返回,交给 K 路归并合并取前 limit 条。
	streams := make([][]string, len(rangeCommands))
	for i, cmd := range rangeCommands {
		members, err := cmd.Result()
		if err != nil && err != redis.Nil {
			return nil, false, err
		}
		streams[i] = members
	}
	items := mergeFollowingIndexes(streams, authorIDs, limit)
	return items, true, nil
}

// 同一分钟内的刷新复用窗口聚合结果。增量与分钟桶一起更新，避免首次聚合时漏算或重复计分。
var addHotScoreScript = redis.NewScript(`
redis.call('ZINCRBY', KEYS[1], ARGV[1], ARGV[2])
redis.call('EXPIRE', KEYS[1], ARGV[3])
if KEYS[2] and redis.call('EXISTS', KEYS[2]) == 1 then
	redis.call('ZINCRBY', KEYS[2], ARGV[1], ARGV[2])
end
return 1
`)

// AddHotScore 把一次互动热度写入 1 分钟粒度的热榜桶。
func (c *FeedCache) AddHotScore(ctx context.Context, videoID int64, scoreDelta int, at time.Time) error {
	if videoID <= 0 || scoreDelta == 0 {
		return nil
	}

	keys := []string{hotMinuteKey(at)}
	// 跨分钟到达的互动仍可能属于当前窗口。
	now := time.Now().UTC().Truncate(time.Minute)
	age := now.Sub(at.Truncate(time.Minute))
	if age >= 0 && age < hotWindowMinutes*time.Minute {
		keys = append(keys, hotWindowKey(now))
	}
	return addHotScoreScript.Run(ctx, c.client, keys, scoreDelta, hotRankMember(videoID), int(hotMinuteBucketTTL/time.Second)).Err()
}

// 首屏原子替换列表和版本。窗口保留负分，避免后续加分时丢掉之前的抵扣。
var createHotSnapshotScript = redis.NewScript(`
local list, version, window = KEYS[1], KEYS[2], KEYS[3]
if redis.call('EXISTS', window) == 0 then
	redis.call('ZUNIONSTORE', window, #KEYS - 3, unpack(KEYS, 4))
	redis.call('EXPIRE', window, ARGV[5])
end
local ids = redis.call('ZREVRANGEBYSCORE', window, '+inf', '(0', 'LIMIT', 0, ARGV[4])
redis.call('DEL', list, version)
if #ids == 0 then return {} end
-- 排名时补零保证同分按 ID 倒序。列表只保留原始 ID，避免转成 Lua 浮点数丢失精度。
for i = 1, #ids do ids[i] = string.gsub(ids[i], '^0+', '') end
redis.call('RPUSH', list, unpack(ids))
redis.call('EXPIRE', list, ARGV[3])
redis.call('SET', version, ARGV[1], 'EX', ARGV[3])
return redis.call('LRANGE', list, 0, ARGV[2])
`)

// 校验和读取必须原子执行，否则并发刷新时可能将旧游标应用到新列表。
var readHotSnapshotScript = redis.NewScript(`
if redis.call('GET', KEYS[2]) ~= ARGV[1] then return {} end
local ids = redis.call('LRANGE', KEYS[1], ARGV[2], ARGV[3])
if #ids > 0 then
	redis.call('EXPIRE', KEYS[1], ARGV[4])
	redis.call('EXPIRE', KEYS[2], ARGV[4])
end
return ids
`)

// ListHotSnapshotPage 只在首屏取一次 Top 100，后续分页不再依赖分钟桶或窗口缓存。
func (c *FeedCache) ListHotSnapshotPage(ctx context.Context, owner string, cursor domainfeed.HotCursor, limit int) ([]*domainfeed.FeedPageItem, error) {
	if owner == "" || cursor.SnapshotID == "" || cursor.Offset < 0 || cursor.Offset >= domainfeed.HotSnapshotSize || limit <= 0 {
		return nil, domainfeed.ErrInvalidCursor
	}

	key := "feed:hot:snapshot:v1:" + owner
	keys := []string{key, key + ":version"}
	ttl := int(hotSnapshotTTL / time.Second)
	var cmd *redis.Cmd
	if cursor.Offset == 0 {
		now := time.Now().UTC().Truncate(time.Minute)
		keys = append(keys, hotWindowKey(now))
		keys = append(keys, hotWindowMinuteKeys(now)...)
		cmd = createHotSnapshotScript.Run(ctx, c.client, keys, cursor.SnapshotID, limit-1, ttl,
			domainfeed.HotSnapshotSize, int(hotWindowCacheTTL/time.Second))
	} else {
		cmd = readHotSnapshotScript.Run(ctx, c.client, keys, cursor.SnapshotID, cursor.Offset, cursor.Offset+limit-1, ttl)
	}
	ids, err := cmd.StringSlice()
	if err != nil {
		return nil, err
	}

	items := make([]*domainfeed.FeedPageItem, 0, len(ids))
	for _, member := range ids {
		videoID, ok := hotRankVideoID(member)
		if !ok {
			return nil, fmt.Errorf("invalid video ID in hot snapshot")
		}
		items = append(items, &domainfeed.FeedPageItem{VideoID: videoID})
	}
	return items, nil
}

// 单个视频一个 Hash。除三个总数外，每个在途用户行为暂存一条 [版本, 状态, 幂等键, 已投递]。
// 版本是微秒量级的整数，JSON 中用十进制字符串，避免 cjson 的有效数字截断。
var actionStateScript = redis.NewScript(`
local key, actor, counter = KEYS[1], ARGV[1], ARGV[2]
local target, idem = tonumber(ARGV[3]), ARGV[4]
local committed, status, lastKey = tonumber(ARGV[5]), tonumber(ARGV[6]), ARGV[7]
local nextVersion = tonumber(ARGV[8])
local values = redis.call('HMGET', key, actor, 'like_count', 'favorite_count')
local likes = tonumber(values[2]) or tonumber(ARGV[9])
local favorites = tonumber(values[3]) or tonumber(ARGV[10])
local pending = values[1] and cjson.decode(values[1])
if pending and tonumber(pending[1]) > committed then
    status, lastKey = pending[2], pending[3]
    nextVersion = math.max(nextVersion, tonumber(pending[1]) + 1)
    if status == target or (idem ~= '' and idem == lastKey) then
        -- 上一次未确认投递时，重试沿用原版本和目标状态，不重复计分。
        local retry = pending[4] and 0 or tonumber(pending[1])
        return {status, 0, likes, favorites, retry, lastKey}
    end
elseif idem ~= '' and idem == lastKey then
    return {status, 0, likes, favorites, 0, lastKey}
end

local delta = (target == 1 and 1 or 0) - (status == 1 and 1 or 0)
if counter == 'like_count' then
    likes = math.max(0, likes + delta)
else
    favorites = math.max(0, favorites + delta)
end
-- 冷缓存下即使增量为零也需要投递目标状态，防止更早的在途消息随后生效。
local state = cjson.encode({string.format('%.0f', nextVersion), target, idem, false})
redis.call('HSET', key, actor, state, 'like_count', likes, 'favorite_count', favorites)
redis.call('HSETNX', key, 'comment_count', ARGV[11])
if redis.call('PTTL', key) == -1 then redis.call('EXPIRE', key, ARGV[12]) end
return {target, delta, likes, favorites, nextVersion, idem}
`)

func actionField(userID int64, actionType string) string {
	return strings.ToLower(actionType) + ":" + strconv.FormatInt(userID, 10)
}

func (c *FeedCache) SetActionState(ctx context.Context, userID, videoID int64, actionType string, active bool, idempotencyKey string, snapshot *domaininteraction.ActionSnapshot) (*applicationinteraction.ActionStateResult, error) {
	target := domaininteraction.ActionStatusCanceled
	if active {
		target = domaininteraction.ActionStatusActive
	}
	field := actionField(userID, actionType)
	values, err := actionStateScript.Run(ctx, c.client, []string{feedStatKey(videoID)},
		field, strings.ToLower(actionType)+"_count", target, idempotencyKey,
		snapshot.Version, snapshot.Status, snapshot.IdempotencyKey, snapshot.NextVersion,
		snapshot.LikeCount, snapshot.FavoriteCount, snapshot.CommentCount, int(actionStatTTL/time.Second)).Slice()
	if err != nil {
		return nil, err
	}
	if len(values) != 6 {
		return nil, fmt.Errorf("unexpected action response length: %d", len(values))
	}
	var nums [5]int64
	for i := range nums {
		v, ok := values[i].(int64)
		if !ok {
			return nil, fmt.Errorf("invalid action state value at %d", i)
		}
		nums[i] = v
	}
	key, ok := values[5].(string)
	if !ok {
		return nil, fmt.Errorf("invalid action idempotency key")
	}
	return &applicationinteraction.ActionStateResult{
		VideoID: videoID, ActionType: actionType, Active: nums[0] == domaininteraction.ActionStatusActive, Delta: int(nums[1]),
		LikeCount: int(nums[2]), FavoriteCount: int(nums[3]), Version: nums[4], IdempotencyKey: key,
	}, nil
}

// 消息确认和落库回调都可能晚于下一次操作。只允许同一版确认，旧回调不能清除新状态。
var finishActionScript = redis.NewScript(`
local state = redis.call('HGET',KEYS[1],ARGV[1])
if state then
    local previous = cjson.decode(state)
    if ARGV[3] == 'published' then
        if previous[1] == ARGV[2] then
            previous[4] = true
            redis.call('HSET',KEYS[1],ARGV[1],cjson.encode(previous))
        end
        return 1
    end
    if tonumber(previous[1]) > tonumber(ARGV[2]) then return 0 end
    redis.call('HDEL',KEYS[1],ARGV[1])
end
-- 没有其他在途操作时让下一次读取从 MySQL 取最新累计值。
if ARGV[3] == 'clear' and redis.call('HLEN',KEYS[1]) == 3 then
    redis.call('DEL',KEYS[1])
end
return 1
`)

func (c *FeedCache) MarkActionPublished(ctx context.Context, event *applicationinteraction.ActionChangedEvent) error {
	return finishActionScript.Run(ctx, c.client, []string{feedStatKey(event.VideoID)}, actionField(event.UserID, event.ActionType), event.Version, "published").Err()
}

func (c *FeedCache) ClearAction(ctx context.Context, event *applicationinteraction.ActionChangedEvent) error {
	return finishActionScript.Run(ctx, c.client, []string{feedStatKey(event.VideoID)}, actionField(event.UserID, event.ActionType), event.Version, "clear").Err()
}

func cacheKeys(videoIDs []int64, build func(int64) string) []string {
	keys := make([]string, 0, len(videoIDs))
	for _, videoID := range videoIDs {
		keys = append(keys, build(videoID))
	}
	return keys
}

func feedCardKey(videoID int64) string {
	return fmt.Sprintf("video:card:v1:%d", videoID)
}

func feedStatKey(videoID int64) string {
	return fmt.Sprintf("video:stat:v2:%d", videoID)
}

func followingInboxKey(userID int64) string {
	return fmt.Sprintf("feed:following:inbox:v1:%d", userID)
}

func followingAuthorOutboxKey(authorID int64) string {
	return fmt.Sprintf("feed:following:author:v1:%d", authorID)
}

func followingIndexScore(publishedAt time.Time, videoID int64) float64 {
	return float64(publishedAt.UTC().Unix()*1000000 + videoID%1000000)
}

func followingIndexMember(videoID int64, authorID int64, publishedAt time.Time) string {
	return fmt.Sprintf("%d:%d:%s", videoID, authorID, publishedAt.UTC().Format(time.RFC3339Nano))
}

func feedPageItemFromFollowingMember(member string) (*domainfeed.FeedPageItem, bool) {
	parts := strings.SplitN(member, ":", 3)
	if len(parts) != 2 && len(parts) != 3 {
		return nil, false
	}
	videoID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || videoID <= 0 {
		return nil, false
	}
	authorID := int64(0)
	publishedAtIndex := 1
	if len(parts) == 3 {
		authorID, _ = strconv.ParseInt(parts[1], 10, 64)
		publishedAtIndex = 2
	}
	publishedAt, err := time.Parse(time.RFC3339Nano, parts[publishedAtIndex])
	if err != nil || publishedAt.IsZero() {
		return nil, false
	}
	return &domainfeed.FeedPageItem{
		VideoID:     videoID,
		AuthorID:    authorID,
		PublishedAt: publishedAt,
	}, true
}

func int64Set(values []int64) map[int64]struct{} {
	set := map[int64]struct{}{}
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

// followingMergeEntry 是 K 路归并的堆元素:一个数据源当前暴露的头部条目。
type followingMergeEntry struct {
	score  float64
	srcIdx int
	item   *domainfeed.FeedPageItem
}

// followingMergeHeap 是最大堆:score 大的优先弹出;同 score 时 inbox(下标 0)优先。
type followingMergeHeap []*followingMergeEntry

func (h followingMergeHeap) Len() int { return len(h) }
func (h followingMergeHeap) Less(i, j int) bool {
	if h[i].score != h[j].score {
		return h[i].score > h[j].score
	}
	return h[i].srcIdx < h[j].srcIdx
}
func (h followingMergeHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *followingMergeHeap) Push(x any)   { *h = append(*h, x.(*followingMergeEntry)) }
func (h *followingMergeHeap) Pop() any {
	old := *h
	n := len(old)
	entry := old[n-1]
	*h = old[:n-1]
	return entry
}

// mergeFollowingIndexes 对多个已按 score 降序排列的成员流做 K 路归并,
// 返回按 score 降序的前 limit 条:同一视频(VideoID)只保留第一条(源下标小的优先),
// outbox(下标 > 0)条目校验作者仍在关注列表,取满 limit 即提前终止。
func mergeFollowingIndexes(streams [][]string, authorIDs []int64, limit int) []*domainfeed.FeedPageItem {
	if limit <= 0 {
		return nil
	}
	allowed := int64Set(authorIDs)
	pos := make([]int, len(streams))
	h := &followingMergeHeap{}
	heap.Init(h)

	// next 从 srcIdx 源取下一条有效条目入堆:跳过解析失败、作者不在关注列表(outbox)的。
	next := func(srcIdx int) {
		members := streams[srcIdx]
		for pos[srcIdx] < len(members) {
			member := members[pos[srcIdx]]
			pos[srcIdx]++
			item, ok := feedPageItemFromFollowingMember(member)
			if !ok {
				continue
			}
			if srcIdx > 0 && item.AuthorID > 0 {
				if _, followed := allowed[item.AuthorID]; !followed {
					continue
				}
			}
			heap.Push(h, &followingMergeEntry{
				score:  followingIndexScore(item.PublishedAt, item.VideoID),
				srcIdx: srcIdx,
				item:   item,
			})
			return
		}
	}

	for i := range streams {
		next(i)
	}

	seen := map[int64]struct{}{}
	items := make([]*domainfeed.FeedPageItem, 0, limit)
	for len(items) < limit && h.Len() > 0 {
		entry := heap.Pop(h).(*followingMergeEntry)
		next(entry.srcIdx)
		if _, exists := seen[entry.item.VideoID]; exists {
			continue
		}
		seen[entry.item.VideoID] = struct{}{}
		items = append(items, entry.item)
	}
	return items
}

func hotMinuteKey(at time.Time) string {
	return fmt.Sprintf("feed:hot:minute:v1:%s", at.UTC().Truncate(time.Minute).Format("200601021504"))
}

func hotWindowKey(windowEnd time.Time) string {
	return fmt.Sprintf("feed:hot:window:v2:%d", windowEnd.UTC().Truncate(time.Minute).Unix())
}

func hotWindowMinuteKeys(windowEnd time.Time) []string {
	keys := make([]string, 0, hotWindowMinutes)
	for index := hotWindowMinutes - 1; index >= 0; index-- {
		keys = append(keys, hotMinuteKey(windowEnd.Add(-time.Duration(index)*time.Minute)))
	}
	return keys
}

func hotRankMember(videoID int64) string {
	return fmt.Sprintf("%020d", videoID)
}

func hotRankVideoID(member string) (int64, bool) {
	value := strings.TrimLeft(member, "0")
	if value == "" {
		return 0, false
	}
	videoID, err := strconv.ParseInt(value, 10, 64)
	return videoID, err == nil && videoID > 0
}

func cacheValueBytes(value any) ([]byte, bool) {
	switch typed := value.(type) {
	case nil:
		return nil, false
	case string:
		return []byte(typed), true
	case []byte:
		return typed, true
	default:
		return nil, false
	}
}
