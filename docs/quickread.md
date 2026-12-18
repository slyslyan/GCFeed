# 如何快速读懂 GCFeed

这份文档给第一次接触 GCFeed 的读者使用。目标是帮助你建立项目理解框架，并知道代码应该按什么顺序读。

## 1. 先建立项目模型

GCFeed 是一个短视频 Feed 系统。你可以把它理解成五条主线：

| 主线 | 负责什么 | 当前代码里的模块 |
| --- | --- | --- |
| 用户 | 注册、登录、资料、关注关系 | `account`、`relation` |
| 内容 | 发布视频、上传文件、视频详情 | `video`、`upload` |
| 分发 | Timeline Feed、Hot Feed、分页、缓存 | `feed`、Redis |
| 互动 | 点赞、收藏、评论、热度、异步落库 | `interaction`、Redis、RabbitMQ |
| 推荐 | 观看反馈、CPU 训练、快照、单路向量召回 | `exposure`、`recommendation`、`infra/twotower`、Milvus |

读代码时优先围绕这五条主线理解项目。每条主线都有独立的 domain、application、infra、http 代码，模块边界比较清晰。

## 2. 先看目录分层

后端代码集中在 `apps/api`：

```text
apps/api/
  cmd/feed/main.go                 # 服务启动入口
  configs/                         # 配置文件
  internal/
    domain/                        # 领域层：实体、错误、仓储接口
    application/                   # 应用层：业务用例编排
    infra/                         # 基础设施：MySQL、Redis、RabbitMQ、JWT
    interfaces/http/               # HTTP 层：路由、Handler、中间件、DTO
  test/                            # API 流程测试
```

四层阅读方式：

| 层 | 先看什么 | 你会理解什么 |
| --- | --- | --- |
| `interfaces/http` | Handler 和 Router | 接口路径、请求参数、响应结构 |
| `application` | Service | 一个业务动作如何编排 |
| `domain` | Entity、Error、Repository | 业务规则和模块抽象 |
| `infra` | Persistence、Cache、MQ | MySQL、Redis、RabbitMQ 如何实现 |

推荐从 HTTP 层进入，再顺着 Service、Domain、Infra 往下追。

## 3. 第一条必读链路：服务怎么启动

先读启动链路，能快速知道依赖怎么装配。

阅读顺序：

1. `apps/api/cmd/feed/main.go`
2. `apps/api/internal/infra/config`
3. `apps/api/internal/infra/database`
4. `apps/api/internal/interfaces/http/router/router.go`

重点看 `router.Register`。它把 GORM 仓储、Redis 缓存、RabbitMQ、JWT、各模块 Service 和 Handler 组装到一起。

你需要记住这个装配顺序：

```text
Config -> DB/Redis/RabbitMQ/JWT -> Repository -> Service -> Handler -> Router
```

后续读任何接口，都可以回到 `router.Register` 找它的入口。

## 4. 按请求链路读代码

### 4.1 注册登录链路

先读账户模块，它最简单，适合熟悉分层方式。

入口：

```text
POST /api/users
POST /api/sessions
```

阅读顺序：

1. `interfaces/http/router/router.go` 找路由。
2. `interfaces/http/account/handler.go` 看参数解析和错误映射。
3. `application/account/service.go` 看注册、登录用例。
4. `domain/account/entity.go` 看用户规则。
5. `infra/persistence/account/gorm.go` 看 MySQL 写入和查询。

读完这条链路，你会理解项目的标准分层写法。

### 4.2 发布视频链路

发布视频能帮助你理解“主表 + 统计表”的设计。

入口：

```text
POST /api/videos
```

阅读顺序：

1. `interfaces/http/video/handler.go`
2. `application/video/service.go`
3. `domain/video/entity.go`
4. `infra/persistence/video/gorm.go`
5. `infra/persistence/video/model.go`

关键点：

- `video` 保存视频主体信息。
- `video_stat` 保存点赞数、收藏数、评论数。
- 发布视频时会同时创建 `video` 和 `video_stat`。
- 写接口通过 `Idempotency-Key` 支持客户端安全重试。

### 4.3 Timeline Feed 链路

Feed 是项目核心。读它时要关注分页、缓存和批量组装。

入口：

```text
GET /api/feed-items?scene=timeline
POST /api/feed-queries
```

阅读顺序：

1. `interfaces/http/feed/handler.go`
2. `application/feed/service.go`
3. `domain/feed/entity.go`
4. `domain/feed/repository.go`
5. `infra/persistence/feed/gorm.go`
6. `infra/cache/feed_cache.go`

关键点：

- Timeline 使用 `published_at DESC, id DESC` 排序。
- Cursor 保存最后一条的排序字段，翻页稳定。
- Redis 页缓存只保存轻量 Feed 页。
- 视频卡片通过 MGET 批量获取，计数通过管道批量执行 HMGET 获取。
- 缓存缺失时批量回源 MySQL。

读 Feed 代码时，重点看 `application/feed/service.go` 里的组装流程，它解释了从 `video_id` 到完整 Feed Item 的全过程。

### 4.4 Hot Feed 链路

Hot Feed 展示最近 1 小时热度排名。

入口：

```text
GET /api/feed-items?scene=hot
```

阅读顺序：

1. `application/feed/service.go`
2. `infra/cache/feed_cache.go`
3. `application/interaction/service.go`

关键点：

- Redis ZSET 作为热榜存储。
- 每分钟一个桶：`feed:hot:minute:v1:{yyyyMMddHHmm}`。
- 点赞、收藏、评论会写入当前分钟桶。
- 首屏从最近 60 个分钟桶的聚合榜取正分 Top 100，按账号或游客设备生成 Redis List 快照。
- 翻页按快照版本和偏移量读取。刷新或刷完后继续下滑才重新取榜。

### 4.5 点赞收藏异步落库链路

这条链路体现 Redis + RabbitMQ 的削峰设计。

入口：

```text
PUT /api/videos/{videoId}/like
DELETE /api/videos/{videoId}/like
PUT /api/videos/{videoId}/favorite
DELETE /api/videos/{videoId}/favorite
```

阅读顺序：

1. `interfaces/http/interaction/handler.go`
2. `application/interaction/service.go`
3. `infra/cache/feed_cache.go`
4. `infra/mq/rabbitmq.go`
5. `application/interaction/worker.go`
6. `infra/persistence/interaction/gorm.go`

完整流程：

```text
HTTP Handler
  -> Interaction Service
  -> Redis Lua 检查删除标记、个人状态与视频计数
  -> 缓存不全或校验过期时查询 MySQL，再执行 Lua
  -> Lua 在数据齐全时原子更新个人状态和总数
  -> 有变化时发布一条互动事件，收到 RabbitMQ 确认后返回
     ├─ 落库队列 → 按目标状态在同一事务中写 interaction_action 和 video_stat
     ├─ 热榜队列 → 按事件 ID 去重，给操作发生的分钟桶加减分
     └─ 通知队列 → 排除自赞，仅为新增点赞写作者通知
```

每个视频一份计数 Hash，个人状态另存。Redis 写入或投递失败时同步写库。默认交换机为 `gcfeed.interaction`，路由键为 `interaction.action_changed`，落库队列为 `gcfeed.interaction.action_changed`，热榜和通知队列分别追加 `.hot` 和 `.notify`。

Worker 每 5 分钟按 MySQL 有效明细核对一批点赞数和收藏数，跳过近期写入的缓存。对账无法补发因队列积压被跳过的取消操作。详见[互动模块](modules/interaction.md)。

### 4.6 CPU 双塔推荐链路

推荐频道要求登录，入口仍是 Feed 接口：

```text
GET /api/feed-items?scene=recommend
POST /api/video-view-events
```

先读离线训练，再读在线检索：

1. `apps/web/src/App.jsx` 的 `sampleVideoViewState`：有效播放、页面可见性、媒体进度和完播采样。
2. `interfaces/http/exposure/handler.go`、`application/exposure/service.go`：观看事件校验与持久化。
3. `tools/twotower/export_videos.sql`、`export_events.sql`：训练目录与行为数据格式。
4. `tools/twotower/train.py`：内容特征、过去历史池化、两个可训练投影、BPR、时间切分评估和全量导出。
5. `infra/twotower/model.go`：加载同批次用户/视频向量，使用个人向量或默认用户向量，准备 Milvus 集合或本地精确检索。
6. `application/recommendation/service.go`：相似度排序、去重、曝光过滤、版本游标与作者打散。
7. `application/feed/service.go` 的 `RecommendStrategy`：把召回 ID 组装成 Feed 卡片，处理缺少模型文件时的最新流回退。

完整链路：

```text
Web 有效观看 -> video_view_events
  -> 离线导出 -> CPU 双塔训练与评估 -> 完整 JSON 快照
  -> API 重启加载 -> 个人/默认用户向量 -> 单路向量召回
  -> 发布状态与曝光过滤 -> 作者打散 -> Feed 卡片组装
```

关键点：

- 训练样本的用户历史只包含目标之前的正反馈；留出集不参与参数训练或训练期用户画像生成。
- 在线推荐只按模型余弦相似度排序，热榜和关注流是独立频道。
- API 启动时固定一份快照，用户画像和新内容向量在下一次训练导出后更新。
- Milvus 集合按完整文件摘要隔离，推荐游标绑定模型版本，避免不同向量空间混用。
- 仅模型文件不存在时，推荐首屏回退最新流，后续分页通过 `latest.` 游标继续沿用该顺序；文件损坏或 Milvus 不可用时返回 503。
- `milvus.address` 为空时，小型目录使用内存精确余弦检索。训练、配置和上线步骤见 `tools/twotower/README.md`。

## 5. 用测试理解代码

`apps/api/test` 是很好的代码阅读入口。测试里用内存仓储搭出真实接口流程，可以快速理解每个模块的行为。

推荐阅读顺序：

| 测试文件 | 适合理解什么 |
| --- | --- |
| `account_api_test.go` | 注册、登录、JWT |
| `video_api_test.go` | 发布视频、幂等、软删除 |
| `feed_api_test.go` | Timeline、Hot Feed、缓存、分页 |
| `recommendation_api_test.go` | 推荐候选、曝光决策和曝光写入 |
| `recommend_fallback_test.go` | 缺快照首屏回退、模型切换、个人/默认向量及空候选 |
| `interaction_api_test.go` | 点赞、收藏、评论、异步落库 |
| `relation_api_test.go` | 关注关系 |

运行测试：

```bash
cd apps/api
go test ./...
```

想理解一个接口时，可以先看对应测试，再回到 Handler 和 Service。

## 6. 常见代码阅读入口

| 目标 | 入口文件 |
| --- | --- |
| 看服务启动 | `apps/api/cmd/feed/main.go` |
| 看所有路由 | `apps/api/internal/interfaces/http/router/router.go` |
| 看配置结构 | `apps/api/internal/infra/config/entity.go` |
| 看数据库连接 | `apps/api/internal/infra/database` |
| 看 JWT | `apps/api/internal/infra/jwt` |
| 看 Redis 缓存 | `apps/api/internal/infra/cache/feed_cache.go` |
| 看 RabbitMQ | `apps/api/internal/infra/mq/rabbitmq.go` |
| 看双塔训练 | `tools/twotower/train.py` |
| 看模型快照和召回 | `apps/api/internal/infra/twotower/model.go` |
| 看数据库模型 | `apps/api/internal/infra/persistence/*/model.go` |
| 看 API 测试 | `apps/api/test/*_api_test.go` |

## 7. 读模块时的固定方法

拿任意模块举例，比如 `interaction`：

1. 先看 `interfaces/http/interaction/handler.go`，确认接口形状。
2. 再看 `application/interaction/service.go`，确认业务流程。
3. 接着看 `domain/interaction/entity.go` 和 `errors.go`，确认领域规则。
4. 然后看 `domain/interaction/repository.go`，确认 Service 需要哪些能力。
5. 最后看 `infra/persistence/interaction/gorm.go`，确认数据库如何实现。
6. 配套看 `test/interaction_api_test.go`，确认预期行为。

每个模块都可以按这个路径读。

## 8. 读代码时重点关注这些设计

| 设计 | 代码位置 | 理解重点 |
| --- | --- | --- |
| 幂等 | Service + Repository | `Idempotency-Key` 如何保证重试稳定 |
| 游标分页 | Feed、Comment | cursor 如何保存排序字段 |
| 计数表 | `video_stat` | 高频计数如何集中更新 |
| Redis 缓存 | `infra/cache/feed_cache.go` | Feed 页、卡片、计数、热榜如何缓存 |
| RabbitMQ | `infra/mq/rabbitmq.go` | 事件如何发布、消费、确认 |
| Worker | `application/interaction/worker.go` | 异步事件如何落库 |
| 测试替身 | `apps/api/test` | 内存仓储如何模拟真实行为 |

## 9. 运行项目后怎么验证理解

启动：

```bash
cd apps
docker compose up -d --build
```

健康检查：

```bash
curl http://127.0.0.1:8080/health
```

推荐验证路径：

1. 注册用户。
2. 登录拿 token。
3. 发布视频。
4. 拉取 Timeline Feed。
5. 点赞视频。
6. 查看 Hot Feed。
7. 查看 RabbitMQ 队列是否消费完成。
8. 查 MySQL 的 `interaction_action` 和 `video_stat`。

这条路径能覆盖账号、视频、Feed、Redis、RabbitMQ、MySQL 的核心闭环。

## 10. 继续深入读哪些文档

| 文档 | 适合什么时候读 |
| --- | --- |
| `README.md` | 看启动方式和文档入口 |
| `docs/product.md` | 看产品范围、模块地图和功能状态 |
| `docs/architecture.md` | 看系统图、分层图、核心链路图 |
| `docs/engineering.md` | 新增代码前看工程规范 |
| `docs/modules/feed.md` | 深入 Feed、分页、热榜 |
| `docs/modules/interaction.md` | 深入点赞、收藏、评论、异步落库 |
| `docs/modules/recommendation.md` | 深入单路双塔推荐、模型快照、曝光过滤与版本游标 |
| `tools/twotower/README.md` | CPU 训练、留出评估、全量导出与快照上线 |
| `docs/optimization.md` | 理解高并发优化路线 |

## 11. 当前最值得关注的下一步

下一步适合实现曝光/播放事件批量落库。建议按“接口批量接收 -> RabbitMQ 投递 -> Worker 批量写库 -> 聚合更新统计”的路径阅读和扩展现有代码。
