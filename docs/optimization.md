# GCFeed 性能与稳定性优化

本文沉淀 Feed 核心链路的性能问题、优化策略和验收指标。架构总览见 [architecture.md](architecture.md)，代码规范见 [engineering.md](engineering.md)。

## 1. 优先级边界

| 优先级 | 目标 | 典型问题 |
| --- | --- | --- |
| P0 | 保证首发可用 | Timeline 高访问、Feed 组装慢、游标重复、互动并发、缓存一致性 |
| P1 | 提升体验 | Hot 热 key、发布放大、预加载、播放 QoS |
| P2 | 支持扩展 | 多机部署、服务拆分、推荐特征、监控告警闭环 |

## 2. 核心架构

```mermaid
flowchart LR
    Client["Web Client"] --> API["Gin API"]
    API --> MySQL["MySQL"]
    API --> Redis["Redis"]
    API --> RabbitMQ["RabbitMQ"]
    RabbitMQ --> Worker["Worker"]
    Worker --> MySQL
    Worker --> Redis

    API --> FeedService["Feed Service"]
    FeedService --> PageCache["Feed Page Cache"]
    FeedService --> CardCache["Video Card Cache"]
    FeedService --> StatCache["Video Stat Cache"]
```

Redis 用于读性能和短期状态，RabbitMQ 用于削峰和异步落库，MySQL 保存最终事实。

推荐当前使用独立的 CPU 离线双塔训练与快照检索链路，见[推荐模块](modules/recommendation.md)。本文的优化清单和验收指标包含后续工作，不代表已经测得吞吐或延迟收益。

## 3. P0 优化清单

| 编号 | 问题 | 策略 | 验收指标 |
| --- | --- | --- | --- |
| P0-01 | Timeline 首页大量访问 | 页缓存、短 TTL、singleflight 回源 | 首页 P95 响应稳定在可接受范围 |
| P0-02 | Feed 卡片组装慢 | 页缓存只存 ID，批量读取卡片和计数 | 单页查询减少 N+1 回源 |
| P0-03 | 分页重复和漏数 | 游标携带排序字段，稳定排序 | 翻页结果无重复且顺序稳定 |
| P0-04 | 数据库缓存一致性偏差 | 事务写行为和计数，缓存缺失时回源 | 分开排查消费延迟和事件丢失 |
| P0-05 | 并发点赞收藏评论 | Redis 快速状态、RabbitMQ 异步落库、幂等键 | 重复请求计数稳定 |
| P0-06 | 大 V 发布放大 | 粉丝数阈值、异步 fanout、懒加载补偿 | 发布接口不被粉丝量线性拖慢 |
| P0-07 | 热门视频热 key | 分钟桶 ZSET、窗口合并、短期窗口缓存 | Hot 查询避免集中打 MySQL |

## 4. Timeline 访问

问题：Timeline 首页访问频率高，直接查询 MySQL 会把压力集中到 `video` 和 `video_stat`。

优化：

- `feed:page:v1:timeline:limit:{limit}:first` 保存首页排序结果。
- `feed:page:v1:timeline:limit:{limit}:cursor:{cursorHash}` 保存后续页。
- 页缓存只保存 `video_id` 和排序字段。
- Feed Service 通过 MGET 读取卡片，按视频用 HMGET 批量读取计数。
- 回源时使用 singleflight 合并同 key 请求。

推荐 TTL：

| 缓存 | TTL |
| --- | --- |
| 首页页缓存 | 5 秒 + 抖动 |
| 后续页缓存 | 45 秒 + 抖动 |
| 视频卡片 | 15 分钟 |
| 视频计数 | Feed 回填新键时为 15 秒，互动脚本执行后重设为 24 小时 |

## 5. Feed 卡片组装

问题：Feed 返回项需要视频主体、作者信息和计数，逐条查询会形成 N+1。

优化：

1. 页查询得到视频 ID 列表。
2. Redis 批量读取视频卡片和计数。
3. 缺失项批量回源 MySQL。
4. 回源结果写回 Redis。
5. 按原始排序组装响应。

验收：

- 单页 Feed 查询使用批量读取。
- Redis 缺失时最多一次批量视频查询和一次批量计数查询。
- 返回顺序与页缓存或数据库排序一致。

## 6. 游标分页

问题：只用 offset 翻页时，新视频插入会导致重复或漏数。

优化：

| 场景 | 排序 | 游标字段 |
| --- | --- | --- |
| Timeline | `published_at DESC, id DESC` | `published_at`、`video_id` |
| Hot | `hot_score DESC, video_id DESC` | `snapshot_id`、`offset` |
| Recommend | 双塔相似度、发布时间、视频 ID；分页后同作者打散 | 模型版本、`rank_score`、`published_at`、`video_id` |
| 评论 | `created_at DESC, id DESC` | `created_at`、`comment_id` |

验收：

- 同一排序字段下使用 ID 作为稳定次级排序。
- 游标解析失败返回 400。
- 多页查询结果无重复。

## 7. 缓存一致性

原则：

MySQL 保存已提交的行为与总数。Feed 按钮读取个人行为，视频总数优先从 Redis 获取。评论同步提交，点赞与收藏的异步路径如下。

```text
API → Redis Lua 检查，缺失或校验过期时回源 MySQL → Lua 更新个人状态与计数
    → 有变化时发布一条互动事件 → 等待 RabbitMQ 发布确认后返回
Worker 分三个队列独立处理，各自确认和重试
    ├─ 落库 → 检查事件时间 → 同一事务更新 interaction_action 和 video_stat
    ├─ 热榜 → 按事件 ID 去重，将增量写入事件发生的分钟桶
    └─ 通知 → 只对非本人的新增点赞写入站内消息
```

| 情况 | 处理及限制 |
| --- | --- |
| Redis 操作失败或消息未获确认 | 用相同幂等键同步写 MySQL，已执行的 Lua 不会回滚 |
| 重复点赞 | 以原状态和目标状态的差值更新总数 |
| 队列积压 | 取消事件可能早于前一次点赞的落库时间而被跳过 |
| 个人状态键丢失 | 从 MySQL 恢复该用户已提交的状态和最近一次幂等键，再判断是否增减 |
| 总数缓存缺失 | 缺失字段回源，保留其他用户刚写入的计数 |
| 计数偏差 | 每 5 分钟按有效行为核对一批 MySQL 汇总。队列有待投递消息或缓存刚更新时暂缓校正缓存 |

## 8. 发布放大

问题：作者发布视频后，如果同步写入所有粉丝 inbox，发布耗时会随粉丝数线性增长。

优化：

- 小粉丝量作者可同步写入关注流 inbox。
- 大粉丝量作者走 RabbitMQ fanout worker。
- 粉丝数超过阈值时按批次写 Redis inbox。
- 关注新作者时可回填作者近期视频。
- Redis inbox 保留固定长度，避免无限增长。

验收：

- 发布接口响应时间与粉丝数解耦。
- Worker 可重复消费同一发布事件。
- inbox 长度受控。

## 9. Hot Feed

Hot Feed 使用 Redis ZSET 维护一小时滑动窗口。

| 行为 | 分数 |
| --- | --- |
| 点赞 | +3 |
| 收藏 | +4 |
| 评论 | +5 |
| 取消点赞 | -3 |
| 取消收藏 | -4 |
| 删除评论 | -5 |

Key：

```text
feed:hot:minute:v1:{yyyyMMddHHmm}
feed:hot:window:v2:{windowEndUnix}
feed:hot:snapshot:v1:{owner}
feed:hot:snapshot:v1:{owner}:version
```

首屏从最近 60 个分钟桶的聚合榜中取正分 Top 100，按账号或游客设备写入 Redis List。后续按版本和偏移量分页，窗口重建不会改变当前顺序。手动刷新或读完后继续浏览会开启新一轮。详见 [Feed 模块的热榜快照](modules/feed.md#5-hot-访问优化)。

## 10. 监控指标

建议指标：

| 指标 | 说明 |
| --- | --- |
| `feed_request_p95_ms` | Feed 请求 P95 |
| `feed_cache_hit_ratio` | Feed 页缓存命中率 |
| `video_card_cache_hit_ratio` | 视频卡片缓存命中率 |
| `interaction_queue_lag` | 互动队列积压 |
| `interaction_worker_error_count` | Worker 错误数 |
| `mysql_query_p95_ms` | MySQL 查询 P95 |
| `redis_error_count` | Redis 错误数 |
| `rabbitmq_publish_error_count` | MQ 投递错误数 |

## 11. 落地顺序

1. 先确保游标分页和批量组装稳定。
2. 再接入 Feed 页缓存、卡片缓存和计数缓存。
3. 再完成互动异步落库与 Worker 幂等。
4. 再补发布 fanout 和 Hot 窗口缓存。
5. 最后补监控指标和降级开关。

## 12. 双塔推荐的当前边界与验收

离线训练使用视频元数据和有效观看历史，导出同一批用户、默认用户、视频向量；API 请求不扫描近期行为来现场构造兴趣向量。模型检索候选经 MySQL 状态校验和近期曝光过滤后分页打散，卡片组装复用现有批量读取。具体训练和部署步骤见[训练说明](../tools/twotower/README.md)。

测量应分开覆盖：

| 范围 | 需要记录和核对 |
| --- | --- |
| CPU 训练 | 数据规模、每条特征数、epoch、耗时、内存和跳过负采样次数 |
| 离线质量 | 时间分界、整体/暖用户/冷用户的 Recall@K、MRR@K、NDCG@K、候选规模与热门基线 |
| 在线检索 | 模型版本、目录规模、本机精确检索或 Milvus、Feed 延迟、错误率、CPU 与数据库压力 |
| 数据闭环 | 有效观看与完播入库、请求去重、新训练批次加载后历史生效 |

缺失快照时推荐会复用最新流，此时的 200 响应和缓存命中不能证明双塔性能。模型损坏或索引未就绪应返回 503；有效模型候选不足应保留空结果。新视频、新观看在下次训练发布后更新；在线增量编码与训练属于未来能力，当前没有实测收益可以支撑追加复杂度。
