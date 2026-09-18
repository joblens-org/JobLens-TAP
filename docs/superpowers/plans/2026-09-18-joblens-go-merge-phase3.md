# JobLens Go 合并 Phase 3 详细执行计划：业务端点 + 路径合并 + 单体装配

> **For agentic workers:** REQUIRED SUB-SKILL: 使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐任务执行。步骤用 `- [ ]` 跟踪。
> 上游方案：`docs/superpowers/plans/2026-09-18-joblens-go-merge.md` §8；Phase 2（detail 管线）为前置。
> 代码仓库：`/home/nowzycc/code/JobLensSpectra`（本仓 monorepo；**Go 代码在 `backend/`**）——下称 `$TAP` 指 `/home/nowzycc/code/JobLensSpectra/backend`；Python 移植源：`/home/nowzycc/code/joblens_front/backend`（下称 `$PY`；本仓快照 `legacy/backend/`）。

**Goal:** 把前端面 46 条路由（45 唯一路径，口径见 `docs/contracts/http-api.md`）、Agent 面全部端点接进 Go 单体，并落地「两跳消除」后的全部路径合并优化；第三方（Grafana）接入面保持兼容。

**Architecture:** `internal/viz`（业务服务）+ `internal/vizapi`（HTTP 层）+ `cmd/joblens`（三组路由装配）；所有查询经进程内 `service`/`detail`，不再存在 viz→TAP HTTP 客户端。

**Tech Stack:** Gin / POC 与 Phase 2 的 `detail` 管线 / `internal/store`（SQLite）/ `internal/auth` / `internal/scheduler` / `singleflight`（`golang.org/x/sync`）。

**前置状态**：Phase 1（基础层）与 Phase 2（detail 管线）完成。

**红线**：envelope 三形态与业务分支码不变；`/api/v2/joblens/*` 路径与参数不变；Agent 面 token 错误码（404/410/400/502/429）不变；第三方 `/data/*`、`/schema` 不变；日志 token 脱敏。

---


> **执行状态（2026-09-18，HTTP 管道层首波落地）**：T1（envelope/脱敏日志）、
> T6（详情流端点，直连 detail 管线）、T9（auth 13 路由与会话/CSRF 中间件）、
> T11（cmd/joblens 单体装配 + 冒烟脚本）已完成并提交（`00a9edb`/`14926ea`/`a168c05`/`539944f`）；
> TAP 数据面与 `cmd/server` 逐条镜像（零改动）；全仓 `go test -race -short ./...` 无回归。
> **已知遗留（后续任务收口）**：`job_visible_to_user` 403 待 T2/T5 提供作业可见性依赖；
> pydantic 422 列表形状折叠为字符串（待 T12 difftest 复核是否需逐字段复刻）；
> VizConfig 暂无 `scalar_source/lookback/detail_records/total_timeout` 字段，T6 暂读同名 env；
> Agent 面（T8）在 T11 中仅注册空组占位；T2–T5/T7/T8/T10/T12 未开始。

## 路径合并与优化清单（本阶段核心）

| # | 路径 | 现状调用链（Python） | 合并后（Go 单体） | 对应任务 |
|---|---|---|---|---|
| 1 | 详情流 `POST /joblens/job_monitor_data/stream` | viz→TAP：每 tag 串行 × 每分支 1 次 raw 流；开启 `scalar_source=timeseries` 时聚合图再 ×2（默认 raw 无此开销）；NDJSON 双向编解码 | `vizapi` → Phase 2 detail 管线（进程内、共享 PIT、单查询双 agg、并发预取） | T6（接线）/Phase 2 |
| 2 | `POST /joblens/job_monitor_data` | 三路径分派；`tap_query_raw_by_cluster` 内 **collector 串行**（默认 5 个 collector）；timeseries 路径 **逐 tag 串行**；**双层 cursor**（viz `RawCollectorCursor` 包 TAP cursor）；`since` 在 Python 全量过滤；`flatten=false` + 8 个 `data.*` 顶层投影 | 三路径统一编排；**collector 并行**（errgroup）；**timeseries 多 tag 合并**；**since 下推 ES range**；**单层 cursor**（对外字段不变）；同窗口一次编排 | T4 |
| 3 | `POST /joblens/job_is_monitoring` | `tap_check_job_by_cluster`：per tag × per collector `/data/raw`（size=1, full_range）+ per tag `/data/check-job`（duration）；约 tags×(5+1) 次 HTTP | 进程内 `CheckJob`：**单次 ES terms 聚合（count + min/max @timestamp）**，多 tag 并行；`duration_sec` 同源计算 | T5 |
| 4 | `POST /joblens/job_opt` | 预检 `tap_check_job_by_cluster`（同上重路径）→ 按 tag 串行 `tap_trigger_collect` | 进程内 check（聚合版）+collect 组合；tag 触发保持有界串行（agent 侧并发约束），去掉 HTTP 跳 | T5 |
| 5 | `GET /share/{token}`（relay）+ `/stream` | **页循环**（PAGE_CAP=20）逐页 TAP raw 聚合；TTL/LRU 缓存；stream 转发再编解码一轮 | **单次 PIT 流消费**（内部批次）；保留 20 页/90s 墙钟/60s TTL/16 容量/32MB 单条上限语义；**保留 `full_range` 发现语义**；stream 直出 | T8 |
| 6 | `GET /share/{token}/availability`（**本次增补**） | 逐 cluster tag × 逐 collector 串行 `/data/raw`（size=1, full_range）；Agent 每 10s 轮询、最长 5 分钟，请求数 tags×5 | 单次进程内 **ES terms 聚合**（按 collector count）；`PresenceEnvelope` omitted-total 语义与 404/410/403/429/502 错误码不变 | T8 |
| 7 | `GET /joblens/query_job` | RESTD 多 schedd `asyncio.gather`（已并行）+ `JobQueryCache` + `VisibilityCache`（anyio 单飞/正负 TTL） | Go 版同语义（`singleflight` + 有界 LRU）；集群/tag/registry 单例复用 | T2 |
| 8 | 通用 | viz 与 TAP 两套集群元数据、两套 tag 解析、两套 collector 元数据、两套 ES 连接池、两套超时/错误码/日志 | 各一套（Phase 1/2 已完成大半；**本阶段 T2/T3 做元数据收口评估并记录结论**） | T2/T3/T11 |
| 9 | Agent 面 | 每次请求：token 查询（SQLite）+ 业务 + `touch`；guide/intro 动态生成 | 单次事务内 token 校验+touch 合并；data-intro 静态内容编译期内嵌（ETag 不变） | T8 |
| 10 | 第三方 | TAP timeseries/raw/schema | 路径与语义原样保留（回归验证）；Grafana 适配层可选新增 | T10 |

---

## 任务总览

| Task | 内容 | 移植源 | 依赖 |
|---|---|---|---|
| T1 | envelope + 脱敏日志中间件 | `$PY/api/envelope.py`、`app/main.py` 中间件 | Phase 1 |
| T2 | 前端基础查询（query_job/clusters/groups/services/health） | `$PY/api/joblens.py` L44–248、`job_service.py`、`job_query.py` | T1 |
| T3 | 记录与可见性（monitor_record/is_recorded/user_records/job_is_exist） | `$PY/api/joblens.py` L283–456、`record_service.py` | T2 |
| T4 | job_monitor_data 三路径统一（路径合并重点） | `$PY/services/monitor_service.py`、`tap/router.py`、`tap/cursor.py`、`tap/transforms.py` | T2、Phase 2 |
| T5 | job_is_monitoring + job_opt 进程内组合 | `$PY/api/joblens.py` L249–277、L528–576、`collect_service.py` | T2 |
| T6 | 详情流路由接线 | `$PY/api/streaming.py`、`stream_response.py` | Phase 2、T3 |
| T7 | dashboards + collectors | `$PY/api/dashboards.py`、`collectors.py` | T1 |
| T8 | Agent 面 + relay + intro | `$PY/api/{share,agent,relay}.py`、`share/*` | T3 |
| T9 | auth 13 路由接入 + 会话/CSRF 中间件 | `$PY/auth/routes.py`、`passwd.py`、`oidc.py` | Phase 1 auth |
| T10 | 第三方接入回归 + Grafana 适配（可选） | TAP `doc/API.md` | T11 |
| T11 | cmd/joblens 单体装配 + 冒烟 | `$PY/app/main.py` | T1–T9 |
| T12 | Phase 3 验收（difftest/Playwright/轻接口） | — | 全部 |

---

## Task 1: envelope 与脱敏日志中间件

**Files:**
- Create: `$TAP/internal/vizapi/envelope.go`、`$TAP/internal/middleware/viz_log.go`
- Test: `$TAP/internal/vizapi/envelope_test.go`、`$TAP/internal/middleware/viz_log_test.go`

- [x] **Step 1.1: 写失败测试**

```go
func TestEnvelopeThreeForms(t *testing.T) {
	// ok(data, meta) → {"data":..., "meta":{}}
	// biz(data, "NO_MONITOR_DATA") → {"data":..., "meta":{"code":"NO_MONITOR_DATA"}}
	// err("INVALID_REQUEST", "msg") → {"error":{"code":..., "message":...}}
}

func TestVizLogRedactsTokenPath(t *testing.T) {
	path := "/api/v2/agent/abc123secret/collect"
	if redacted := RedactTokenPath(path); redacted != "/api/v2/agent/***/collect" {
		t.Fatalf("redacted=%q", redacted)
	}
}
```

- [x] **Step 1.2–1.4: 实现**（2026-09-18 完成：envelope 三形态 + zlog 中间件，81+16 测试，含流式响应透传与 x-request-id 回写） — envelope 三形态与旧 `{status,msg,data}` 的转换规则（前端 adapter 依赖：业务分支 HTTP 200 + `meta.code`）；日志中间件移植 `_redact_token_path`/`_safe_query`/`_safe_response_meta`（`$PY/app/main.py` L67–146），加 `x-request-id`。
- [x] **Step 1.5: 提交** — `feat(vizapi): envelope 三形态与脱敏请求日志`（`00a9edb`）

---

## Task 2: 前端基础查询（含 query_job 缓存/可见性）

**Files:**
- Create: `$TAP/internal/viz/jobs/query.go`、`cache.go`、`service.go`、`providers.go`
- Create: `$TAP/internal/vizapi/jobs.go`
- Test: `$TAP/internal/viz/jobs/*_test.go`（移植 `test_job_query_service.py`、`test_job_service.py`、`test_query_job_endpoint.py`）

移植源：`$PY/services/job_query.py`（筛选/排序/分页/统计、`JobQueryCache` TTL、`VisibilityCache` 正负 TTL+单飞）、`job_service.py`、`$PY/api/joblens.py` L44–248（`_effective_user_groups` 越权防护必须保留）。

**路径合并**：集群配置/`ResolveTags`/scheduler Provider 全部来自 Phase 1 单例；多 schedd 并行保留；可见性单飞用 `singleflight.Group` + 有界 LRU 实现。

- **元数据收口评估（Phase 1 遗留，Step 2.5 一并完成）**：收口 `internal/cluster`（viz mappings）与 TAP `cluster.Manager` 的合并、Go 内嵌 collector FIELDS 与 `collector-registry.json` 的统一。若评估后不合并，把理由与漂移风险（同一管理 API 两次拉取、别名/FIELDS 双份维护）写入决策记录并向 Phase 4 报告。

- [ ] **Step 2.1: 写失败测试**

```go
func TestQueryJobsFiltersAndPagination(t *testing.T) {
	jobs := []Job{job("a", "RUNNING", "2026-09-17T10:00:00+08:00"), job("b", "IDLE", ...)}
	got, total, stats := FilterSortPage(jobs, Query{Status: "RUNNING", Page: 1, Limit: 10, SortBy: "jobSubmitTime", SortOrder: "desc"})
	if total != 1 || len(got) != 1 || stats["RUNNING"] != 1 { t.Fatal(...) }
}

func TestVisibilityCacheNegativeTTLAndSingleflight(t *testing.T) {
	// 100 并发未命中 → loader 只调用 1 次；false 结果按负 TTL 缓存
	// key 变更（cluster/job/user/groups）必须隔离
}
```

- [ ] **Step 2.2–2.5: 实现**，`query_clusters`（配置列表）、`user_groups`（session/远端/linux 三来源复用 Phase 1）、`query_services`（registry 查询）、`health/es_health/ready`（复用 TAP health + storage）。
- [ ] **Step 2.6: 提交** — `feat(viz): 作业查询/集群/用户组/服务与可见性缓存`

---

## Task 3: 监控记录与可见性端点

**Files:**
- Create: `$TAP/internal/viz/records/records.go`、`$TAP/internal/vizapi/records.go`
- Test: 移植 `test_record_service.py`、`test_job_service.py` 相关用例、`test_job_monitor_data_auth.py`

移植源：`$PY/services/record_service.py`、`$PY/api/joblens.py` L283–456。语义：`monitor_record` 幂等（created=false 时返回 "Job has been record"）；`is_recorded` 业务分支码 `NO_RECORD_FOR_JOB`；`user_records` 列表；`job_is_exist` 的调度器查询 + SQLite 兜底（`STOP_BUT_RECORDED` / `JOB_NOT_EXIST` 分支码）。

- [ ] **Step 3.1: 写失败测试（幂等 + 分支码）**
- [ ] **Step 3.2–3.4: 实现**，提交 `feat(viz): 监控记录端点与分支码`

---

## Task 4: `job_monitor_data` 三路径统一（路径合并重点）

**Files:**
- Create: `$TAP/internal/viz/monitor/service.go`、`sections.go`、`transforms.go`
- Modify: `$TAP/internal/vizapi/jobs.go`（`POST /joblens/job_monitor_data`）
- Test: `$TAP/internal/viz/monitor/*_test.go`（移植 `test_job_monitor_data_auth.py`、`test_current_raw_contract.py`、`test_current_raw_paging.py`、`test_current_availability.py`、`test_monitoring_duration.py`）

移植源：`$PY/services/monitor_service.py`（三路径）、`tap/transforms.py`（`adapt_raw_to_monitor_data`/`build_sectioned_from_raw`/`adapt_timeseries_to_sectioned_data`/`get_section_metrics`）、`tap/cursor.py`（`build_paginated_response`/`filter_monitor_data_by_since`/cursor 编解码）。

**路径合并实现要点：**
1. **三路径统一编排**：`sections+interval → timeseries`；`sections → raw+section 过滤`；默认 raw。全部走同一 ES 客户端与同一窗口参数解析。**timeseries 路径现状逐 tag 串行 HTTP（`tap/router.py:83-99`），合并为一次进程内查询（多 tag 结果归并，`_merge_timeseries_responses` 语义不变）**。
2. **collector 并行**：现状 `for collector` 串行（`tap/router.py:138`，默认 5 个 collector）；Go 版把被查 collector 集合用 `errgroup` 并发，记录按 collector 归并（对外顺序 = 注册表顺序，difftest 锁定）。
3. **since 下推**：现状 Python 端 `filter_monitor_data_by_since`；Go 版在 ES 查询加 `@timestamp >= since` range（**下推后不再保留 Python 侧过滤**，difftest 验证语义一致，测试断言 ES body）。
4. **单层 cursor**：现状外层 `RawCollectorCursor`（scope=hash(cluster, job, from, to, collectors, fields, flatten, full_range)、collector、内层 TAP cursor）包内层；Go 版合并为一条签名 cursor（HMAC，复用 TAP `stream_cursor.go` 的 `cursorSigner`），**对外响应字段与错误语义不变**（cursor 过期 → `{require_full_refresh: true}`）。
5. **字段投影**：保持现状 8 个 `data.*` 顶层投影与 `flatten=false`（前端消费形状不变）。

- [ ] **Step 4.1: 写失败测试**

```go
func TestMonitorRawCollectorParallel(t *testing.T) {
	// fake ES 计数：2 collector 并发（总 search 数不变，墙钟 ≤ 串行模型）
}

func TestMonitorTimeseriesMergesTags(t *testing.T) {
	// 2 tag：断言单次编排完成，merge 后的 records/stats 与逐 tag 合并等价
}

func TestMonitorSincePushedDownToES(t *testing.T) {
	// 断言 ES 查询 body 含 @timestamp >= since 的 range filter
}

func TestMonitorSingleLayerCursorRoundTrip(t *testing.T) {
	// cursor 编解码 + 过期错误 → require_full_refresh 语义
}
```

- [ ] **Step 4.2–4.6: 实现并通过**，提交 `perf(viz): monitor_data 三路径统一（collector 并行/timeseries 多 tag 合并/since 下推/单层 cursor）`

---

## Task 5: `job_is_monitoring` + `job_opt` 进程内组合

**Files:**
- Create: `$TAP/internal/viz/monitor/check.go`、`collect.go`
- Modify: `$TAP/internal/vizapi/jobs.go`
- Test: 移植 `test_collect_service.py`、`test_collect_migration_readiness.py`、`test_job_is_monitoring` 相关用例

**路径合并**：
- `job_is_monitoring`：现状 per tag × per collector `/data/raw`（size=1, full_range）做存在性检查 + per tag `/data/check-job` 算 duration（`tap/monitoring_time.py`），约 tags×(5+1) 次 HTTP。合并为**单次 ES terms 聚合**（按 collector：count + min/max `@timestamp`）+ 多 tag 并行；`new_io_ready` 判定（`counts.new_io_usage > 0`）与 `time.duration_sec` 字段不变；**不涉及 SQLite**（主计划 §2.2 旧描述"读 SQLite"为笔误，以 `tap_check_job_by_cluster` 实际语义为准）。
- `job_opt`：预检复用同一聚合版 `CheckJob`；`tap_trigger_collect` 保持 tag 串行以约束 agent 并发；`already_monitoring` 短路响应不变。

- [ ] **Step 5.1: 写失败测试（new_io_ready 幂等短路 + already_monitoring 响应 + 单次聚合）**

```go
func TestCheckJobSingleAggregationPerTag(t *testing.T) {
	// fake ES 计数：per tag 只发 1 次 search（terms collector 聚合），不逐 collector 查询
	// 同时断言 duration_sec / exists / new_io_ready 与逐 collector 版本一致
}
```

- [ ] **Step 5.2–5.4: 实现**，提交 `feat(viz): is_monitoring 聚合 check 与 collect 进程内组合`

---

## Task 6: 详情流路由接线

**Files:**
- Create: `$TAP/internal/vizapi/streaming.go`、`stream_response.go`
- Test: 移植 `test_stream_http.py`、`test_stream_authorized_http.py`、`test_nginx_stream_http.py`、`test_stream_post_resume.py`

**路径合并**：`POST /joblens/job_monitor_data/stream` 直接调用 Phase 2 `detail.SelectedDetailStream`（无 HTTP/NDJSON 中间层）；校验（`ChartRequest`、token、权限）在流开始前完成 → 普通 JSON 错误；流开始后错误 → `error` 帧（`CheckedStreamResponse` 语义）；响应头 `Content-Type: application/x-ndjson`。

- [x] **Step 6.1: 写失败测试（流前 4xx JSON / 流中 error 帧 / 断连取消）**（20 项：401/403/422/429、200 头与帧、流后 error 帧、断连取消）
- [x] **Step 6.2–6.5: 实现**，提交 `feat(vizapi): 详情流路由（直连 detail 管线）`（`14926ea`；错误体三形状对齐 FastAPI {detail}/CheckedStreamResponse {error}，刻意不复用 envelope err）

---

## Task 7: dashboards + collectors

**Files:**
- Create: `$TAP/internal/vizapi/dashboards.go`、`collectors.go`
- Test: 移植 `test_dashboard_api.py`（含 admin 权限与 config 结构校验）

- [ ] **Step 7.1–7.3: 实现**（CRUD 走 `internal/store`；`GET /collectors` 从 `internal/collectors` 注册表输出，仅暴露 key/name/unit/chart），提交 `feat(vizapi): 仪表盘 CRUD 与采集器元数据`

---

## Task 8: Agent 面（share/agent/relay/intro）

**Files:**
- Create: `$TAP/internal/viz/share/{service,relay,intro,guide,availability}.go`、`$TAP/internal/vizapi/{share,agent,relay,intro,availability}.go`
- Test: 移植 `test_share_api.py`(430)、`test_share_storage.py`、`test_relay.py`(397)、`test_intro_endpoint.py`、`test_agent_endpoints.py`、`test_current_availability.py`、`test_presence_omitted_total.py`、`test_stream_authorized_http.py`（availability 部分）

移植源：`$PY/share/*`、`$PY/api/{share,agent,relay}.py`、**`$PY/api/stream_availability.py`、`$PY/tap/presence.py`**。

**路径合并**：
- **relay**：页循环 → 单次 `Store.OpenRawStream`（Phase 2/POC），内部按 20 页等价预算与 90s 墙钟截断；保留 TTL 60s/容量 16/单条 32MB 的进程内缓存（Go 版带锁 LRU）；**`full_range`（无 from/to 的全量查询）复用 Phase 2 Task 6 的时间范围发现语义**（无数据空结果成功返回）。
- **availability（本次增补）**：现状逐 tag × 逐 collector 串行 `/data/raw`（size=1, full_range，tags×5 次，Agent 每 10s 轮询）→ 单次进程内 **ES terms 聚合**（按 collector count）。`$PY/tap/presence.py` 的 `PresenceEnvelope.count_for` / omitted-total 语义、响应字段（exists/count/job_id/cluster_name）与错误码（404/410/403/429/502）不变。
- **token 校验+touch 合并**：`GetAgentTokenByToken` + `Touch` 一次事务完成（现状两次查询），撤销即时生效语义不变。
- **intro**：`$PY/share/intro.py` 的双语文档与 SHA-256 版本前缀内嵌 Go（`//go:embed`），ETag/304 行为不变；intro 中的 availability 轮询文档保持不变。
- **agent collect**：复用 T5 的 collect 组合；`collect_gate` 并发闸（TAP `limiter` 已有同构实现）；`_ensure_monitor_record` 幂等写入。
- token 错误码：404/410/400/502/429 与 `Retry-After: 2` 原样。

- [ ] **Step 8.1: 写失败测试（token 生命周期/错误码/relay 截断/ETag 304/availability 单次聚合）**
- [ ] **Step 8.2–8.6: 实现并通过**，提交 `feat(viz): Agent 面、relay 单次 PIT 流与 availability 聚合`

---

## Task 9: auth 13 路由接入

**Files:**
- Create: `$TAP/internal/vizapi/auth.go`、`$TAP/internal/vizapi/csrf.go`
- Test: 移植 `test_auth_config_modes.py`、`test_auth_oidc.py`、`test_auth_passwd.py` 的 HTTP 层用例

路由：`/auth/mode`、`/auth/me`、`/auth/csrf`、`/auth/logout`、`/auth/external/start|callback`、`/auth/oidc/login|callback`、`/auth/passwd/login`、`/auth/admin/access-codes`（POST/GET）、`revoke`、`/auth/admin/password`（PUT）。中间件：session 解析、CSRF 校验（写方法）、401 重定向契约（`/auth/external/start?next=`）；CORS 禁 `*`。

- [x] **Step 9.1: 写失败测试（模式分派 + 401 + CSRF 拒绝 + 开放重定向防护）**（13 路由 + 中间件豁免 + CORS 禁 * 均有测试）
- [x] **Step 9.2–9.5: 实现**，提交 `feat(vizapi): auth 路由与会话/CSRF 中间件接入`（`a168c05`；中间件为收拢实现——legacy 仅 admin 写端点强制 CSRF，已按其语义分派）

---

## Task 10: 第三方接入回归 + Grafana 适配（可选）

**Files:**
- Create: `$TAP/internal/vizapi/grafana.go`（独立开关 `JOBLENS_GRAFANA_ENABLED`，默认关）
- Test: `$TAP/tools/difftest/cases.json` 增加第三方用例；`grafana_test.go`

- [ ] **Step 10.1: 第三方回归** — difftest 覆盖 `/data/timeseries`、`/data/timeseries/stream`、`/data/raw`、`/schema`（响应形状与查询语义不变；字段承诺集 = registry 可聚合 alias）。
- [ ] **Step 10.2: Grafana SimpleJSON 适配**（可选，独立开关）：`GET /grafana/`（连通性）、`POST /grafana/query`（映射 `/data/timeseries` → `{target, datapoints:[[value, ts],…]}`）、`POST /grafana/search`（可聚合指标列表）；**不改动 TAP 原始端点**。
- [ ] **Step 10.3: 提交** — `feat(vizapi): 第三方接口回归与 Grafana 适配层（可选开关）`

---

## Task 11: `cmd/joblens` 单体装配

**Files:**
- Create: `$TAP/cmd/joblens/main.go`、`$TAP/scripts/smoke-joblens.sh`
- Test: `$TAP/cmd/joblens/assembly_test.go`（起全路由的 httptest）

装配顺序：config → cluster（InitialFetch + mappings 校验）→ storage（ES client manager）→ service/handler（TAP 数据面）→ store → auth → scheduler → collectors → detail → viz → vizapi → 三组路由（TAP/前端/Agent）→ 优雅退出。

- [x] **Step 11.1: 写装配测试**（三组路由注册齐全、启动校验失败即退出、优雅关闭）（cmd/joblens 1.46s 全绿）
- [x] **Step 11.2: 实现 + 冒烟脚本**（TAP 面/前端面/Agent 面各 3 条 curl，含 1 条流式）（Agent 面为占位组，脚本对其返回 404 判 FAIL 留待 T8；bash -n 通过）
- [x] **Step 11.3: 提交** — `feat(cmd/joblens): 单体装配与冒烟脚本`（`539944f`）

---

## Task 12: Phase 3 验收

- [ ] **Step 12.1: difftest 三面全量** — `cmd/difftest` 用例 ≥44（前端 20 + Agent 10 + 第三方 6 + 流式 6），全部归一化 diff=0；**availability 与 job_is_monitoring 独立用例（含 omitted-total、多 tag、duration_sec）**。
- [ ] **Step 12.2: 前端 Playwright** — 对 Go 后端全绿（登录/列表/详情/分享/仪表盘）；前端在本仓 `frontend/`，E2E 用例与测试栈按本仓配置执行。
- [ ] **Step 12.3: 轻接口性能** — `query_job`（缓存命中/未命中）、`is_recorded`、`health` 的 p50 对比；`job_monitor_data` raw 路径 collector 并行后墙钟下降报告；**`availability`（tags×5→1）与 `job_is_monitoring`（tags×(5+1)→1）的请求数与墙钟前后对照**。
- [ ] **Step 12.4: 文档回填** — 更新 v3.1 方案勾选；产出 Phase 4 计划（灰度/回滚检查单）。
- [ ] **Step 12.5: 提交** — `chore(phase3): 验收与文档回填`

---

## 自检清单

- [ ] 46 条前端面路由（45 唯一路径）+ Agent 面全部可用；envelope/分支码/错误码 difftest 零差异
- [ ] 路径合并清单逐项落地并有前后对照数据（T4/T5/T8 的合并项）；无一项靠扩白名单通过
- [ ] availability / job_is_monitoring 合并项有前后对照数据（请求数 tags×5、tags×(5+1) → 1，含 duration_sec 与 omitted-total 对拍）
- [ ] 元数据收口评估有结论（cluster manager / collector registry 合并或记录不合并理由）
- [ ] 第三方端点（timeseries/raw/schema）行为不变；Grafana 适配层默认关且不影响原始端点
- [ ] `cmd/joblens` 单进程可启动；TAP 数据面行为零改动；日志无 token 泄漏（grep + 测试）
- [ ] 前端代码未改动（本仓 `frontend/` 仅做 E2E 验证）；提交按 Task 粒度、可回滚
