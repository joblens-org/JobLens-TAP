# JobLens Go 合并 Phase 4 详细执行计划：生产灰度、回滚检查单与退役准备

> **For agentic workers:** REQUIRED SUB-SKILL: 使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐任务执行。步骤用 `- [ ]` 跟踪。
> 上游方案：`docs/superpowers/plans/2026-09-18-joblens-go-merge.md` §9；Phase 2/3 为前置（见各自计划状态区）。
> 代码仓库：`/home/nowzycc/code/JobLensSpectra`（本仓 monorepo；**Go 代码在 `backend/`**）——下称 `$TAP` 指 `/home/nowzycc/code/JobLensSpectra/backend`；Python 移植源：`/home/nowzycc/code/joblens_front/backend`（下称 `$PY`；本仓快照 `legacy/backend/`）。

**Goal:** 把已装配完成的 `cmd/joblens` 单体（TAP 数据面 + 前端面 46 端点 + Agent 面 + auth 13 路由 + 可选 Grafana 适配）以「影子对拍 → 小流量只读面 → 全量只读面 → 写面单写切换 → 全量」路径安全切到生产，任一阶段 ≤5 分钟可回滚；同时完成 Phase 5 退役 `legacy/`、`cmd/tap`、`cmd/server` 的前置准备。

**Architecture:** 灰度期双栈并存——Python（`legacy/backend/`，过渡期 SQLite 单写方）与 Go 单体（`cmd/joblens`，SQLite 只读 / ES 只读）同跑；前端面与 Agent 面由 nginx 按路由切流（`nginx/container.conf`），TAP 数据面（`/data/*`、`/schema`）由部署层切换；写面切换是**原子的单写方迁移**。

**Tech Stack:** Go 1.25 / Gin / go-elasticsearch v8 / modernc.org/sqlite（WAL）/ nginx（`nginx/container.conf`、`nginx/joblens.conf`）/ GitLab CI / docker compose。

**前置状态（已验证）**
- Phase 1（基础层）、Phase 2（detail 管线 + golden 26/26 + 真机对拍）、Phase 3（业务端点 + 路径合并 + 单体装配）全部落地。
- 提交：T1 `00a9edb`、T2 `ed908ee`、T3 `563906b`、T4 `846bad5`、T5 `b310d0b`、T6 `14926ea`、T7 `7490811`、T8 `ac05c62`、T9 `a168c05`、T10 `8626183`、T11 `539944f`+`1752b8b`、T12.1 `e51cf5b`。
- 交付物：`cmd/joblens` 单进程 = TAP 数据面（与 `cmd/server` 逐条镜像，零改动）+ 前端面 46 端点 + Agent 面 + auth 13 路由 + 可选 Grafana 适配（`JOBLENS_GRAFANA_ENABLED` 默认关）。
- 部署现状：CI 三条测试线（`test-go` / `test-python` / `test-frontend`）+ 两个镜像（`build-backend-image` → `legacy/backend/Dockerfile`，即 Python；`build-frontend-image`）+ `trigger-deploy-pipeline`（main 触发部署项目）；`docker-compose.yml` 过渡期后端仍为 Python 镜像；前端经 `nginx/container.conf` 代理到 `joblens-backend:8000`。
- `cmd/joblens` 监听 `TAP_PORT`（默认 `8080`，`internal/config/config.go:15`）；`legacy` 监听 `PORT`（默认 8000）。

**红线**
- 对外契约不变：envelope 三形态与业务分支码、`/api/v2/joblens/*` 路径与参数、Agent token 错误码（404/410/400/502/429）、第三方 `/data/*` 与 `/schema` 响应形状及查询语义（`docs/contracts/`）。
- 日志 token 脱敏：`/api/v2/agent/`、`/api/v2/share/` 路径首段恒为 `***`；对应 nginx location `access_log off`（`nginx/container.conf` 已具备）。
- 灰度期 SQLite **单写**：Python 保持写、Go 只读；写面切换为原子事件（切换前停 Python 写并 checkpoint），不得双写。
- 回滚可用性优先于进度：任一阶段命中回退触发即回退；未通过 Gate 0 不得开始任何真实切流。

---

## 0. Phase 4 起点：环境阻塞项与遗留债务（先读）

### 0.1 未完成的环境阻塞项（= Gate 0，灰度准入前置）

以下三项在 Phase 3 因本机环境不可达未完成，**Phase 4 必须先补做**：

| # | 阻塞项 | 阻塞原因（已验证） | 补做后证据 |
|---|---|---|---|
| 1 | 真机 difftest 三面双跑，归一化 diff=0 | 需 ES 可达；本机对 `192.168.82.26:9200` / `omat4htc:9200` / `192.168.83.20:9200` 均 HTTP 000，仅 TAP:80 `http://192.168.83.20/tap` 放通 | `/tmp/phase4/difftest.json` + 摘要 |
| 2 | 前端 Playwright 全绿（登录/列表/详情/分享/仪表盘） | 需 ES + 前端 E2E 栈；`frontend/` 当前**无 Playwright 配置**（已验证：无 `playwright.config.*`、`package.json` 无 playwright 依赖，仅 Vitest） | E2E 报告 + 用例清单 |
| 3 | 真机性能对照（p50 与墙钟） | 同上（需真实 ES 且需 Python 基线双跑） | `docs/performance/phase4-perf.md` |

### 0.2 其他遗留（Phase 4 需复核/收敛）

- pydantic 422 列表形状折叠为字符串：真机对拍复核（`docs/contracts/http-api.md` §2 三种错误形状）。
- `job_visible_to_user` 403 接缝：已有单测，真机 difftest 待验。
- `VizConfig` 缺 `scalar_source` / `lookback` / `detail_records` / `total_timeout`：T6 暂读同名 env；Phase 4 需决定是否补进 `VizConfig`。
- 多 tag 并行车道（`JOBLENS_DETAIL_PARALLEL_TAGS`）与 `JOBLENS_DETAIL_SHARED_PIT_TAGS` 方案 B 回退路径：Phase 2 约定，生产对拍后决定是否开启。
- 元数据收口：Phase 3 结论 **本阶段不合并**，建议 Phase 4 增加启动期 `registry 采集器名 ⊆ collectors.Registry` 一致性校验（见 Task 10）。

---

## Gate 0：灰度准入门槛（三项环境阻塞项）

> **门禁**：G0-1/2/3 全部通过并归档证据，方可进入 Task 4 之后的任何真实切流；未通过时可并行推进 Task 1–3（镜像/编排/切流开关）与 Task 10（元数据校验），但**不得把用户流量导向 Go**。

### G0-1 真机 difftest 三面双跑（归一化 diff=0）

- Files: 报告归档 `docs/performance/phase4-difftest.md`（新建，记录命令/环境/结论）
- [ ] **G0-1.1 起 Python 基线**（`legacy/`；端口 8000）与 **Go 目标**（`$TAP/cmd/joblens`；`TAP_PORT=8080`），两者均连同一 ES。
- [ ] **G0-1.2 执行双跑**（46 用例，含流式）：

```bash
cd $TAP
go run ./cmd/difftest \
  -cases tools/difftest/cases.json \
  -baseline http://<python-baseline>:8000 \
  -target   http://<go-joblens>:8080 \
  -out      /tmp/phase4/difftest.json \
  -token "$DIFFTEST_TOKEN" -job "$DIFFTEST_JOB" -cluster "$DIFFTEST_CLUSTER"
```

- [ ] **G0-1.3 验收判据**：全部用例 PASS、**归一化 deep-equal（diff=0）**；流式逐帧仅白名单 `id/cursor/duration_ms/timestamp`；第三方面（`/data/timeseries`、`/data/raw`、`/schema`）响应形状与查询语义不变；`tools/difftest/cases.json` 用例数与三面覆盖继续由 `internal/difftest` 冻结测试（`TestThreeFaceCaseCoverage` 等）钉死，**不得为通过而放宽断言或改期望**。
- [ ] **G0-1.4 归档**：报告写入 `docs/performance/phase4-difftest.md`（环境、命令、原始 JSON 路径、逐面结论；白名单如有变更须同步 `docs/contracts/stream-v2.md`）。
- 证据：`/tmp/phase4/difftest.json`。
- 建议提交：`docs(phase4): 真机三面 difftest 双跑报告`

### G0-2 前端 Playwright 全绿

- Files: Create `frontend/playwright.config.ts`、`frontend/e2e/**`（**当前不存在；E2E 栈选型待确认**）；Modify `frontend/package.json`（新增 `test:e2e` script 与依赖）；报告归档 `docs/performance/phase4-e2e.md`
- [ ] **G0-2.1 搭 E2E 栈**：起 `cmd/joblens`（Go 目标）与 `legacy`（Python 基线）+ 真实 ES + 前端 dev/preview。
- [ ] **G0-2.2 用例覆盖**（与 Phase 3 T12.2 口径一致）：登录、作业列表、详情（含详情流）、分享、仪表盘。
- [ ] **G0-2.3 验收判据**：同一用例集对 **Python 基线与 Go 目标均全绿**（不得因后端不同而改断言）；流式详情页能渲染完整数据；长窗口场景确认前端对 `error` 帧的处理（契约 §2.5：合并后由 `truncated` done 帧变为 `detail_outbound_budget` / `detail_state_budget` error 帧）。
- [ ] **G0-2.4 归档**：报告写入 `docs/performance/phase4-e2e.md`。
- 建议提交：`test(e2e): 前端 Playwright 用例集与双后端全绿报告`

### G0-3 真机性能对照（p50 不劣化）

> 替代证据（**不可替代真机**）：T4/T5/T8 单测已锁定「每次请求的 ES 调用次数」（collector 并发 search 数不变、per tag 单次 terms 聚合、availability tags×5→1、is_monitoring tags×(5+1)→1）。

- Files: Create `docs/performance/phase4-perf.md`；可选脚本 `$TAP/scripts/phase4/bench.sh`（待确认）
- [ ] **G0-3.1 方法**：同环境 ABBA 交叉、3 轮取中位；Python 基线与 Go 目标同参数、同数据、同 ES。
- [ ] **G0-3.2 指标与验收判据**：

| 指标 | Go 目标判据（示例阈值，执行前评审确认） |
|---|---|
| `query_job` 缓存命中 p50 | Go ≤ Python p50 × 1.10 |
| `query_job` 缓存未命中 p50 | Go ≤ Python p50 × 1.10 |
| `is_recorded` p50 | Go ≤ Python p50 × 1.10 |
| `health` p50 | Go ≤ Python p50 + 5 ms |
| `job_monitor_data` raw collector 并行墙钟 | Go ≤ 串行基线；且 ES `_search` 次数不变 |
| `availability`（tags×5→1） | 请求数严格 1（每 tag 单次 terms 聚合）；墙钟 ≤ 基线 |
| `job_is_monitoring`（tags×(5+1)→1） | 请求数严格 tags×1（每 tag 单次聚合）；墙钟 ≤ 基线 |
| p99（各接口） | Go ≤ Python p99 × 1.50 |

- [ ] **G0-3.3 归档**：`docs/performance/phase4-perf.md`（含原始数据/复现命令；不达标的图或接口单独标注并给出回退项）。
- 建议提交：`docs(phase4): 真机性能对照报告（p50/墙钟/请求数）`

---

## 任务总览

| Task | 内容 | 依赖 |
|---|---|---|
| G0 | 灰度准入门槛（三项环境阻塞项补跑） | 环境（ES / 前端 E2E 栈） |
| T1 | Go 单体镜像与 CI job（新增；不改 legacy Python 镜像） | — |
| T2 | docker-compose 双栈并存编排（过渡） | T1 |
| T3 | nginx 分阶段切流（按路由/按上游；契约稳定） | T1、T2 |
| T4 | 灰度阶段 0：影子双跑对拍 | G0、T3 |
| T5 | 灰度阶段 1：小流量只读面 | T4 |
| T6 | 灰度阶段 2：全量只读面 | T5 |
| T7 | 灰度阶段 3：写面单写切换（monitor_record/job_opt/collect/…） | T6 |
| T8 | 灰度阶段 4：全量切换 + 观察窗 | T7 |
| T9 | 回滚检查单与 ≤5 分钟演练 | T3 起随时可用；T8 前完成演练 |
| T10 | 元数据收口 Phase 4 建议（启动期一致性校验） | T1（可与 G0 并行） |
| T11 | 退役准备（Phase 5 前置检查清单） | T8 |

---

## Task 1: Go 单体镜像与 CI job（新增，不动 legacy Python 镜像）

**Files:**
- Create: `$TAP/deployments/Dockerfile.joblens`（构建上下文为 `backend/`；不得覆盖 `$TAP/deployments/Dockerfile`）——**已于 2026-09-18 落地（`167bec6`，`golang:1.27-alpine` + `almalinux:9`）**；CI 镜像 job 仍待新增
- Modify: `.gitlab-ci.yml`（新增镜像 job；**job 名待确认**，建议 `build-joblens-image`；不得改动既有 `build-backend-image` / `build-frontend-image` / `trigger-deploy-pipeline` 语义）
- Test: 本地 `docker build` + 容器冒烟 `$TAP/scripts/smoke-joblens.sh`

现状依据：`$TAP/deployments/Dockerfile` 为 Go 1.25-alpine 构建期 + almalinux:9 运行期（装 `python3` 供 `ihep-condor.py` / `ihep-slurm.py` 触发脚本、`ca-certificates` 供 ES/management API HTTPS），当前构建 `./cmd/server`。

- [ ] **Step 1.1**：新增 `Dockerfile.joblens`，构建目标改为 `./cmd/joblens`；运行期依赖、`TAP_PORT=8080`、`EXPOSE 8080` 沿用。确认采集触发脚本与 `collector-registry.json` 的注入方式（**待确认**：现文件仅 COPY 二进制的部署形态在 Go 单体下是否仍成立）。
- [ ] **Step 1.2**：CI 新增镜像 job。**镜像仓库/标签策略为决策点（待确认）**：复用 `dockerhub.ihep.ac.cn/joblens-management/joblens-visualisation-backend` 但打 `go-<sha>` / `go-dev` 前缀 tag（不覆盖 `dev`，保证 Python 回滚镜像仍在），或新建仓库 `joblens-visualisation-backend-go`。**任何阶段都不得用 Go 镜像覆盖 Python 的 `:dev` / `:main` tag**，直至 Phase 5 退役。
- [ ] **Step 1.3**：容器冒烟 `bash scripts/smoke-joblens.sh`（覆盖 TAP `/health` `/ready` `/schema`、`/auth/mode`、详情流路由；退出码 0）。
- [ ] **Step 1.4**：验收：`docker build -f deployments/Dockerfile.joblens .` 成功；容器冒烟全 PASS；既有三条 CI 测试线不受影响。
- 建议提交：`ci(phase4): 新增 Go 单体镜像 Dockerfile 与构建 job（不改 legacy 镜像）`

---

## Task 2: docker-compose 双栈并存编排（过渡期）

**Files:**
- Modify: `docker-compose.yml`（新增 `joblens-backend-go` 服务；**保持** `joblens-backend` 为 Python 不变）
- Create（可选）: `docker-compose.go-gray.yml`（覆盖文件，隔离灰度编排；待确认）
- Test: `docker compose config` + 双服务起停冒烟

- [ ] **Step 2.1**：新增 `joblens-backend-go`：`build.dockerfile: backend/deployments/Dockerfile.joblens`；`TAP_PORT=8080`；按 Go 单体实际消费项筛选既有环境变量（`TAP_MANAGEMENT_API_URL`、`TAP_COLLECTOR_REGISTRY_PATH`、`DB_PATH` / `SQLITE_DB_PATH` 等）；`expose: 8080`。
- [ ] **Step 2.2**：**SQLite 卷共享与单写纪律**：Go 服务与 Python 服务挂同一 `joblens-data:/data`（Go 读 WAL 需写 `-shm`/`-wal`，**不能挂 `:ro`**，见风险清单 §4）；由**切流开关而非卷权限**保证单写（T3 只把只读路由指向 Go）。
- [ ] **Step 2.3**：验收：`docker compose config` 通过；双服务同起，Python 写、Go 读同一库；`/health` `/ready` 行为合理（`/ready` 依赖 ES，不可达 503 可接受）。
- 建议提交：`chore(phase4): compose 双栈并存编排（Go 单体与 Python 过渡并存）`

---

## Task 3: nginx 分阶段切流（按路由/按上游）

**Files:**
- Modify: `nginx/container.conf`（新增 Go 上游与只读路由 location；`BACKEND_UPSTREAM` 语义保持）
- 记录: `docs/performance/phase4-gray.md`（切流开关与回滚步骤；或独立 `docs/phase4-nginx-switch.md`，待确认）
- Test: `nginx -t` + 按路由 curl 验证上游

现状（已验证）：`nginx/container.conf` 仅定义单一 `upstream joblens_backend { server ${BACKEND_UPSTREAM}; ... }`，代理 `/joblens/*`、`/api/v2/*`、`/auth/*`；`${BACKEND_UPSTREAM}` 默认 `joblens-backend:8000`，经 `frontend/Dockerfile` 的 `NGINX_ENVSUBST_FILTER=BACKEND_UPSTREAM` 注入。`nginx/joblens.conf` 为独立部署清单（`upstream` 固定 `127.0.0.1:8000`），切流策略需两处一致。

- [ ] **Step 3.1**：新增 `upstream joblens_backend_go { server ${GO_BACKEND_UPSTREAM}; max_fails=3 fail_timeout=30s; keepalive 32; }`；`GO_BACKEND_UPSTREAM` 经模板注入（需扩展 `NGINX_ENVSUBST_FILTER`，**待确认**）。
- [ ] **Step 3.2**：**按路由切流（推荐，回滚最简）**：为只读路由新增独立 `location`（前缀/精确匹配）`proxy_pass http://joblens_backend_go;`，写路由维持 `http://joblens_backend;`。只读/写面清单（依 `docs/contracts/http-api.md`）：

| 面 | 只读（可先切 Go） | 写面（最后切） |
|---|---|---|
| 前端 | `GET /api/v2/joblens/query_job`、`query_clusters`、`user_groups`、`query_services`、`is_recorded`、`user_records`、`health`、`es_health`、`ready`；`POST /joblens/job_monitor_data`、`.../stream`、`job_is_monitoring`；`GET /dashboards*`、`/collectors`；`GET /joblens/agent-token`（GET 不写） | `POST /joblens/monitor_record`、`POST /joblens/job_opt`、`POST /joblens/share`、`POST`/`DELETE /joblens/agent-token`、`PUT`/`DELETE /dashboards/*` |
| Agent | `GET /api/v2/share/{token}`、`/stream`（GET/POST 续传为只读查询）、`/availability`、`/docs/data-intro*`、`GET /agent/{token}/guide` | `POST /agent/{token}/collect`、`POST /agent/{token}/share` |
| auth | `GET /auth/mode`、`GET /auth/me` | `GET /auth/csrf`（**轮换=UPDATE，算写**）、`POST /auth/logout`、login/callback、admin 写端点 |

> **待确认**：`GET /auth/csrf` 归类——契约 `auth-storage.md` §2 明确每次调用轮换 UPDATE，建议归写面并随 Task 7 一起切。

- [ ] **Step 3.3**：**按比例切流（可选）**：`split_clients` + 变量 `proxy_pass`（需 `resolver`；变量 `proxy_pass` 的 keepalive/超时行为需复测），仅用于「小流量只读面」早期取样；**主切流手段仍按路由**。
- [ ] **Step 3.4**：**TAP 数据面（`/data/*`、`/schema`、`/health`、`/ready`）不在本 nginx 路径内**（已验证 `nginx/container.conf` 不代理这些前缀）。其切换属**部署层**（第三方直连/LB/端口或管理栈），Phase 4 只做评估与开关记录（主计划 §9「management 栈 TAP 切单体评估」），实际替换在 Phase 5；迁移期**不得改动第三方端点的路径/语义**。
- [ ] **Step 3.5**：验收：`nginx -t` 通过；按路由 curl 断言命中上游（Go/Python 可辨识）；流式 location 保持 `proxy_buffering off`、超时 130s/180s 不变；token 路径 location 保持 `access_log off`。
- 建议提交：`ops(phase4): nginx 只读/写面按路由切流开关与回滚路径`

---

## Task 4: 灰度阶段 0 —— 影子双跑对拍

- Files: `$TAP/scripts/phase4/shadow-diff.sh`（提议，待确认）；记录 `docs/performance/phase4-gray.md`
- [ ] **Step 4.1**：Go 与 Python 同起，**用户流量全部走 Python**；Go 仅接内部对拍/探针流量。
- [ ] **Step 4.2**：用生产相似数据跑 `cmd/difftest`（G0-1 同口径）+ 定时采样；观察 Go 侧 5xx/错误码/日志脱敏。
- [ ] **Step 4.3**：**观察指标**：difftest diff（须恒 0）、Go 5xx 率、Go RSS/CPU、ES `_search` 速率与错误率、token 脱敏抽查。
- [ ] **Step 4.4**：**回退触发**：任一用例 diff≠0 / Go 5xx > 0.1% / ES 错误率较基线 +50% → 停止灰度并排查（影子阶段无用户影响，回退=停止 Go 对拍流量）。
- [ ] **Step 4.5**：验收：连续 N 天（建议 ≥2 天，待确认）diff=0 且零回退触发。
- 建议提交：`docs(phase4): 影子双跑对拍观察记录`

---

## Task 5: 灰度阶段 1 —— 小流量只读面

- [ ] **Step 5.1**：按 T3 只读路由，用按比例（5%→10%）或固定内部用户白名单把只读面导到 Go；写面恒 Python。
- [ ] **Step 5.2**：**观察指标**：错误率（HTTP 4xx/5xx 及业务分支码漂移）、p50/p99、429、流式帧完整率与 `covered_until`、difftest 抽样、日志 token 脱敏抽查、SQLite `busy`。
- [ ] **Step 5.3**：**回退触发**（示例阈值，评审确认）：Go 5xx > 1% 持续 5 分钟；或 p99 > Python×2 / p50 > Python×1.2 持续 10 分钟；或业务分支码漂移；或 token 疑似泄漏。
- [ ] **Step 5.4**：回退 = 只读路由 `proxy_pass` 切回 `joblens_backend`（`nginx -t && nginx -s reload`），详见 Task 9。
- [ ] **Step 5.5**：验收：小流量窗口内零回退触发；指标与基线一致。
- 建议提交：`docs(phase4): 小流量只读灰度记录`

---

## Task 6: 灰度阶段 2 —— 全量只读面

- [ ] **Step 6.1**：只读路由 100% 指向 Go；Python 仅处理写面。
- [ ] **Step 6.2**：**观察指标**：同 Task 5 + 长窗口详情流（6h 宽图）、并发 4/429、RSS 上界；重点核对 `detail_outbound_budget` / `detail_state_budget` error 帧行为（与前端确认）。
- [ ] **Step 6.3**：**回退触发**：同 Task 5；另加「长窗口详情流异常率 > 0.5%」或「ES 连接池耗尽/排队」。
- [ ] **Step 6.4**：验收：全量只读窗口内写面零接触、只读面稳定；difftest 抽样 diff=0。
- 建议提交：`docs(phase4): 全量只读灰度记录`

---

## Task 7: 灰度阶段 3 —— 写面单写切换

> **关键约束**：SQLite 灰度期单写（`docs/contracts/auth-storage.md` §4）。写面**不能**在 Go/Python 间部分分流；切换必须是**原子的单写方迁移**：先停止 Python 写入（进程保留作热回退）→ WAL checkpoint → 一次性把写路由切到 Go。

- [ ] **Step 7.1**：切换前：停 Python 写后执行 `PRAGMA wal_checkpoint(TRUNCATE)`，确认 WAL 收敛；记录关键表行数（见 Task 9 核对表）。
- [ ] **Step 7.2**：把写路由一次性切到 Go（依 T3 表，**`GET /auth/csrf` 归类待确认**）：前端 `POST /joblens/monitor_record`、`job_opt`、`POST /joblens/share`、`POST`/`DELETE /joblens/agent-token`、`PUT`/`DELETE /dashboards/*`、`GET /auth/csrf`、`POST /auth/logout`、login/callback、admin 写端点；Agent `POST /agent/{token}/collect`、`POST /agent/{token}/share`。
- [ ] **Step 7.3**：Python 进程保持存活但不接写流量（热回退），Go 成为唯一写方。
- [ ] **Step 7.4**：**观察指标**：写幂等（`monitor_record` created=false 语义）、`agent_tokens` / `share_tokens` 生命周期（轮换/撤销/touch）、SQLite `busy`/`locked`、写成功与失败计数、`user_groups` canonical JSON 一致性（跨语言）。
- [ ] **Step 7.5**：**回退触发**：任一写路径失败率 > 0.5%；或 `SQLite busy` 率 > 0.1%；或数据一致性核对失败（记录缺失/重复/字段漂移）；或 token 有效性问题。回退 = 先把写路由切回 Python 再校验（Task 9）。
- [ ] **Step 7.6**：验收：写面切换后零回退触发；跨语言 SQLite 互操作核对通过（契约 §4）。
- 建议提交：`docs(phase4): 写面单写切换记录`

---

## Task 8: 灰度阶段 4 —— 全量切换 + 观察窗

- [ ] **Step 8.1**：前端面 + Agent 面 + TAP 数据面（部署层）全部切到 `cmd/joblens`；Python 转热备。
- [ ] **Step 8.2**：dev 全量 Go 观察 ≥1 周（主计划 §9）；指标对比：p50/p95、错误率、429、RSS、流字节/帧、ES 往返数、SQLite busy。
- [ ] **Step 8.3**：TAP 数据面第三方回归（`/data/*`、`/schema`）：响应形状与查询语义不变（difftest 冻结面）。
- [ ] **Step 8.4**：评估 management 栈 TAP 切单体（是否把 `cmd/server` 的调用方改指 `cmd/joblens`），记录决策（**实际替换在 Phase 5**）。
- [ ] **Step 8.5**：验收：观察窗内零回退；性能报告归档；退役前置清单（Task 11）满足。
- 建议提交：`docs(phase4): 全量切换与观察窗报告`

---

## Task 9: 回滚检查单与 ≤5 分钟演练

**Files:** 回滚手册 `docs/runbooks/phase4-rollback.md`（提议，目录待确认；或并入 `docs/performance/phase4-gray.md`）；回滚脚本 `$TAP/scripts/phase4/rollback.sh`（提议）

### 9.1 回滚触发条件（示例阈值，执行前评审确认）

| 类别 | 触发条件 |
|---|---|
| 错误率 | Go 5xx > 1% 持续 5 分钟；或较基线放大 5× |
| 时延 | p99 > Python×2 或 p50 > Python×1.2 持续 10 分钟 |
| 对拍 | difftest 任一样例 diff≠0 |
| 安全 | 日志出现未脱敏 token 路径/值（`***` 缺失） |
| 存储 | `SQLite busy`/`locked` > 0.1%；或跨语言读写核对失败 |
| 上游 | ES 错误率/429 较基线 +50% |
| 数据 | 写面记录缺失/重复/字段漂移；token 轮换/撤销异常 |

### 9.2 回滚动作序列（自 T3 起随时可用）

- [ ] **R1 冻结变更**：停止一切发布/配置变更，锁定现场（保存 nginx、CI pipeline、Go/Python 镜像 tag、日志）。
- [ ] **R2 写面先回退**（若已切 Task 7）：写路由切回 Python；Go 停止写入（drain ≥30s 等待在途写完成）；确认 Go 无未完成写入。
- [ ] **R3 只读面回退**：只读路由 `proxy_pass` 切回 `joblens_backend`；`nginx -t && nginx -s reload`；若用按比例分流，则关闭 Go 比例（置 `0%`）。
- [ ] **R4 镜像 tag 恢复**：部署项目回滚到上一个成功 pipeline；或显式把 `VIZ_BACKEND_IMAGE` 指回 Python 镜像 tag（**注意**：当前 `build-backend-image` 仍出 Python 镜像，见 `.gitlab-ci.yml`；Go 镜像用独立 tag，确保 Python tag 从未被覆盖）。
- [ ] **R5 SQLite 一致性检查**（Python 恢复写后）：`PRAGMA wal_checkpoint(TRUNCATE)` → `PRAGMA integrity_check` → 关键表计数与切换前基线比对：

| 表 | 核对 |
|---|---|
| `job_monitor_records` | 记录数、最新 `created_at`、`owner/jobId/cluster_name` 唯一性 |
| `share_tokens` | token 数、`revoked`/`expires_at`、`access_count`/`last_accessed_at` |
| `agent_tokens` | 每用户单行、`token` 唯一、轮换后旧 token 失效 |
| `joblens_sessions` / `login_states` / `oidc_states` | 行数、`expires_at` 懒过期行为 |

- [ ] **R6 缓存失效**：Go/Python 进程内缓存（`query_job` LRU/`VisibilityCache`、relay TTL、单一 cluster 元数据）随进程重启失效；nginx `proxy_cache off` 无需清理；前端静态资源 hash 无需清理。
- [ ] **R7 验证**：Python 基线 difftest 自检；前端 Playwright 冒烟；写面幂等（重复 `monitor_record`）；token 错误码 404/410/429。
- [ ] **R8 复盘归档**：时间线、根因、数据核对结论写入 `docs/performance/phase4-gray.md`；更新本检查单。

### 9.3 数据一致性口径（回滚后）

- **ES 只读**：Go 单体不写入 ES（采集由 agent/collector 侧完成，不经 service）；回滚不涉及 ES 数据修复。
- **SQLite 写入面**：已核验的 `internal/store` 写方法包括 `records.go` `AddRecord`（`monitor_record`）、`tokens.go` `UpsertAgentToken`/`TouchAgentToken`/`RevokeAgentToken`（agent token）、`tokens.go` `CreateShareToken`/`TouchShareToken`（share token）、`dashboards.go` `UpsertDashboard`/`DeleteDashboard`、`sessions.go` `CreateSession`/`DeleteSession`/`CreateLoginState`/`CreateOIDCState`、`users.go` `UpsertUser`/`CreateAccessCode`/`RevokeAccessCode`。因此回滚核对**不得只核对 `monitor_record` 与 `agent token` 两张表**，须覆盖上述全部业务表与 auth 表（`docs/contracts/auth-storage.md` §3）。
- 切换单写方前必须停 Python 写入并检查 WAL checkpoint（契约 §4）；生产是否已有 Python 多实例部署**未验证**，切换前需确认。

### 9.4 演练验收

- [ ] 在 dev 环境完整演练一次「触发 → 回退 → 验证通过」，**从触发到验证通过 ≤5 分钟**（主计划 §9）；记录实际用时。
- 建议提交：`docs(phase4): 回滚检查单、数据一致性核对与演练记录`

---

## Task 10: 元数据收口 Phase 4 建议 —— 启动期一致性校验

**依据**：`$TAP/internal/viz/jobs/service.go` 头注（Phase 3 T2 决策：本阶段不合并），建议「启动期 `registry 采集器名 ⊆ collectors.Registry` 一致性校验」。

**Files:**
- Create: `$TAP/internal/collectors/registry_check.go`、`$TAP/internal/collectors/registry_check_test.go`（提议路径，待确认）
- Modify: `$TAP/cmd/joblens/main.go`（装配期调用；失败即拒绝启动，与既有启动校验风格一致）

- [ ] **Step 10.1**：实现校验：加载 `collector-registry.json`（`TAP_COLLECTOR_REGISTRY_PATH`）得到的采集器名集合，必须 ⊆ Go 内嵌 `collectors.Registry`（Transform 插件）名集合；缺失项聚合报错。
- [ ] **Step 10.2**：方向与行为（**待确认**）：`⊆` 缺失 → 启动失败（fail fast）；Go 侧多余插件 → 仅告警（不阻断）。
- [ ] **Step 10.3**：单测：正常集合通过；缺一个采集器 → 报错并列出名字；空 registry → 行为与 legacy 回退一致。
- [ ] **Step 10.4**：验收：`go test -race ./internal/collectors ./cmd/joblens` 全绿；装配测试覆盖启动失败路径。
- 建议提交：`feat(collectors): 启动期 registry 采集器名 ⊆ collectors.Registry 一致性校验`

---

## Task 11: 退役准备（指向 Phase 5，本阶段只做前置清单与检查）

> Phase 5（主计划 §10）删除 `cmd/tap`、`legacy/backend/`、过渡开关。Phase 4 只**准备**：清点引用、确定转档策略、确保 Go 已接管。**本 Task 不执行删除。**

- [ ] **Step 11.1**：CI `test-python` 转档策略：`legacy/` 退役后从 `.gitlab-ci.yml` 移除 `test-python`；或提前将其从「基线门禁」降为「历史基线」（**待确认**）。当前 `test-python` 在 `legacy/` 下跑 pytest（`.gitlab-ci.yml` 第 27–33 行）。
- [ ] **Step 11.2**：legacy 引用清理清单（Phase 5 执行，本阶段只清点）：`build-backend-image`（`-f legacy/backend/Dockerfile`）、`docker-compose.yml`（`dockerfile: legacy/backend/Dockerfile`）、README（Python 镜像/命令）、`backend/AGENTS.md`、`backend/deployments/*`、difftest 基线脚本。逐项确认 Go 接管路径。
- [ ] **Step 11.3**：`cmd/tap` / `cmd/server` 退役：确认 `cmd/joblens` 已接管 TAP 数据面（Task 8），且第三方无独立调用 `cmd/server` 的残留（**管理栈拓扑待确认**）。
- [ ] **Step 11.4**：文档更新清单：README（后端镜像来源、构建命令）、`backend/AGENTS.md`（入口/CI）、`docker-compose.yml`、`nginx/`、`docs/contracts/`（如白名单有变更）。
- [ ] **Step 11.5**：验收：退役前置清单全部满足且记录归档；不存在「删 legacy 后无 Go 替代」的引用。
- 建议提交：`docs(phase4): legacy/cmd 退役前置清单与 Phase 5 交接`

---

## 风险清单（Phase 4 专项）

| # | 风险 | 等级 | 对策 |
|---|---|---|---|
| 1 | envelope/错误码漂移（三种错误形状并存：err 形态 / 旧 `{status,msg,data}` / HTTPException `{detail}` / relay 平铺 `{error}`） | 高 | G0-1 三面 difftest diff=0 为门禁；不得统一错误形状 |
| 2 | pydantic 422 列表形状折叠为字符串（FastAPI 校验错误体 vs Go 校验） | 中 | 真机对拍逐字段复核（0.2 遗留）；前端 adapter 依赖错误体形状 |
| 3 | token 脱敏失效（`/api/v2/agent/`、`/api/v2/share/` 路径段/查询/响应） | 高 | T1 中间件测试 + 灰度日志抽查；nginx 对应 location `access_log off` |
| 4 | SQLite 并发写（双进程同库；Go 读 WAL 需写 `-shm`，不能 `:ro`） | 高 | 灰度期单写纪律（Go 只读）；写面原子切换 + `wal_checkpoint(TRUNCATE)`；`busy_timeout` 10s + WAL |
| 5 | ES 连接池行为变化（合并为单池；并发分页/预取放大 ES 并发） | 中 | G0-3 请求数/墙钟对照；灰度观察 ES 错误率/429；`InsecureSkipVerify` 现状沿用 |
| 6 | Grafana 适配默认关的验证盲区（`JOBLENS_GRAFANA_ENABLED` 默认关，生产若不开则从未验证） | 中 | 若启用需独立验收（`/grafana/`、`/query`、`/search`）；默认关时断言不影响原始 TAP 端点 |
| 7 | `VizConfig` 缺 `scalar_source`/`lookback`/`detail_records`/`total_timeout`（T6 暂读同名 env） | 中 | Phase 4 决定补齐进 `VizConfig`；否则配置面不可观测、回滚易漏 |
| 8 | `job_visible_to_user` 403 接缝真机未验 | 中 | G0-1 difftest 覆盖 + 灰度只读面观察 403 分支码 |
| 9 | 长窗口超预算行为变化（`truncated` done 帧 → `detail_outbound_budget`/`detail_state_budget` error 帧） | 中 | G0-2 Playwright 验证前端 error 帧处理；契约 `stream-v2.md` §2.5 |
| 10 | nginx 切流误伤（流式 location 超时/缓冲、变量 `proxy_pass` keepalive 行为） | 中 | 按路由切流为主；`nginx -t` + 流式 curl 回归；保留原 location 备份 |
| 11 | 元数据一致性校验 fail-fast 阻断启动（registry 历史脏数据） | 低 | 先在 dev/预发跑校验；缺失项列为发布前置修复 |
| 12 | 生产 SQLite 多实例（未验证）与单写切换冲突 | 高 | 切换前确认部署拓扑（契约 §4「未验证」）；必要时先收敛为单写实例 |

---

## 自检清单（Phase 4 收尾逐项打勾）

- [ ] G0-1 真机三面 difftest 双跑归一化 diff=0，报告归档
- [ ] G0-2 前端 Playwright（登录/列表/详情/分享/仪表盘）对 Go 与 Python 均全绿
- [ ] G0-3 真机性能：`query_job`（命中/未命中）、`is_recorded`、`health` p50 不劣化；`job_monitor_data` raw collector 并行墙钟达标；availability tags×5→1 与 job_is_monitoring tags×(5+1)→1 请求数/墙钟达标
- [ ] Go 单体镜像已产出且**未覆盖** legacy Python 镜像 tag；`docker-compose.yml` 双栈可并存
- [ ] nginx 切流按路由可独立回退；`/data/*`、`/schema` 第三方契约未被改动（部署层切换仅评估记录）
- [ ] 灰度四阶段逐阶段有观察指标与回退触发记录；写面为原子单写切换且切换前已 checkpoint
- [ ] 回滚检查单完整（触发阈值/动作序列/数据核对/缓存失效/验证），dev 演练 ≤5 分钟且记录实际用时
- [ ] 回滚后数据一致性核对覆盖 `monitor_record`、`agent_tokens`、`share_tokens`、dashboards、auth 会话/state 表（不止两张表）
- [ ] 启动期 `registry 采集器名 ⊆ collectors.Registry` 校验落地，单测覆盖失败路径
- [ ] 退役前置清单完成（CI/引用/文档/`cmd/server` 拓扑），无「删 legacy 后无 Go 替代」项
- [ ] 风险清单 12 项逐项有对策或已闭环；token 脱敏抽查留证
- [ ] 所有未完成/未验证事项在本文档显式标记「待确认/阻塞」，未声称已完成

---

> **本计划文件提交建议**：`docs(phase4): Phase 4 灰度、回滚检查单与退役准备执行计划`
