# Agent 面契约冻结（Phase 0）

> 权威来源：`legacy/backend/`（Python 参考实现）。本文是 Phase 3 Agent 面 Go 移植与 difftest 的契约依据。
> 引用格式 `legacy/backend/文件:行号`。除 `/joblens/*` 为 cookie 认证外，`/share/{token}*`、`/agent/{token}*`、`/docs/data-intro*` 均免认证（token 即凭证）。全部挂载于 `prefix="/api/v2"`（legacy/backend/api/share.py:3-9）。

## 1. 端点清单（全量）

| # | 方法 | 路径 | 认证 | 请求 | 成功响应 |
|---|------|------|------|------|----------|
| 1 | POST | `/api/v2/joblens/share` | cookie | body `{cluster_name, job_id, user_groups?:[]}` | envelope `ok(data)`，data 见 §2（api/share.py:66-111） |
| 2 | GET | `/api/v2/joblens/agent-token` | cookie | - | `ok(row|null)`，`Cache-Control: no-store`（api/share.py:117-126） |
| 3 | POST | `/api/v2/joblens/agent-token` | cookie | -；user_groups 取 session 快照忽略 body | `ok(row)`，no-store；旧 token 立即失效（api/share.py:129-149） |
| 4 | DELETE | `/api/v2/joblens/agent-token` | cookie | - | `ok(null)`（api/share.py:152-159） |
| 5 | GET | `/api/v2/docs/data-intro` | 无 | 支持 `If-None-Match` | DATA_INTRO 双语文档，304 语义见 §6（api/share.py:43-46） |
| 6 | GET | `/api/v2/docs/data-intro/version` | 无 | 支持 `If-None-Match` | `{"document":"data-intro","version":"<16hex>"}`（api/share.py:49-60） |
| 7 | GET | `/api/v2/share/{token}` | token | query `from`/`to`（必须成对） | `{job:{cluster_name,job_id}, introduction_url, generated_at, data:{records,pagination}}`（api/relay.py:45-104） |
| 8 | GET/POST | `/api/v2/share/{token}/stream` | token | query `from,to,collector,fields,max_records,cursor`；POST 续传体仅 `{"cursor"}` | NDJSON/SSE 流：meta→records→done（error 可选）（api/streaming.py:121-122） |
| 9 | GET | `/api/v2/share/{token}/availability` | token | - | `{exists, count, job_id, cluster_name}`（api/stream_availability.py:17-68） |
| 10 | POST | `/api/v2/agent/{token}/collect` | token | body `{cluster_name, job_id}` | `{status:"accepted", message, recorded, note}`（api/agent.py:117-172） |
| 11 | POST | `/api/v2/agent/{token}/share` | token | body `{cluster_name, job_id}` | `{url, stream_url, availability_url, protocol_version, expires_at}`（api/agent.py:175-211） |
| 12 | GET | `/api/v2/agent/{token}/guide` | token | - | `text/plain` 指南，有意内嵌 token，`no-store`（api/agent.py:214-231） |

说明：`/joblens/*` 与 `/docs/*` 成功响应用 envelope `ok()` = `{"data":..., "meta":{}}`，错误用 `err()` = `{"error":{"code","message"}}`（api/envelope.py:15-26）；`/share/*`、`/agent/*` 用标准 HTTP 语义裸 JSON。

## 2. Token 模型

- **有效性** = 存在 + 未 `revoked` + `expires_at` > 当前 UTC ISO8601（字典序比较）（share/service.py:31-43）。
- **幂等创建（share token）**：同 `(cluster_name, job_id, canonical user_groups, created_by)` 且未过期未撤销时复用现有 token，由 DB 层保证（share/service.py:91-95）。
- **创建返回字段**：DB row ∪ `{url, stream_url, protocol_version, availability_url}`；`url = <public>/api/v2/share/{token}`，`stream_url = url+"/stream"`，`availability_url = url+"/availability"`（share/service.py:103-107）。agent 端点只回 §1#11 五键（api/agent.py:211）。
- **TTL**：share 用 `get_share_ttl_hours()`，agent token 用 `get_agent_token_ttl_hours()`（配置项，值未在本任务中核对——**未验证**具体默认小时数）。
- **轮换/撤销**：POST agent-token 轮换使旧值立即 404（api/share.py:134-136 注释；tests/test_agent_endpoints.py:230）；DELETE 撤销后 410。
- **touch 语义**：每次成功访问滑动续期——relay 200 前 `touch_share_token`（api/relay.py:95）；agent collect/share/guide 成功后 `touch_agent_token`（api/agent.py:162,209,226）。availability 与 stream **不 touch**（api/stream_availability.py、api/streaming.py 无调用）。
- **user_groups 快照**：token 创建时固化；agent 端点一律取 token 快照，忽略请求体，防越权（api/agent.py:9,131,190）。

## 3. 错误码全集（token 面）

| 状态 | 场景 | 响应体（裸 JSON） | 来源 |
|------|------|--------------------|------|
| 404 | token 不存在（含已轮换） | `{"error":"share token not found"}` / `{"error":"agent token not found"}` | api/relay.py:55；api/agent.py:78 |
| 410 | 过期或撤销 | `{"error":"share token expired or revoked"}` / `{"error":"agent token expired or revoked"}` | api/relay.py:58；api/agent.py:80-82 |
| 400 | `from`/`to` 未成对 | `{"error":"from and to must be provided together"}` | api/relay.py:59-63 |
| 400 | body 缺 `cluster_name`/`job_id` 或非 JSON 对象 | `{"error":"cluster_name and job_id are required"}` 等 | api/agent.py:102-114 |
| 429 | collect 准入被拒（每 worker 在途上限） | `{"error":"collection busy"}` + `Retry-After: 2` | api/agent.py:139-140 |
| 502 | 上游 TAP 失败 | `{"error":"upstream TAP query failed","tap_message":...}` / `{"error":"collection trigger failed"}` / `{"error":"collection failed","message":...}` / `{"error":"share creation failed"}` | api/relay.py:90-93；api/agent.py:148,157-160,207 |
| 500 | cookie 端点创建 share 兜底 | envelope `err("INTERNAL_ERROR",...)` | api/share.py:103-108 |

token 值绝不写入响应或日志（api/relay.py:6；tests/test_relay.py:245 日志脱敏佐证）；guide 正文有意回显 token 是唯一例外（share/guide.py:6-8）。

## 4. Relay 契约（`GET /share/{token}`）

- 常量：`PAGE_SIZE=10000`（单页 size）、`PAGE_CAP=20`、`WALL_CLOCK_BUDGET=90.0s`、缓存 `TTL=60s`、`CAPACITY=16`、`MAX_ENTRY=32MiB`（share/relay.py:21-26）。
- 页循环：按 TAP `next_cursor` 翻页聚合；`code!=0` 抛错 → 502（share/relay.py:151-153）。
- **truncated 语义**（绝不静默丢弃）：① 页数用尽仍有 `has_more`；② 墙钟超预算；③ `has_more` 但无 `next_cursor`——任一成立则 `truncated=true` 且强制 `has_more=true`（share/relay.py:125-176）。
- 返回 `pagination = {total, has_more, truncated, pages_fetched}`，`total or len(records)` 兜底（share/relay.py:178-186）。
- **缓存 key = token**（仅此一键）；仅「不带 from/to 的全量查询」走缓存；先验 token 再查缓存，保证撤销/过期即时生效（api/relay.py:70-82；share/relay.py:5-6）；失败响应不缓存（tests/test_relay.py:310）；TTL 过期淘汰 + LRU 容量淘汰 + 超过 32MiB 单条跳过缓存（share/relay.py:39-70；tests/test_relay.py:337-361）。

## 5. Availability 契约（`GET /share/{token}/availability`）

- 实现：对每个授权 cluster×`CURRENT_COLLECTORS`（`cpumem, net, gpu, new_io_usage, fs_metadata`，legacy/backend/tap/collector_selection.py:5 + collectors/registry.py:137）调 TAP `GET /data/raw?size=1&full_range=true&flatten=false&fields=data.job_id`，单请求整体预算 20s、单响应体 64KiB（api/stream_availability.py:40-56）。
- **omitted-total 语义（`PresenceEnvelope.count_for`）**：Go 侧 `pagination.total` 带 omitempty，零 total 被省略；此时必须 `returned`+`has_more` 同时在场才认定 0，否则 `PresenceError`（拒绝推断非空计数）（tap/presence.py:35-41）。同时校验：`code==0`、records 全部匹配 collector、`returned==len(records)`、`has_more=true` 而 records 空 → 拒、`total` 非零 ⟺ records 非空（tap/presence.py:42-48；tests/test_presence_omitted_total.py:29,63,95）。
- 错误码：404/410 同 §3；403 `no authorized tags`（无授权 cluster tag）；429 `busy` + `Retry-After: 2`（AdmissionError）；502 `availability upstream failed`（上游/超时/校验失败，含 `availability response budget`）（api/stream_availability.py:29-62）。

## 6. Share Stream 契约（`/share/{token}/stream`）

- 参数：`from/to`（成对，否则 400；不成对但提供单个 → 400）、时间窗非法/倒序 → 422、未知/弃用 collector → 422、`max_records` 1..100000 默认 100000、`fields`、`collector`（api/streaming.py:126-167）。
- 无 `from/to` 时向 TAP 传 `full_range=true`；`page_size=auto`、`format=ndjson`、`flatten=false` 固定传递（api/streaming.py:152-163）。
- **cursor 规则**：要求单 collector + 单 cluster tag（cluster 参数含逗号即拒绝）→ 否则 400（api/streaming.py:174-178）。scope = `sha256(json([token, params, user_groups]))`，签名游标 TTL 300s、HMAC-SHA256、base64url + `.` 签名、内层 cursor ≤64KiB、密封后 ≤96KiB，进程重启即失效（api/streaming.py:171-173；tap/stream_cursor.py:26-56）。打开失败 → 400 `cursor expired or query scope changed`（api/streaming.py:180-182）。
- **done.cursor 语义**：仅 `complete=true` 且 `truncated=false` 且单 cluster 时 seal 回传，否则空串（api/streaming.py:94-105）。
- 事件流：`meta`（附加 `protocol_version` 与 `cursor_scope`）→ `records`*→ `done`，中途失败插 `error`；完整且 ≤512KiB 的流缓存复用（api/streaming.py:87-118）。
- **POST 续传**：`Content-Type: application/json` 且无 `Content-Encoding`，body 仅含单个 `{"cursor"}`；cursor 出现在 query 或 `Last-Event-ID` → 400；非 JSON → 415；body >128KiB → 413；读体超时 10s → 408；重复键/尾随内容 → 400（api/stream_body.py:34-54）。
- 身份：`QueryIdentity(created_by 或 sha256(token), cluster, "agent")`，复用 TAP 准入预算（api/streaming.py:183-187）。

## 7. Intro / Guide 的 ETag 与版本规则

- ETag 恒为 `"<DATA_INTRO_VERSION>"`；`If-None-Match` 命中返回 304 无正文（api/share.py:34-40）。
- 版本 = DATA_INTRO 规范 JSON（sort_keys、紧凑分隔符）的 SHA-256 前 16 位 hex；只随内容变化，与重启/时间无关（share/intro.py:220-227）。
- 缓存策略：`/docs/data-intro` → `Cache-Control: public, max-age=3600`；`/version` → `no-cache`（配合 If-None-Match 零正文比对）；guide → `no-store`（敏感，内嵌 token）（api/share.py:46,59；api/agent.py:230）。
- 版本前缀/兼容规则：`protocol_version=2` 为 **additive-only**——事件形状（meta/records/done/error、游标、complete/truncated）与 v1 完全一致，v2 仅新增可选元数据键；解析端须容忍未知新键（share/guide.py:129-132）。
- 字段别名固定四条：`cpu→data.summary.cpuPercent`、`mem→data.summary.mem_rss_kb`、`io_bytes→data.job_total.rchar`、`metadata_ops→data.job_metadata_ops_rate`（share/intro.py:28-33）。

## 8. 测试佐证

`legacy` 下 `python3 -m pytest backend/tests/test_relay.py backend/tests/test_current_availability.py backend/tests/test_agent_endpoints.py backend/tests/test_share_api.py backend/tests/test_presence_omitted_total.py -q` → **77 passed**（2026-09-18 实测）。关键用例：截断/缓存/撤销即时生效（test_relay.py:132-244）、omitted-total（test_presence_omitted_total.py）、agent 契约键（test_share_api.py:259-288）、429/Retry-After（test_agent_endpoints.py）。
