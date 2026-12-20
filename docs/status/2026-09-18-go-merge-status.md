# JobLens Go 合并 —— 工作状态记录

> **快照时间**：2026-09-18（HEAD `b2ceba4`，工作区干净）
> **用途**：一页记录「已经完成什么」与「还没完成什么」；未完成项均给出阻塞原因、解除条件与执行命令。
> **配套文档**：总体方案 `docs/superpowers/plans/2026-09-18-joblens-go-merge.md`（v3.2）；分阶段计划 `phase1`–`phase4`（同目录）；冻结契约 `docs/contracts/`；性能结论 `docs/performance/`。
> **口径**：`$TAP` = `backend/`，`$PY` = Python 移植源（快照 `legacy/backend/`）。

---

## 一、总览

| 阶段 | 状态 | 说明 |
|---|---|---|
| Phase 0 基线 / 契约 / 对拍工具 | ✅ 完成 | legacy 快照、五份契约冻结、fixtures、golden 26 case、`cmd/difftest` 双跑工具 |
| Phase 1 viz 基础层 Go 化 | ✅ 完成 | config / cluster / collectors / store / scheduler / auth（与 legacy 逐条对齐） |
| 仓库结构收敛 | ✅ 完成 | Go 后端迁入 `backend/`；前端与 CI 融合；`legacy/` 保留至 Phase 5 退役 |
| Phase 2 detail 管线 | ✅ 完成 | 单图单遍管线；golden 26/26 逐帧回放通过；真实数据跨实现对拍 6 用例通过 |
| Phase 3 业务端点 + 路径合并 + 单体装配 | ✅ 完成（T12 真机验收项阻塞） | 46 端点 + Agent 面 + auth 13 路由 + 可选 Grafana 适配；`cmd/joblens` 单进程可运行 |
| Phase 4 生产灰度 / 回滚 | ⏳ 未开始（计划已产出） | 计划：`phase4.md`（356 行）；**Gate 0 三项真机验收阻塞** |
| Phase 5 `legacy/` + `cmd/server` 退役 | ⏳ 未开始 | 前置清单见 `phase4.md` Task 11 |

**一句话状态**：Go 单体 `cmd/joblens` 已完成开发并通过全部**本地**验证（22 包 `go test -race -short ./...` 全绿、`go vet` 干净、`frontend/` 与 `legacy/` 零改动）；距生产灰度只差 Gate 0 三项**真机**验收（本机 ES 不可达，见 §3.A）。

---

## 二、已完成工作

### Phase 0 —— 基线与契约

- `762c050` 导入 Python 后端快照（`joblens_front@cf6cb12`）；`6178445` CI 与 legacy 路径适配。
- `d2d749b` 冻结五份对外契约：`docs/contracts/{http-api,agent-api,tap-data-plane,stream-v2,auth-storage}.md`。
- `aa475f6` v1 fixtures（35MB）入 `backend/tests/fixtures/`；`094e973` detail v2 golden 26 case + 生成脚本。
- `4eeac73` `backend/cmd/difftest` 三面双跑对拍工具（归一化 diff、白名单机制）。

### Phase 1 —— viz 基础层

- `958c820` + `78a72ef` config（`VizConfig` 嵌套，TAP 字段不动；默认值/校验对齐 legacy）。
- `39c9748` cluster（本地 YAML mappings + tag 解析，对齐 `resolver.py`）。
- `8232f7e` collectors（6 个 Transform 插件，对齐 `base.py`）。
- `bf490d0` store（SQLite 10 表 DDL 原样复用 + 双向互操作）；`9a8df40` `user_groups` canonical 编码对齐 Python。
- `133b4a4` + `f47da0c` + `0cf05f9` scheduler（Condor/Slurm Provider；RESTD 契约对齐；404 恢复为错误）。
- `d8636e1` + `642d5ce` auth（session/OIDC/passwd/CSRF；scrypt 与 Python 互认；OIDC TLS 零值安全）。

### 仓库结构收敛

- `24e8abb` 前端并入 + CI 融合；`2dbc5a9` dockerignore；`268bf4f` Go 后端迁入 `backend/`；`c8d57e5` 计划与 POC 结论迁入 `docs/`；`4f7d39f` + `0722e23` 部署套件与 README 校准。
- POC 线（共享 PIT 分页器、进程内流消费、fake ES 压测）：`a6e71a9` → `97ac3f8` → `a3034d3`，结论见 `docs/performance/go-merge-poc.md`、`docs/performance/poc-pit-index-filter.md`。

### Phase 2 —— detail 管线（最大收益项）

**交付物**：`backend/internal/detail/`（协议/字段/模型/帧、epoch 桶累加器、降采样/稀疏树、分支规划与聚合合成、单图单遍管线、编排与多 cluster 聚合）；`service` 侧共享 PIT 预取与单层预算。

**验证证据**：
- golden 26 case 逐帧回放通过（`0313079`）。
- 真实数据跨实现对拍 6 用例通过（语义比对模式：批次边界无关 + 帧大小红线）：`b8f04e7`、`5ba4843`、`f8e92d0`；对拍暴露并修复 2 个缺陷（`78a87e1` Instant 支持无冒号时区、`f34197f` 数值键格式对齐 Python `str()`）。
- 结论归档：`docs/performance/phase2-realdiff.md`（`92eb26c`，性能口径 3 轮中位 `e770e3d`）。

**主要提交**：`5037a83` `8f7c0eb` `26dc36e` `cfe23c2` `7edf328` `47c6073` `96231a0` `bd8b806` `367b7a8` `0313079`；计划回填 `eb4aaca`；流式用例定义 `5ed95c4`。

### Phase 3 —— 业务端点 + 路径合并 + 单体装配

| 任务 | 内容 | 提交 | 验收证据 |
|---|---|---|---|
| T1 | envelope 三形态 + 脱敏请求日志（`x-request-id`） | `00a9edb` | 81+16 测试；流式响应透传断言 |
| T2 | 基础查询 + 可见性缓存（singleflight + 有界 LRU） | `ed908ee` | 筛选/排序/分页/统计、负 TTL、key 隔离单测 |
| T3 | 记录与可见性（monitor_record 幂等、分支码） | `563906b` | `NO_RECORD_FOR_JOB`/`STOP_BUT_RECORDED`/`JOB_NOT_EXIST` 单测；`FindJobs` 契约修复 |
| T4 | `job_monitor_data` 三路径统一 + 四条合并 | `846bad5` | collector 并发 search 数不变、多 tag 合并等价、since 下推 ES range、单层 cursor 往返 |
| T5 | `job_is_monitoring` 聚合 check + `job_opt` 组合 | `b310d0b` | per tag 单次 terms 聚合；`duration_sec`/`new_io_ready` 与逐 collector 版一致 |
| T6 | 详情流路由直连 detail 管线 | `14926ea` | 20 项：401/403/422/429、200 头与帧、流后 error 帧、断连取消 |
| T7 | dashboards CRUD + collectors 元数据 | `7490811` | CRUD/admin 权限/结构校验；`GET /collectors` 仅暴露 key/name/unit/chart |
| T8 | Agent 面（share/agent/relay/intro/availability） | `ac05c62` | token 全生命周期、relay 截断与缓存、ETag/304、错误码 404/410/400/502/429、单次聚合 |
| T9 | auth 13 路由 + 会话/CSRF 中间件 + CORS | `a168c05` | 模式分派、401、CSRF 拒绝、开放重定向防护、CORS 禁 `*` |
| T10 | 第三方回归 + Grafana 适配（默认关） | `8626183` | 冻结面覆盖钉死；开关门控/形状/datapoints/TAP 未动 |
| T11 | `cmd/joblens` 单体装配 + 冒烟脚本 | `539944f` `1752b8b` | 7 处路由注册；`assembly_test` 12 条路径断言（区分 Gin 默认 404） |
| T12.1 | difftest 用例集 31 → 46 条 + 三面覆盖钉死 | `e51cf5b` | `TestThreeFaceCaseCoverage`/`TestThirdPartyCasesStayUnchanged` 绿 |
| T12.4/5 | 计划回填 + Phase 4 计划产出 | `b2ceba4` | `phase3.md` 勾选回填；`phase4.md` 新建 |

**键点**：
- 路径合并落地：relay 页循环 → 单条共享 PIT 流；availability 逐 tag×逐 collector → 每 tag 单次 terms 聚合；token 校验+touch 合并单事务；timeseries 逐 tag 串行 → 进程内合并。
- 元数据收口评估结论：**本阶段不合并**（理由与漂移风险见 `backend/internal/viz/jobs/service.go` 头注）。
- TAP 数据面红线保持：注册块与中间件链逐条镜像 `cmd/server`，未改动。

### 本地验证证据（可复现）

```bash
cd backend && go vet ./...                      # 干净
cd backend && go test -race -short ./...        # 23 包全 ok
cd backend && gofmt -l .                        # 无输出
git diff --name-only b8a81de..HEAD -- frontend/ legacy/   # 空（零改动）
```

---

## 三、未完成工作

### A. 环境阻塞 —— Gate 0（灰度准入前置，缺一不可）

| 编号 | 事项 | 状态（2026-09-18 更新） | 证据 / 剩余 |
|---|---|---|---|
| G0-1 | 真机 difftest 三面双跑 | **已达成（本轮）**：ES 实为 `https://omat4htc-es.ihep.ac.cn:443`（ES 9.1.3，HTTP 200；此前按 `:9200` 探测结论有误）。Pass A 前端+Agent 对 Python 基线 **40/40**；Pass B 第三方对线上 TAP **6/6**；TAP 面 A/B **9/9** | 方法与归一化见 §六；报告 `/tmp/joblens-test/difftest-*.json` |
| G0-2 | 前端 Playwright 全绿 | **已达成（本轮）**：装 `@playwright/test@1.63` + chromium（npmmirror），新增 `frontend/playwright.config.ts` + `frontend/e2e/smoke.spec.ts`；**6/6 对 Go（3.0s）与 6/6 对 Python（2.3m）** | 结果见 §七；`frontend/` 因 G0-2 计划内新增（config + e2e + package 依赖） |
| G0-3 | 真机性能对照（p50 / 墙钟 / 请求数） | **已达成（本轮）**：7 个端点 ABBA×3 轮取中位，Go 全部不劣化（多数显著更优）：query_job miss 0.86×/hit 0.31×、is_recorded 0.82×、health 0.10×、availability 0.07×、is_monitoring 0.16× | 结果见 §七；原始数据 `/tmp/joblens-test/perf-g0-3.json` |

**现有替代证据（不可替代真机）**：T4/T5/T8 单测已锁定每次请求的 ES 调用次数（collector 并发 search 数不变、per tag 单次 terms 聚合）。

### B. 代码 / 配置债务（非阻塞，Phase 4 需复核或收敛）

| # | 事项 | 现状 | 处理时机 |
|---|---|---|---|
| 1 | pydantic 422 列表形状 | `user_groups` 缺参用例真机验证与 FastAPI 形态逐字段一致（`type/loc/msg/input`）；其余端点 422 逐字段复刻待 Phase 4 | 无需阻塞 |
| 2 | `job_visible_to_user` 403 | **真机已验证**：详情流 18 条流式用例 403/403 与基线一致（`1893f41` 补齐接线）；成功路径（可见作业）待补测试身份 | 灰度观察 |
| 3 | `VizConfig` 缺 `scalar_source/lookback/detail_records/total_timeout` | T6 暂读同名 env，配置面不可观测 | Phase 4 决定是否补进 `VizConfig` |
| 4 | 元数据启动期一致性校验 | Phase 3 结论不合并；建议 `registry 采集器名 ⊆ collectors.Registry` fail-fast | Phase 4 Task 10 |
| 5 | 多 tag 并行车道（`JOBLENS_DETAIL_PARALLEL_TAGS`）与共享 PIT 方案 B 回退开关 | Phase 2 约定；未决定生产开启 | 生产对拍后决定 |
| 6 | Grafana 适配默认关的验证盲区 | 默认关；若生产开启则从未验证 | 若启用需独立验收（`/grafana/`、`/query`、`/search`） |
| 7 | 生产 SQLite 是否多实例部署 | **未验证** | 写面切换（Phase 4 Task 7）前必须确认，否则先收敛单写实例 |

### C. 后续阶段（未开始）

- **Phase 4（灰度/回滚）**：计划已就绪未执行——镜像与 CI job（不覆盖 Python 镜像 tag）、compose 双栈单写纪律、nginx 按路由切流、灰度四阶段、回滚检查单 R1–R8、退役前置。**Gate 0 未过不得切流。**
- **Phase 5（退役）**：删除 `legacy/backend/`、`cmd/server` 与过渡开关；前置清单见 `phase4.md` Task 11。

---

## 四、解除阻塞后的执行顺序

1. **Gate 0 已完成**：G0-1（真机 difftest，§六）、G0-2（Playwright 双后端，§七）、G0-3（性能对照，§七）。
2. **与 Gate 0 可并行**：Phase 4 Task 1–3（Go 镜像/CI、compose 双栈、nginx 切流开关）+ Task 10（元数据启动期校验）。
3. **灰度**：Task 4 影子双跑 → Task 5 小流量只读面 → Task 6 全量只读面 → Task 7 写面**原子**单写切换 → Task 8 全量 + 观察窗；全程 Task 9 回滚检查单可用（演练 ≤5 分钟）。
4. **Phase 5 退役**：按 `phase4.md` Task 11 清单执行。

---

## 五、文档索引

| 文档 | 内容 |
|---|---|
| `docs/superpowers/plans/2026-09-18-joblens-go-merge.md` | 总体方案 v3.2（阶段划分、路径合并清单、红线） |
| `docs/superpowers/plans/2026-09-18-joblens-go-merge-phase1.md` | Phase 1 基础层计划与回填 |
| `docs/superpowers/plans/2026-09-18-joblens-go-merge-phase2.md` | Phase 2 detail 管线计划与回填 |
| `docs/superpowers/plans/2026-09-18-joblens-go-merge-phase3.md` | Phase 3 计划与状态回填（T1–T12 勾选、阻塞标记） |
| `docs/superpowers/plans/2026-09-18-joblens-go-merge-phase4.md` | Phase 4 灰度/回滚/退役前置计划（Gate 0、Task 1–11、12 项风险） |
| `docs/contracts/` | 五份冻结契约（http-api / agent-api / tap-data-plane / stream-v2 / auth-storage） |
| `docs/performance/phase2-realdiff.md` | Phase 2 真实数据跨实现对拍结论 |
| `docs/performance/go-merge-poc.md`、`poc-pit-index-filter.md` | POC 与共享 PIT / 索引过滤结论 |
| `backend/tools/difftest/cases.json` | 三面双跑用例集（46 条） |

---

## 六、真机测试记录（2026-09-18，Phase 3 后首轮端到端）

**目标**：用 `joblens_ihep_deploy` 的 dev 部署参数，在本地拉起 Go 单体并对真实上游做集成对拍（Gate 0-1）。

**环境与接入方式**
- ES：`https://omat4htc-es.ihep.ac.cn:443`（ES 9.1.3，集群 `omat4htc`）——本机直连 200；集群 scheme 经 SSH 只读取自 `192.168.83.20` 回环（`/api/clusters/scheme`），由本机静态服务 (:18081) 提供给两个后端（管理 API 白名单不放行本机，SSH 端口转发被服务端禁用）。
- 上游：TAP `http://192.168.83.20/tap`、registry `/registry/services`、Condor RESTD `:9680`、Slurm RESTD `:8080`（`SLURM_API_VERSION=v0.0.44`）。
- 两侧：Go 单体 `cmd/joblens`（:8080，`JOBLENS_AUTH_MODE=dev`，共享 SQLite）+ Python 基线 `legacy/backend`（uvicorn :8000，venv 本地）。
- 脚本（临时工作区 `/tmp/joblens-test/`）：`run-joblens.sh`、`run-legacy.sh`、`ab-tap.sh`（TAP 面 A/B）、scheme 快照服务、share token（`share-token.txt`，两进程共享同一 SQLite 使 token 双端可用）。

**结果**
| 对拍 | 范围 | 结果 |
|---|---|---|
| TAP 面 A/B | 本地单体 vs 线上 TAP：`/health` `/schema` `/data/raw`×2 `/data/timeseries`×2 `/data/summary`×2 `/data/check-job` | **9/9 diff=0**（`/schema` 采集器序与 `query_time_ms` 属两侧同源的 map 随机序/动态耗时，已归一化） |
| Pass A | 46 用例中前端 34 + Agent 6，Go vs Python 基线 | **40/40 PASS** |
| Pass B | 第三方 6，Go vs 线上 TAP | **6/6 PASS** |

**本轮暴露并修复的 parity 差距**（提交 `1893f41`）
1. 详情流缺 `job_visible_to_user` 403（18 条用例由「基线 403 / 目标 200」转一致）；
2. `es_health` 形态偏离（应返回 TAP `/ready` 数据 `{clusters,version,commit,build}`）；
3. `user_groups` 未强制 `cluster_name`（契约必填，缺参应 422）；
4. 缺 `/api/v2/share/{token}/stream`（GET/POST，NDJSON meta→records→done，meta 派生对齐 legacy：clusters 去 tag、首采集器 indices、auto 协商 page_size）；
5. relay 空结果 `pages_fetched` 应为 1（legacy 页循环语义）；
6. `cmd/difftest -var` 触发 nil map panic（工具缺陷，已修 + 回归测试）。

**归一化/白名单（均已在用例内注明理由）**：`time`（health 服务端时钟）、`build`/`commit`/`clusters`（es_health 实例构建与懒加载客户端键）、`last_heartbeat`（registry 实时心跳）、`generated_at`（响应生成时刻）、`query_time_ms`/`bytes`（耗时与流字节记账，同侧多次运行亦抖动）；`indices*`/`common_aliases`/`collectors` 数组排序（两侧同源 map 随机序）。第三方用例改用封闭历史窗口 `2026-09-17 20:00–21:00 +08:00`（计划口径：避免活跃写入与相对窗口造成假失败）。

**后续补充（同日）**：为让详情流走真实数据，写入一条 `monitor_record`（owner=dev-user、job=73992885.0、cluster=IHEPCondor、user_groups=dev-group；两后端共享同一 SQLite，故两侧同时可见）。该步骤暴露并在 `774f358` 修复了三个缺陷：`Store.AddRecord` 不感知 `user_groups` 的去重短路（记录永不落库而上层报成功）、`created_at` 被驱动格式化为 RFC3339（与 `dict(row)` 原文不一致）、`interop_test` 的假时钟时间炸弹。

> **更正（重要）**：该记录使作业对 dev-user「可见」，但 dev-group 的 Condor 路由落 fallback `schedd06`，而这些用例窗口（09-17）在该路由下**没有数据** → 那 18 条流式用例实际是**空结果比对**（仅 meta+done 两帧），并未覆盖真实数据路径。真实数据覆盖在 §8.1 改用 physics 路由（schedd10）后完成，并立刻暴露了两处新缺陷。

**已修复（本轮收尾）**
- `covered_until` 偏移写法（`3407c9e`）：根因不是格式器，而是**平局取向**——legacy 的
  `min(covered, default=params["to"], key=instant)`（`stream_detail.py:1043`）在等值时取**分支**
  值，Go 的 `stream.go`（内层 done 种子）与 `aggregation.go`（跨 cluster 聚合）都用严格 `<`，
  于是回退值（`RawParameters` 归一化后的 UTC）与内层种子覆盖了 pipeline 的窗口原文。
  改两处 `<=` 后：尾桶分支恒 UTC 写法、非尾桶回显 `chart.to` 原文（`+08:00`/`Z` 原样），
  与 legacy `stream_detail.py:631-647` 一致。**Pass A 39/40 → 40/40**；新增 3 条回归
  （尾桶 UTC / 非尾桶回显 / 平局取分支），detail 包含 golden 26 case 全绿。

**仍遗留（记录在案）**
- 校验错误体（422）形态：Go 对图表参数错误返回字符串 `{"detail":"mode"}`，FastAPI/pydantic
  为列表形态（`type/loc/msg/input`）。**消费方核对**：本仓前端 `src/api/detailStream.ts:43-44`
  对 `!response.ok` 只抛 `DetailStreamError('http_<status>', 'Request failed (<status>)')`，
  不解析 `detail`（NDJSON 内 `error` 帧才读 `kind/message`），故该差异不影响当前前端；
  逐字段复刻 pydantic 错误面属契约保真度工作，留待 Phase 4（如引入需要结构化错误的消费方）。
- 第三方面基线用「线上 TAP（旧构建）」代理已退役的 Python TAP；`bytes` 等少量记账差异属版本漂移（两侧同侧均抖动，已白名单）。

---

## 七、G0-2 / G0-3 结果（2026-09-18）

### G0-2 前端 Playwright（双后端同用例集）

| 项 | 内容 |
|---|---|
| 栈 | `@playwright/test@1.63` + chromium headless shell（`PLAYWRIGHT_DOWNLOAD_HOST=https://cdn.npmmirror.com/binaries/playwright`） |
| 文件 | `frontend/playwright.config.ts`（webServer 起 vite，`VITE_BACKEND_PROXY_TARGET` 指向被测后端）、`frontend/e2e/smoke.spec.ts`（6 用例） |
| 覆盖 | 应用启动无未捕获异常 / 经 vite 代理 `query_clusters` 200 且含集群 / `query_job` 200（dev 身份）/ 仪表盘路由渲染 + `dashboards` 200 / 详情路由渲染无异常 / 登录页渲染 |
| 结果 | **Go(:8080) 6/6（3.0s）**；**Python(:8000) 6/6（2.3m）** |

说明：用例为**冒烟级**（页面可渲染 + 同一条 vite 代理链路上的 API 200 + 无未捕获异常），不覆盖交互式面板/图表数值断言；生产等价反代（`/joblens/` 前缀、`/api` `/auth` 代理）已保留。命令：
`cd frontend && E2E_BACKEND_TARGET=http://127.0.0.1:8080 E2E_REPORT=/tmp/joblens-test/e2e-go.json npx playwright test`

### G0-3 真机性能对照（ABBA、3 轮取中位、每端点每侧 60 样本）

| 端点 | Go p50 | Python p50 | p50 比 | 判据 | 结论 |
|---|---|---|---|---|---|
| `query_job` 缓存未命中 | 49.69 ms | 57.89 ms | 0.86× | ≤1.10× | 达标 |
| `query_job` 缓存命中 | 0.74 ms | 2.36 ms | 0.31× | ≤1.10× | 达标 |
| `is_recorded` | 0.75 ms | 0.92 ms | 0.82× | ≤1.10× | 达标 |
| `health` | 0.72 ms | 7.45 ms | 0.10× | ≤ Python+5ms | 达标 |
| `availability` | 9.19 ms | 127.23 ms | 0.07× | 请求数 1（单测锁定） | 达标 |
| `job_is_monitoring` | 22.49 ms | 140.34 ms | 0.16× | 请求数 tags×1（单测锁定） | 达标 |
| `job_monitor_data`(raw) | 0.83 ms | 2.43 ms | 0.34× | — | 见下注 |

注：本轮测量时该作业对测试身份尚不可见（两侧一致走业务拒绝路径）；写入 monitor_record 后该窗口两侧一致返回 legacy 404「尚未采集」。合并项的**ES 调用次数**证据仍来自 T4/T5/T8 单测（collector 并发 search 数不变、per tag 单次 terms 聚合、availability tags×5→1、is_monitoring tags×(5+1)→1）。原始数据：`/tmp/joblens-test/perf-g0-3.json`。

### 该轮最终对拍计数

| 对拍 | 结果 |
|---|---|
| Pass A（前端 34 + Agent 6，对 Python 基线） | **40/40**（`covered_until` 平局取向修复后）；注意：其中 18 条流式用例走 dev-group 路由且该窗口无数据 → 空结果比对，真实数据路径见 §8.1 |
| Pass B（第三方 6，对线上 TAP） | **6/6** |
| TAP 面 A/B（9 查询，对线上 TAP） | **9/9** |
| E2E（前端冒烟 ×2 后端） | **6/6 + 6/6** |

---

## 八、真实前端负载压测、CI 修复与 82.26 手动栈（2026-09-18 续）

### 8.1 真实负载压测（暴露并修复两处关键缺陷）

**方法**：从 82.26 dev 库导出真实仪表盘 `job-detail-default`（v20）导入本机库，用 Playwright 驱动真实详情页**抓取前端实际发出的 `charts[]` 请求体**（Resources 4 图 tp=599/bw=7000；GPU/File IO/IO Latency/FS Metadata 各 1 图 tp=1280/bw=3000），窗口平移到有数据的小时并显式带 `user_groups:["physics"]`（模拟 physics 会话路由），对单体与 Python 基线（同机同 ES）双跑。

**修复前**：三个数据量大的 tab 全部以 `detail_frame_budget` error 帧结束（Resources 73KB / 0-3 complete；File IO 643B；IO Latency 651B），Python 同请求正常（2.52MB / 888KB / 426KB）。

**修复后**（`745ceb5` 分支字段补 `data.` 根 + `826604c` 出站预算逐帧计量）：

| tab | 单体 | Python | 结构核对 |
|---|---|---|---|
| Resources(4 图) | 0.332s / 2,512,645B / 3-3 | 0.595s / 2,523,337B / 3-3 | 15/15 帧，逐 output 点数一致 |
| File IO | 0.259s / 887,441B / 3-3 | 0.722s / 887,935B / 3-3 | 8/8 |
| IO Latency | 0.146s / 425,656B / 3-3 | 0.184s / 425,656B / 3-3 | 4/4 |
| GPU / FS Metadata | 0.025s / 0.020s / 3-3 | 0.018s / 0.024s / 3-3 | 2/2 |

**并发（Resources tab，c=1/2/4 × 20s）**：单体 3.62 rps / p50 0.260s、c=2 7.42 rps 零拒绝、c=4 命中准入；Python 1.69 rps / p50 0.566s 且 c=2 起大量拒绝（单体吞吐 2.1×、p50 快 2.2×）。

**附带修复**（`7ce625d`）：vite dev 代理缺 `/joblens/{auth,api}` 前缀改写 → 本地详情页一直 `Authentication initialization failed` 503（前端 SITE_BASE 带前缀落到 SPA fallback）；已按生产 nginx 语义补齐，并新增真实负载抓取用例 `frontend/e2e/capture.spec.ts`。

### 8.2 CI 修复与镜像（runner: htcondor01 / 82.24）

- `test-go` 改用 **`golang:1.27-alpine`**；runner 内网无法直连 Docker Hub → 镜像须预先同步到该机（已 `docker save | ssh docker load` 同步 `golang:1.27-alpine`；`node:20-alpine`、`nginx:1.27-alpine`、`almalinux:9.8` 原已具备）。
- 命令改用 `sh -c`（登录 shell 的 `/etc/profile` 会重置 PATH、丢掉 `/usr/local/go/bin`），并显式 `GOPATH=/tmp/go`、`GOPROXY=https://goproxy.cn,direct`、`GOSUMDB=sum.golang.google.cn`；本地与 82.24 均以该命令验证 `go vet ./... && go test ./...`。
- **移除 `test-python`**（legacy Python 测试移出 CI，仅本地对拍保留）；`build-backend-image` 的 `needs` 同步调整。
- 新增单体镜像 `backend/deployments/Dockerfile.joblens`（`golang:1.27-alpine` 构建 `./cmd/joblens` + `almalinux:9` 运行，`167bec6`）；已推送至 `origin`（`code.ihep.ac.cn:wangzhenyuan/JobLensSpectra`）。
- **首次真实跑出的两个新问题（已修）**：
  1. `internal/handler` 的 `TestRawPostResumePreservesLargeSnapshot` 在 CI 抖动失败（`expired status=410 searches=8`）：内层流的上游**异步预取**（`startPITPrefetch`，P0-2 特性）可能有在途 `_search` 落在测试采样之后，属测试与服务端预取的竞态。修法（测试侧，不动 TAP 数据面）：假 ES 增加在途计数，采样搜索基线前等待收敛（`a0db6e9`）；`-count=20` 与整包/全量均稳定。
  2. `build-*-image` 的 `docker login` 因 `TARGET_REGISTRY_USER` 为空失败：为构建/推送与部署触发加凭据守卫，缺失时打印 SKIP 并 `exit 0`（流水线不再因缺凭据变红），配置后自动恢复（`e387f36`）。
- **验证方式更正**：此前本地/82.24 的「验证」用了 `go test ... | tail`，管道会吞掉退出码 → 实际未校验失败。本轮改为记录**真实退出码**执行：本地与 82.24（runner 检出目录、`golang:1.27-alpine`）均 `go vet ./... && go test ./...` 退出码 0、23 包 ok、0 FAIL。

### 8.3 82.26 手动栈（与既有 dev 栈并存）

| 入口 | 内容 |
|---|---|
| `http://192.168.82.26:8091/joblens/` | 前端（真实前端镜像 + nginx，`BACKEND_UPSTREAM=spectra-backend:8000`） |
| `http://192.168.82.26:8092` | 单体直连（`/health` `/schema` `/api/v2/*` `/data/*`） |

容器 `spectra-backend`/`spectra-frontend`（网络 `visualization_default`）；数据目录 `/data/visualization-data-go/joblens.db`（dev 库副本，含真实仪表盘与记录）；auth=dev；管理 API 在 82.26 白名单内可直连 `192.168.83.20`。既有 dev 栈（8090/Python）未改动。已知限制：dev 模式用户固定 `dev-user` 且宿主机无该账号 → 组回退 `dev-group` → Condor 路由落 fallback schedd06，页面级真实数据需建一个属于目标组的 `dev-user`，或经 API 显式传 `user_groups`。

### 8.4 仍遗留

- 校验错误体（422）形态与 pydantic 逐字段复刻（本仓前端仅读状态码、不解析该结构，列为契约保真度项）。
- 第三方面基线用线上旧构建 TAP 代理已退役的 Python TAP（`bytes` 等记账差异属版本漂移）。
- difftest 建议增补「非空路由」用例——空结果比对会漏检真实缺陷（本轮两次印证）。
- 长窗口/压测后 RSS 峰值 ~9.3GiB（一次 6 天请求触发 GC 后回落 311MiB）→ 生产设 `GOMEMLIMIT` 并做分配剖析。
