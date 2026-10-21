# TAP 数据面契约（v2，公网收敛版，2026-09-19）

> **契约 v2 变更**：JobLens 向公网提供服务前的接口收敛（设计文档
> `docs/superpowers/specs/2026-09-19-api-auth-overhaul-design.md`）。v1 的 13 端点
> 冻结清单缩减为 2 个端点；删除的端点不再是契约面（无第三方消费，joblens_front
> 为唯一第三方且已合并）。v1 内容见 git 历史与 `docs/performance/phase4-difftest.md`。
> 权威来源：`backend/cmd/joblens/main.go`、`backend/cmd/server/main.go`、
> `backend/internal/handler`、`backend/internal/middleware/tapauth.go`。

## 1. 端点清单（v2）

| # | 方法 | 路径 | 认证 | 用途 |
|---|------|------|------|------|
| 1 | GET | `/health` | 免认证 | 统一健康探针（响应 `{"status":"healthy"}`，不含 ES/版本信息） |
| 2 | GET | `/api/v2/joblens/health` | 免认证 | 前端同源入口，与 #1 同一 handler |
| 3 | GET | `/data/timeseries` | **Bearer 访问令牌 + IP 白名单** | 时序聚合（供授权数据面板；仅单集群） |
| 4 | GET | `/ready` | 免认证 | 依赖就绪探针（管理 API/registry/调度器/SQLite）；失败详情只写日志 |
| 5 | GET | `/api/v2/joblens/ready` | 免认证 | 前端同源入口，与 #4 同一 handler |

**认证失败语义**：无/非法/过期令牌 → `401 {"code":401,"message":"missing or invalid access token"}`；
IP 不在白名单 → `403 {"code":403,"message":"ip not allowed"}`（白名单由
`TAP_TIMESERIES_ALLOWED_CIDRS` 配置，空 = 不限制；可信代理链由 `TAP_TRUSTED_PROXIES` 配置）。

**已删除端点（v2 不再提供）**：`/data/raw`、`/data/raw/stream`(GET/POST)、
`/data/timeseries/stream`、`/data/summary`、`/data/check-job`、`/collect`、`/collect/direct`、
`/schema`、`/skill`。触发采集与原始数据读取改经访问令牌面（见 `agent-api.md`）。

## 2. `/data/timeseries` 参数与响应

| 参数 | 必填 | 说明 |
|------|------|------|
| `cluster` | 是 | 仅单集群（多集群 400） |
| `job` | 是 | 原生 JobID |
| `metric` | 是 | 指标别名，逗号分隔（`cpu,mem,name,io_bytes,metadata_ops` 等） |
| `interval` | 是 | 分桶：`10s`/`1m`/`5m`/`1h` |
| `from` | 是 | 起始时间（ISO8601） |
| `to` | 否 | 默认 `now` |
| `agg` | 否 | 默认 `avg`：`avg/max/min/sum` |
| `by` | 否 | 空=全局；`host` / `collector` |

响应：`{"code":0,"message":"ok","data":{"metrics":[...],"records":[...],"stats":{...}},"meta":{...}}`；
错误：`{"code":<http状态>,"message":"..."}`。参数语义与统计口径与 v1 相同（实现未改）。

## 3. 第三方接入约束（v2）

- 数据面板须在约定 IP 段内并持有访问令牌；令牌按用户发放（管理面
  `GET/POST/DELETE /api/v2/joblens/agent-token`，见 `agent-api.md`）。
- 响应形状与统计语义保持向后兼容；新增字段为 additive-only。

## 2. 响应封装与状态码

> **v2 注记**：本节及以下各节为 v1 冻结细节；随端点删除，`/ready` 503、`collect` 207、
> `page_size` 协商、raw 记录字段承诺等条款已失效（仅 §1 保留的 3 个端点为现行契约）。
> `/data/timeseries` 的封装与 `meta` 语义仍适用。

- 统一封装：`{"code":int, "message":string, "data":omitempty, "meta":omitempty}`；`meta = {query_time_ms, clusters_queried, indices_hit}`。
- `code`：`0` 成功，`400` 参数错误，`500` 内部错误（backend/doc/API.md:65-71）。HTTP 状态：`200`/`207`（collect 部分成功）/`400`/`500`/`503`（ready 探针发现 ES 不健康）（backend/doc/API.md:73-81）。
- 错误形状：`{"code":<http状态>, "message":"..."}`，无 `data`（backend/internal/handler/errors.go:12-33）。
- 分页：`pagination = {has_more, next_cursor(omitempty), returned, total(omitempty)}`（response.go:19-24）。**`total` 带 omitempty——零 total 会被整体省略**（omitted-total），消费方语义见 Agent 面契约 §5。
- 流式端点（#4-#7）在开流前校验失败时回常规 JSON 封装；开流后错误走带内 `error` 帧（backend/doc/API.md:407-411）。流式帧：`meta`→`records`*→`done`（含 `status/complete/stop_reason/returned/truncated/cursor/bytes`），`429 too_many_requests` 超并发上限（backend/doc/API.md:367-413；backend/internal/handler/stream.go:69-76）。

## 3. `page_size` 协商契约（backend/internal/service/stream_request.go:28-56；backend/internal/service/stream.go:36-41）

- 仅作用于 raw 流（#4/#5）。取值为 `auto` 或**正整数**；空缺与 `auto` 等价；非正整数 → `400 page_size must be a positive integer or "auto"`。
- 协商规则（`auto`/缺省）：对请求的全部 collector 取 registry 中 `stream_page_size` 的**最小正值**（宽文档大页/窄文档小页取保守值）；全部未配置则回退全局默认 `TAP_STREAM_PAGE_SIZE`（默认 500，backend/internal/config/config.go:40）。
- **上限**：显式整数与协商结果一律被 `TAP_MAX_SIZE`（默认 10000）clamp（stream.go:40-41）。
- 推荐值经 `GET /schema` 的 `collectors[].stream_page_size` 对外可见（backend/internal/model/response.go:124）；当前注册值：cpumem=2000、io=2000、new_io_usage=256、fs_metadata=4、net=2000、gpu=2000（backend/collector-registry.json；backend/internal/model/registry.go:84-133 内置默认一致）。

## 4. 字段承诺范围（backend/internal/model/registry.go:29-45,361-378；backend/collector-registry.json）

- **可聚合别名**：registry 中声明 `summary_agg` 的别名参与 `/data/summary` 聚合——`extended_stats` → `stats[alias]={max,avg,p99}`；`sum`/`max`/`min`/`avg` → `stats[alias]={value}`。当前冻结集合：
  - `cpu`、`mem`（extended_stats，cpumem）
  - `io_bytes`、`io_write_bytes`（sum）、`metadata_ops`（max）、`metadata_ops_total`（sum）
- **Record 快捷字段**：registry 声明 `record_field` 的别名提取为 `/data/raw` 记录顶层字段，合法值仅 `cpu`/`mem`/`name`/`io_bytes`（registry.go:372-378；backend/doc/API.md:255）。
- 记录公共字段：`cluster`、`collector`、`time`、`host`、`job`（原生 string/int64）、`fields`（flatten=true）或 `data`（flatten=false）（backend/internal/model/response.go:34-48；backend/doc/API.md:239-253）。
- **registry 之外的任意 ES 原始字段不在承诺内**：可作为 `fields` 白名单查询、可经 alias 映射声明后升级为承诺，但其存在性、命名与形状随版本可变，第三方不得依赖。

## 5. 第三方接入约束与 difftest 覆盖集

- **只增不删**：既有 13 端点的方法、路径、请求参数名、响应封装键、错误码语义不得移除或重定义；新增参数/字段必须向后兼容（可选化），与 `protocol_version` additive-only 原则一致。
- **不改语义**：尤其 `pagination.total` 的 omitempty 行为、`done.truncated`/`complete` 终态语义（backend/doc/API.md:378-388）、`410 cursor_expired`（backend/doc/API.md:398）、`429 too_many_requests`（backend/doc/API.md:410）。
- POST `/data/raw/stream` 续传约束（backend/internal/handler/stream_body.go:17-70）：`Content-Type: application/json`、无 `Content-Encoding`（否则 415）；cursor 只能出现在 JSON body（query/`Last-Event-ID` 混用 → 400）；body 上限 128KiB（超限 413）；body 仅允许单键 `{"cursor"}`，cursor ≤64KiB。
- **difftest 最小覆盖集**（契约回归基线）：
  1. 13 端点路由存在性（方法+路径逐一）；
  2. `GET /data/raw` 封装键集与分页键集（含 `total` 省略行为）；
  3. `page_size=auto`/缺省/非法值/超上限四类协商结果；
  4. `GET /schema` 暴露 `stream_page_size` 与 summary_agg 别名集合；
  5. `GET /data/summary` 的 `stats` 键集与别名聚合形状；
  6. raw 流事件序（meta→records→done）与 `done` 终态字段；
  7. POST 续传的 400/413/415 边界；
  8. 错误形状 `{code,message}` 与 400/500/503 状态码。
- difftest 对照数据以本仓库实现当前行为 + `backend/doc/API.md` 为准；两者不一致时以代码为准并先修订文档再冻结（本文撰写时未发现冲突项）。
