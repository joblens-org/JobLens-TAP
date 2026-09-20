# Agent 面契约（v2，统一令牌版，2026-09-19）

> **契约 v2 变更**（设计文档 `docs/superpowers/specs/2026-09-19-api-auth-overhaul-design.md`）：
> - `share_tokens` 实体废弃：分享 = 用户访问令牌 + 作业路径，链接由前端本地构造；
> - 数据消费路径迁入 `/api/v2/agent/{token}/jobs/{cluster}/{job}/...`；
> - `/docs/data-intro*` 与 `/skill` 迁入访问令牌面（不再公开）；
> - `/api/v2/agent/*` 全部由 `AgentTokenAuth` 中间件统一校验（404/410），成功后 touch。
>
> 权威来源：`backend/internal/vizapi/{agent.go,agent_auth.go,relay.go,share_stream.go,availability.go}`、
> `backend/internal/viz/share/`。v1 细节见 git 历史。

## 1. 端点清单（v2 全量）

| # | 方法 | 路径 | 认证 | 请求 | 成功响应 |
|---|------|------|------|------|----------|
| 1 | GET | `/api/v2/joblens/agent-token` | cookie | - | `ok(row\|null)`，`Cache-Control: no-store` |
| 2 | POST | `/api/v2/joblens/agent-token` | cookie | user_groups / is_admin 取 session 快照（忽略 body） | `ok(row)`，no-store；旧 token 立即失效 |
| 3 | DELETE | `/api/v2/joblens/agent-token` | cookie | - | `ok(null)` |
| 4 | POST | `/api/v2/agent/{token}/collect` | 令牌 | body `{cluster_name, job_id}` | `{status:"accepted", message, recorded, note}` |
| 5 | GET | `/api/v2/agent/{token}/guide` | 令牌 | - | `text/plain` 指南（有意内嵌 token），no-store |
| 6 | GET | `/api/v2/agent/{token}/skill` | 令牌 | - | `text/plain` API 手册（与代码同源，内嵌 token），no-store |
| 7 | GET | `/api/v2/agent/{token}/data-intro` | 令牌 | 支持 `If-None-Match` | 双语字段释义文档（ETag；`private, no-store`） |
| 8 | GET | `/api/v2/agent/{token}/data-intro/version` | 令牌 | 支持 `If-None-Match` | `{"document":"data-intro","version":"<16hex>"}`（`no-cache`） |
| 9 | GET | `/api/v2/agent/{token}/jobs/{cluster}/{job}` | 令牌 | query `from`/`to`（必须成对） | `{job:{cluster_name,job_id}, introduction_url, generated_at, data:{records,pagination}}` |
| 10 | GET/POST | `/api/v2/agent/{token}/jobs/{cluster}/{job}/stream` | 令牌 | query `from,to,collector,max_records`；`fields` 当前不做投影；POST `{"cursor"}` 仅作兼容形状校验，不推进位置 | NDJSON：meta→records→done（error 可选）；`done.cursor` 为空，截断后缩窗重查 |
| 11 | GET | `/api/v2/agent/{token}/jobs/{cluster}/{job}/availability` | 令牌 | - | `{exists, count, job_id, cluster_name}` |

说明：管理面（#1-#3）成功响应用 envelope `ok()` = `{"data":..., "meta":{}}`，错误用
`err()`；令牌面（#4-#11）用标准 HTTP 语义裸 JSON。

## 2. Token 模型（统一访问令牌）

- 唯一主动凭证 = 用户级**访问令牌**（物理表 `agent_tokens`，名字保留以兼容 Python 基线，
  Phase 5 再统一命名）。
- **有效性** = 存在 + 未 `revoked` + `expires_at` > 当前 UTC ISO8601（字典序比较）。
- **统一校验**：`AgentTokenAuth` 中间件对全部 `/api/v2/agent/*` 校验——
  404 `agent token not found` / 410 `agent token expired or revoked`；
  成功后 `touch`（`last_used_at` 滑动，含 stream/availability）。
- **user_groups 快照**：token 创建时固化；数据面一律取令牌快照，忽略请求体，防越权。
- **is_admin 快照**（2026-09-20 起）：管理员会话创建/轮换令牌时固化 `is_admin=1`；
  管理员令牌可跨属主授权（tag 取集群全量、历史窗口以真实属主 grant 为准，语义见
  `job-authorization.md`）。管理员身份撤除后须撤销或轮换令牌方可生效；旧令牌
  迁移后默认 `is_admin=0`，需重新轮换获得管理员能力。
- **分享语义（重要）**：把带令牌的作业链接转发给他人 = 授权对方以你的身份访问数据
  （含触发采集、读取全部历史）；**管理员令牌等价于全库作业的读取与采集权限，
  转发后果严重得多**。撤回方式为撤销/轮换令牌（整枚失效，影响所有已发链接）。
  前端 ShareDialog 必须显著警告；令牌值绝不写入日志（`/api/v2/agent/` 前缀已脱敏）。

## 3. 错误码（令牌面）

| 状态 | 场景 | 响应体（裸 JSON） |
|------|------|--------------------|
| 404 | token 不存在（含已轮换） | `{"error":"agent token not found"}` |
| 410 | 过期或撤销 | `{"error":"agent token expired or revoked"}` |
| 400 | `from`/`to` 未成对 | `{"error":"from and to must be provided together"}` |
| 400 | body 缺 `cluster_name`/`job_id` 或非 JSON 对象 | `{"error":"cluster_name and job_id are required"}` 等 |
| 403 | 无已授权 tag | `{"detail":"no authorized tags"}` |
| 422 | 流参数校验（时间窗/collector） | `{"detail":"..."}` |
| 429 | 并发准入被拒（每 worker 在途上限） | `{"error":"collection busy"}` / `{"detail":"busy"}` + `Retry-After: 2` |
| 502 | 上游失败 | `{"error":"upstream TAP query failed","tap_message":...}` / `{"error":"collection failed","message":...}` 等 |

## 4. 数据读取语义（v2）

- **Relay（#9）**：缓存 key 由 v1 的 `token` 改为 `token|cluster|job`（作业不再是令牌的
  绑定属性）；页预算（`PAGE_CAP=20`/墙钟 90s/60s TTL/16 容量/32MiB 单条）与
  `pagination.truncated` 语义不变；失败不缓存。
- **Stream（#10）**：帧契约为 meta/records/done/error；准入 subject 取令牌用户名；
  记录固定 `flatten=true`，载荷位于 `fields` 的带点 `data.*` 键，当前不接受字段投影参数。
  当前实现不提供可用游标续传：`done.cursor=""`，POST cursor 只校验兼容请求体；
  `truncated=true` 时客户端必须缩小 `from/to` 时间窗重新 GET，并按原始身份去重。
- **Availability（#11）**：每 tag 单次 terms 聚合（v1 路径合并成果）；无已授权 tag → 403。
- **data-intro/version**：版本为文档内容 SHA-256 前缀，变更流程与 v1 相同；缓存策略
  由 `public, max-age=3600` 改为 `private, no-store`（凭证内容不公开缓存）。
