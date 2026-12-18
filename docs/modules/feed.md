# Feed 模块设计

## 1. 模块职责
负责刷视频主链路，输出游标分页结果并记录观看行为。

## 2. 接口设计

| 方法 | 接口路径 | 作用 | 鉴权 | 幂等键 |
| --- | --- | --- | --- | --- |
| GET | `/api/feed-items` | 获取按 scene 排序的视频流 | 最新/热门可匿名；推荐/关注需登录 | - |
| POST | `/api/feed-queries` | 使用请求体传入 scene、cursor、limit、context | 同上 | - |
| POST | `/api/video-view-events` | 上报曝光和观看事件 | 登录 | 请求标识参与事件去重 |

### 2.1 Feed Items API

用于返回已上线视频，支持最新、热门、关注和推荐四个 Feed 场景。推荐的训练与服务契约见[推荐模块](recommendation.md)。

#### GET `/api/feed-items`

请求参数：

| 参数 | 位置 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- | --- |
| `cursor` | query | string | 否 | - | 上一页返回的游标 |
| `limit` | query | int | 否 | 10 | 返回数量，最大 100 |
| `scene` | query | string | 否 | `timeline` | Feed 场景：`timeline`、`hot`、`following`、`recommend` |

响应：

```json
{
  "scene": "timeline",
  "items": [
    {
      "video_id": 1001,
      "author_id": 12,
      "author_nickname": "tester",
      "author_avatar_url": "https://example.com/avatar.png",
      "title": "first video",
      "description": "hello timeline",
      "media_url": "https://example.com/video.mp4",
      "cover_url": "https://example.com/cover.jpg",
      "like_count": 0,
      "comment_count": 0,
      "favorite_count": 0,
      "published_at": "2026-05-03T12:00:00Z"
    }
  ],
  "next_cursor": "eyJwdWJsaXNoZWRfYXQiOiIyMDI2LTA1LTAzVDEyOjAwOjAwWiIsInZpZGVvX2lkIjoxMDAxfQ",
  "has_more": true
}
```

排序规则：

`scene=timeline`：

| 排序字段 | 方向 | 说明 |
| --- | --- | --- |
| `published_at` | DESC | 发布时间越新越靠前 |
| `id` | DESC | 同一发布时间下按视频ID倒序 |

`scene=hot`：

| 排序字段 | 方向 | 说明 |
| --- | --- | --- |
| `hot_score` | DESC | 最近 60 个分钟桶内的互动热度分 |
| `video_id` | DESC | 同分时按视频 ID 倒序 |

游标内容：

`scene=timeline`：

| 字段 | 说明 |
| --- | --- |
| `published_at` | 当前页最后一条视频的发布时间 |
| `video_id` | 当前页最后一条视频ID |

`scene=hot`：

| 字段 | 说明 |
| --- | --- |
| `snapshot_id` | 本轮榜单的随机版本号 |
| `offset` | 下一页在该版本 List 中的起始下标，从 0 开始计数 |

两个 Feed 查询入口共用此协议。首屏和主动刷新不带 `cursor`。续页原样传回 `next_cursor`。末页返回 `has_more=false`、`next_cursor=""`。格式非法的游标返回 400，快照过期、已替换或与当前身份不匹配时返回 410。带无效登录令牌的热榜请求返回 401，Web 端会尝试为原账号续签后重试。

登录用户按账号 ID 隔离。Web 游客通过 `X-Device-ID` 传递本地随机标识，清除站点数据或换浏览器会获得新标识。服务端用其 SHA-256 摘要构造键。旧客户端没有设备标识时，按本轮随机版本隔离。

## 3. 数据表设计

Feed 依赖已有 `video` 和 `video_stat` 表读取已上线视频与互动计数。曝光上报写入 `video_view_events` 行为流水，并在 `event_type=exposed` 时维护 `exposures` 聚合索引。

Web 端累计可见且实际前进的播放达到 3 秒时上报 `play`，实际播放覆盖视频时长的 95% 时上报 `complete`。短视频先达到完播条件时也会上报 `play`。暂停、卡顿、后台播放和 seek 跳过的区间不计作有效观看；loop 不依赖 `ended` 回调。`watch_ms` 是该事件触发时的累计有效时长，`play` 不是离开视频时的最终观看时长。

带 `request_id` 的新事件按用户、视频、场景、请求和事件类型去重，重试返回原记录，重复曝光不额外增加计数。历史记录不回填去重键；没有请求标识的事件保持独立流水。反馈失败不修改页面登录态，切视频及切账号不会把旧观看时长转给新对象。这些行为用于后续离线训练，不会实时改变已加载的推荐快照。

`video_view_events`：

| 字段 | 说明 |
| --- | --- |
| `id` | 主键 |
| `user_id` | 上报用户 |
| `video_id` | 视频 ID |
| `scene` | Feed 场景 |
| `request_id` | 一次 Feed 请求标识 |
| `dedup_key` | 带请求标识的新事件使用唯一键去重。历史记录和没有请求标识的事件允许为空 |
| `event_type` | `exposed`、`play`、`complete`、`skip` |
| `watch_ms` | 观看时长 |
| `completed` | 是否完播 |
| `created_at` | 事件时间 |

`exposures`：

| 字段 | 说明 |
| --- | --- |
| `user_id` + `video_id` | 唯一曝光事实 |
| `first_exposed_at` | 首次曝光时间 |
| `last_exposed_at` | 最近曝光时间 |
| `exposure_count` | 重复曝光次数 |
| `last_scene` | 最近曝光场景 |

推荐索引：

```sql
CREATE INDEX idx_video_timeline ON video (status, published_at DESC, id DESC);
```

## 4. Timeline 访问优化

`scene=timeline` 启用 Redis 读缓存：

| 缓存项 | TTL |
| --- | --- |
| 首页 | 5 秒 + 抖动 |
| 后续页 | 45 秒 + 抖动 |
| 视频卡片 | 15 分钟 |
| 视频计数 | Feed 回填新键时为 15 秒，点赞或收藏脚本执行后重设为 24 小时 |

缓存 key：

```text
feed:page:v1:{scene}:limit:{limit}:first
feed:page:v1:{scene}:limit:{limit}:cursor:{cursorHash}
video:card:v1:{video_id}
video:stat:v2:{video_id}
```

页缓存只保存 `video_id` 和排序字段。Feed Service 读取页后用 MGET 批量读取卡片，用管道批量执行 HMGET 读取各视频的赞、收藏、评论数，缓存缺失时批量回源 MySQL。页缓存未命中时使用 singleflight 合并同 key 回源请求。

## 5. Hot 访问优化

`scene=hot` 使用 Redis ZSET 维护一小时滑动热榜，粒度为 1 分钟。热榜消费者按点赞、收藏的事件发生时间写入 UTC 分钟桶，分别计 3 分和 4 分。评论同步计 5 分。取消点赞、取消收藏、删除评论写入对应负分。

缓存 key：

```text
feed:hot:minute:v1:{yyyyMMddHHmm}
feed:hot:minute:v1:{yyyyMMddHHmm}:events
feed:hot:window:v2:{windowEndUnix}
feed:hot:snapshot:v1:{owner}
feed:hot:snapshot:v1:{owner}:version
```

1. **统计热度**　分钟桶与同分钟的事件去重 Set 均保留 2 小时。Lua 先查事件 ID，再更新分数并记录 ID。迟到的消息只计入原分钟，超出最近 60 个分钟桶的事件直接跳过。每分钟首次需要榜单时，`ZUNIONSTORE` 合并当前分钟和此前 59 个桶，聚合结果缓存 2 分钟。窗口已存在时，Lua 将窗口内的互动增量同时计入分钟桶和当前窗口。保留零分及负分以便后续正确抵扣。
2. **生成快照**　空游标请求按分数和视频 ID 倒序取最多 100 条正分视频。Lua 原子替换该身份的 List 和版本号。List 只存视频 ID，空榜清掉旧快照。
3. **连续翻页**　Lua 先核对版本，再用 `LRANGE` 取一页并多读一条判断是否还有下一页。列表和版本保留 30 分钟，每次成功翻页一起续期。组装时再读卡片、互动计数和用户状态，过滤已删除的视频。游标按实际扫描的列表位置前进，过滤不会让下一页退回已读位置。
4. **开始下一轮**　Web 预取只追当前游标。手动刷新，或到达最后一条后继续向下浏览，会从新榜首位开始。若另一端已刷新同一账号或快照已过期，先看完本地已加载的内容。跨轮可以再次看到相同视频。

以上是启用 Redis 时的行为。未配置 Redis 时沿用数据库累计热度排序和原有排序字段游标。

> 拓展规划：时间衰减、观看权重、冷启动探索尚未实施，需另建 OpenSpec change。热门榜单与当前双塔推荐是独立频道。

## 6. Recommend 读取与分页

`scene=recommend` 在登录后调用双塔推荐服务，保留相似度排序、同作者打散和近期曝光过滤，再批量组装视频卡片。`POST /api/feed-queries` 可在 `context.request_id` 传入本次浏览请求标识；Web 观看事件复用该标识。

推荐游标绑定快照内容版本；模型升级后旧模型游标返回 400，客户端应刷新首屏。模型文件不存在时仅推荐首屏回退到最新流，续页使用 `latest.` 前缀绑定最新流顺序，期间加载模型也不会改换排序。模型损坏或 Milvus 不可用返回 503；有效模型没有可用候选时返回空列表。响应场景始终为 `recommend`，因此仅看到 200 和该场景名称不能证明模型已经加载。
