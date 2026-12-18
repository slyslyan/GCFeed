# 互动模块设计

## 1. 模块职责

互动模块处理点赞、收藏和评论。点赞、收藏支持异步落库，评论同步写库。

模块边界：

| 模块 | 职责 |
| --- | --- |
| `interaction` | 记录点赞、收藏、评论事实，处理状态变更、评论发布和评论删除 |
| `video` | 保存视频主体信息 |
| `video_stat` | 保存 `like_count`、`favorite_count`、`comment_count` 统计字段 |
| `account` | 提供登录用户身份，评论响应展示用户昵称和头像 |

## 2. 实现结构

```text
apps/api/internal/domain/interaction/
apps/api/internal/application/interaction/
apps/api/internal/infra/persistence/interaction/
apps/api/internal/interfaces/http/interaction/
```

## 3. 接口设计

| 方法 | 接口路径 | 作用 | 鉴权 | 幂等键 |
| --- | --- | --- | --- | --- |
| PUT | `/api/videos/{videoId}/like` | 点赞视频 | Bearer JWT | 支持 |
| DELETE | `/api/videos/{videoId}/like` | 取消点赞 | Bearer JWT | 支持 |
| PUT | `/api/videos/{videoId}/favorite` | 收藏视频 | Bearer JWT | 支持 |
| DELETE | `/api/videos/{videoId}/favorite` | 取消收藏 | Bearer JWT | 支持 |
| POST | `/api/videos/{videoId}/comments` | 发表评论 | Bearer JWT | 支持 |
| GET | `/api/videos/{videoId}/comments` | 获取评论列表 | 可匿名 | - |
| DELETE | `/api/comments/{commentId}` | 删除评论 | Bearer JWT | 支持 |

### 3.1 点赞

#### PUT `/api/videos/{videoId}/like`

请求头：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `Authorization` | 是 | `Bearer <access_token>` |
| `Idempotency-Key` | 否 | 客户端幂等键，最长 128 |

请求体：空

响应：

```json
{
  "video_id": 1001,
  "action_type": "LIKE",
  "active": true,
  "like_count": 18
}
```

#### DELETE `/api/videos/{videoId}/like`

请求头：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `Authorization` | 是 | `Bearer <access_token>` |
| `Idempotency-Key` | 否 | 客户端幂等键，最长 128 |

请求体：空

响应：

```json
{
  "video_id": 1001,
  "action_type": "LIKE",
  "active": false,
  "like_count": 17
}
```

### 3.2 收藏

#### PUT `/api/videos/{videoId}/favorite`

请求头：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `Authorization` | 是 | `Bearer <access_token>` |
| `Idempotency-Key` | 否 | 客户端幂等键，最长 128 |

请求体：空

响应：

```json
{
  "video_id": 1001,
  "action_type": "FAVORITE",
  "active": true,
  "favorite_count": 7
}
```

#### DELETE `/api/videos/{videoId}/favorite`

请求头：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `Authorization` | 是 | `Bearer <access_token>` |
| `Idempotency-Key` | 否 | 客户端幂等键，最长 128 |

请求体：空

响应：

```json
{
  "video_id": 1001,
  "action_type": "FAVORITE",
  "active": false,
  "favorite_count": 6
}
```

### 3.3 点赞和收藏如何异步处理

1. 先执行 Redis Lua。命中删除标记直接拒绝。个人状态和幂等键齐全、最近一次发布校验仍有效且三个计数字段都在时，直接更新。缺数据或校验过期时，脚本不写入，API 用一次 SQL 关联 `video`、`video_stat` 和当前用户的 `interaction_action`，只接受已发布的视频。查不到行为行表示未生效。
2. 回源后再执行同一脚本，复查删除标记，用 `HSETNX` 补齐缺失计数。个人状态缺失时恢复状态和上次幂等键。发布校验过期时同时复核个人状态，保留最近一分钟写入的状态，避免覆盖在途互动。相同的非空幂等键沿用上次结果。只在状态切换时用 `HINCRBY` 增减相应计数，下限为零。
3. 只有变化量非零才发布一条 `ActionChangedEvent`。API 收到 RabbitMQ 发布确认后返回 Redis 中的状态与总数。Worker 在三个队列分别处理落库、热榜和点赞通知，独立确认和重试。三者没有完成顺序保证。
4. 未启用异步依赖时直接写库。Redis 操作或消息发布失败时，用同一幂等键同步写 MySQL。写库确实改变了状态时，同步尝试计分和通知。确认超时仍有可能已经投递成功，降级路径复用原事件 ID 和发生时间，避免重投时重复计分。回源查询或同步写入失败会返回错误，已执行的 Lua 操作不会回滚。

| 对象 | 示例或默认名称 | 内容与有效期 |
| --- | --- | --- |
| 个人状态 Hash | `interaction:action:v1:42:101:like` | 按用户、视频和行为区分，收藏后缀为 `favorite`。保存 `status`、`idempotency_key`、`updated_at` 和 `verified_until`。状态有效期 30 天，发布校验有效 5 分钟，热路径不会推迟复核时间 |
| 视频计数 Hash | `video:stat:v2:101` | 每个视频一份，含 `like_count`、`favorite_count` 和 `comment_count`。Feed 回填新键时保留 15 秒，互动新建计数或发生增减时设为 24 小时 |
| Exchange | `gcfeed.interaction` | topic |
| Routing key | `interaction.action_changed` | 同一条消息带有事件 ID、用户、视频、行为类型、目标状态、变化量、幂等键和发生时间 |
| 落库队列 | `gcfeed.interaction.action_changed` | 根据 `active` 和库内状态更新明细与总数，不直接累加消息中的 `delta` |
| 热榜队列 | `gcfeed.interaction.action_changed.hot` | 按 `occurred_at` 入分钟桶，Lua 用 `event_id` 去重后按 `delta` 计分 |
| 通知队列 | `gcfeed.interaction.action_changed.notify` | 只给非本人的新增点赞写通知。接收者和 `interaction:like:<视频 ID>:<点赞人 ID>` 联合去重 |

队列名取配置的落库队列名及其 `.hot`、`.notify` 后缀。三个队列绑定相同的路由键。旧事件没有 `delta`，仍然落库，另外两个消费者跳过。评论的计分和通知继续同步处理。

启用 `mandatory` 并等待发布确认能发现没有任何队列匹配的情况。若只缺一条绑定，另外两个队列仍可收件，发布方可能得到成功。启动时重新声明并绑定各队列不会补发以前漏掉的消息。

**读写边界。** Feed 从 Redis 读取总数，缺失时回源 MySQL，当前用户的按钮状态来自 MySQL。排查时先看队列积压，再核对已提交的 `interaction_action` 和 `video_stat`。缓存过期能让总数重新回源，无法补发缺失的事件。

**定期对账。** Worker 每 5 分钟沿 `video_stat.video_id` 取至多 100 行，读完后从头轮巡。分批用 `interaction_action` 中 `status=1` 的点赞、收藏明细核对总数。只在两个旧值仍匹配时修正 MySQL，避免覆盖并发更新。落库队列有待投递消息或查询失败时跳过缓存修复，热榜和通知积压不影响对账。否则 Lua 跳过不存在的键和最近一分钟发生变更的计数，只校正已有 Hash 中的赞和收藏，不动评论和过期时间。

**边界。** 首次操作通常要回源。缓存命中时，点赞通知所需的数据库访问由通知消费者完成。队列深度不含已投递未确认消息，保护期也无法覆盖任意长的延迟。若删除标记写入失败，短期内仍可能命中旧校验。Worker 写库前会再次校验视频。队列积压时，取消事件的发生时间可能早于上次写库时间而被跳过。对账能纠正已提交明细与汇总的差异，无法恢复从未入库的用户操作。

**切换前检查。** 若旧部署使用带版本后缀的队列，先停止旧生产者并让旧 Worker 消费完积压，再切换 API 与 Worker。当前 Worker 订阅配置的落库队列及其两个后缀队列，不会自动接管其他旧队列。

### 3.4 发表评论

#### POST `/api/videos/{videoId}/comments`

请求头：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `Authorization` | 是 | `Bearer <access_token>` |
| `Idempotency-Key` | 否 | 客户端幂等键，最长 128 |

请求体：

```json
{
  "content": "这个剪辑节奏很好"
}
```

响应：

```json
{
  "id": 3001,
  "video_id": 1001,
  "user_id": 12,
  "user_nickname": "tester",
  "user_avatar_url": "https://example.com/avatar.png",
  "content": "这个剪辑节奏很好",
  "created_at": "2026-05-04T12:00:00Z",
  "comment_count": 4
}
```

### 3.5 评论列表

#### GET `/api/videos/{videoId}/comments`

请求参数：

| 参数 | 位置 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- | --- |
| `cursor` | query | string | 否 | - | 上一页返回的游标 |
| `limit` | query | int | 否 | 20 | 返回数量，最大 100 |

响应：

```json
{
  "items": [
    {
      "id": 3001,
      "video_id": 1001,
      "user_id": 12,
      "user_nickname": "tester",
      "user_avatar_url": "https://example.com/avatar.png",
      "content": "这个剪辑节奏很好",
      "created_at": "2026-05-04T12:00:00Z"
    }
  ],
  "next_cursor": "eyJjcmVhdGVkX2F0IjoiMjAyNi0wNS0wNFQxMjowMDowMFoiLCJjb21tZW50X2lkIjozMDAxfQ",
  "has_more": true
}
```

排序规则：

| 排序字段 | 方向 | 说明 |
| --- | --- | --- |
| `created_at` | DESC | 新评论靠前 |
| `id` | DESC | 同一创建时间下按评论ID倒序 |

游标内容：

| 字段 | 说明 |
| --- | --- |
| `created_at` | 当前页最后一条评论的创建时间 |
| `comment_id` | 当前页最后一条评论ID |

### 3.6 删除评论

#### DELETE `/api/comments/{commentId}`

请求头：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `Authorization` | 是 | `Bearer <access_token>` |
| `Idempotency-Key` | 否 | 客户端幂等键，最长 128 |

响应：

```json
{
  "comment_id": 3001,
  "status": 2,
  "comment_count": 3
}
```

权限规则：

| 用户身份 | 权限 |
| --- | --- |
| 评论作者 | 可删除自己的评论 |
| 视频作者 | 可删除自己视频下的评论 |
| 运营角色 | 可删除任意评论 |

## 4. 数据表设计

### 4.1 `interaction_action`

`interaction_action` 保存点赞和收藏，这两类行为共享 `user_id + video_id + action_type` 的唯一性约束。

| 字段 | 类型 | 约束 | 说明 |
| --- | --- | --- | --- |
| `id` | BIGINT | PK | 记录ID |
| `user_id` | BIGINT | NOT NULL | 用户ID |
| `video_id` | BIGINT | NOT NULL | 视频ID |
| `action_type` | VARCHAR(16) | NOT NULL | `LIKE` / `FAVORITE` |
| `status` | TINYINT | NOT NULL, DEFAULT 1 | 1有效/2取消 |
| `idempotency_key` | VARCHAR(128) | NULLABLE | 最近一次写入幂等键 |
| `created_at` | DATETIME | NOT NULL | 创建时间 |
| `updated_at` | DATETIME | NOT NULL | 更新时间 |

索引建议：

| 索引 | 字段 | 说明 |
| --- | --- | --- |
| `uk_user_video_type` | `user_id, video_id, action_type` | 保证同一用户对同一视频的同类行为只有一条记录 |
| `idx_video_type_status` | `video_id, action_type, status` | 支持按视频统计有效行为 |
| `idx_user_type_status` | `user_id, action_type, status` | 支持后续我的点赞、我的收藏列表 |

### 4.2 `interaction_comment`

`interaction_comment` 保存评论内容，删除采用状态更新。

| 字段 | 类型 | 约束 | 说明 |
| --- | --- | --- | --- |
| `id` | BIGINT | PK | 评论ID |
| `video_id` | BIGINT | NOT NULL | 视频ID |
| `user_id` | BIGINT | NOT NULL | 评论用户 |
| `content` | VARCHAR(1000) | NOT NULL | 评论内容 |
| `status` | TINYINT | NOT NULL, DEFAULT 1 | 1正常/2删除 |
| `idempotency_key` | VARCHAR(128) | NULLABLE | 创建评论幂等键 |
| `created_at` | DATETIME | NOT NULL | 创建时间 |
| `updated_at` | DATETIME | NOT NULL | 更新时间 |

索引建议：

| 索引 | 字段 | 说明 |
| --- | --- | --- |
| `idx_video_status_created` | `video_id, status, created_at, id` | 支持评论列表游标分页 |
| `idx_user_created` | `user_id, created_at` | 支持用户评论历史 |
| `uk_user_idempotency` | `user_id, idempotency_key` | 支持评论创建幂等 |

## 5. 状态枚举

### 5.1 Action Type

| 值 | 说明 |
| --- | --- |
| `LIKE` | 点赞 |
| `FAVORITE` | 收藏 |

### 5.2 Action Status

| 值 | 说明 |
| --- | --- |
| `1` | 有效 |
| `2` | 取消 |

### 5.3 Comment Status

| 值 | 说明 |
| --- | --- |
| `1` | 正常 |
| `2` | 删除 |

## 6. 核心业务规则

### 6.1 点赞和收藏状态变更

1. Worker 在事务前读取该用户、视频和行为对应的 `updated_at`。查询成功且时间非零时，忽略发生时间不晚于它的消息。查询失败则继续尝试写库。同步路径直接执行写事务。
2. 事务先锁定已发布的视频行，随后普通查询 `(user_id, video_id, action_type)` 对应的行为。这样可串行化同一视频的写入，避免首次互动时对不存在的行为加间隙锁引起的插入死锁。
3. 最近一次非空幂等键相同则沿用已有结果。按库中实际状态计算变化量，生效为 `status = 1`，取消为 `status = 2`。首次收到取消也会保留取消记录，总数不变。
4. 同一事务内写入行为，锁定并更新 `video_stat`。失败则回滚。Worker 成功后确认消息，不清除个人状态或视频计数缓存。

计数字段映射：

| `action_type` | 统计字段 |
| --- | --- |
| `LIKE` | `video_stat.like_count` |
| `FAVORITE` | `video_stat.favorite_count` |

计数约束：

| 操作 | 计数变化 |
| --- | --- |
| 生效 | `count + 1` |
| 取消 | `max(count - 1, 0)` |
| 幂等命中 | 返回已有结果 |

### 6.2 评论创建

处理流程：

1. 校验登录用户、`video_id` 和 `content`。
2. 查询视频，视频状态为 `Published` 时允许评论。
3. 创建 `interaction_comment`，状态为 `1`。
4. 在同一事务内将 `video_stat.comment_count` 加 1。
5. 返回评论详情和最新评论数。

内容约束：

| 字段 | 规则 |
| --- | --- |
| `content` | 去除首尾空白后长度为 1 到 1000 |

### 6.3 评论删除

处理流程：

1. 校验登录用户和 `commentId`。
2. 查询评论和所属视频。
3. 校验删除权限。
4. 评论状态为 `1` 时更新为 `2`，并将 `video_stat.comment_count` 更新为 `max(comment_count - 1, 0)`。
5. 评论状态为 `2` 时直接返回当前结果。

## 7. 幂等设计

写接口读取请求头 `Idempotency-Key`。点赞和收藏各自只记录最近的请求键，重试复用原键，新的操作应换键。

当前实现建议：

| 场景 | 处理方式 |
| --- | --- |
| 点赞/收藏状态变更 | 依赖 `uk_user_video_type` 控制唯一行为记录，重复请求返回当前状态 |
| 评论创建 | 使用 `uk_user_idempotency(user_id, idempotency_key)` 返回已创建评论 |
| 评论删除 | 删除操作本身幂等，重复删除返回当前删除结果 |

## 8. 错误码建议

| HTTP 状态 | 场景 | 响应 |
| --- | --- | --- |
| 400 | `video_id`、`commentId`、`limit`、`cursor` 或 `content` 校验失败 | `{"error":"invalid request"}` |
| 401 | 登录态缺失或 Token 失效 | `{"error":"invalid access token"}` |
| 403 | 删除评论权限校验失败 | `{"error":"comment permission denied"}` |
| 404 | 视频或评论记录缺失 | `{"error":"resource not found"}` |
| 500 | 服务内部错误 | `{"error":"internal server error"}` |

## 9. 测试用例

| 用例 | 预期 |
| --- | --- |
| 登录用户首次点赞公开视频 | 返回 `active=true`，`like_count + 1` |
| 登录用户取消点赞同一视频 | 返回 `active=false`，`like_count - 1` |
| 登录用户首次收藏公开视频 | 返回 `active=true`，`favorite_count + 1` |
| 登录用户取消收藏同一视频 | 返回 `active=false`，`favorite_count - 1` |
| 登录用户发表评论 | 返回评论详情，`comment_count + 1` |
| 匿名用户查询评论列表 | 返回状态为正常的评论，按创建时间倒序 |
| 评论作者删除评论 | 返回 `status=2`，`comment_count - 1` |
| 视频作者删除视频下评论 | 返回 `status=2`，`comment_count - 1` |
| 普通用户删除他人评论 | 返回 403 |
| 重复删除同一评论 | 返回 `status=2`，评论计数保持稳定 |

## 10. 前端接入点

| 页面 | 接入能力 |
| --- | --- |
| Feed 视频右侧操作栏 | 调用点赞和收藏状态接口，使用接口返回计数刷新按钮文案 |
| Feed 评论抽屉 | 按当前 `video_id` 拉取评论列表 |
| 评论输入框 | 登录用户提交评论，成功后插入列表顶部 |
| 未登录用户互动 | 引导到登录页 |
