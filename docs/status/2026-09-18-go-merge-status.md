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
cd backend && go test -race -short ./...        # 22 包全 ok
cd backend && gofmt -l .                        # 无输出
git diff --name-only b8a81de..HEAD -- frontend/ legacy/   # 空（零改动）
```

---

## 三、未完成工作

### A. 环境阻塞 —— Gate 0（灰度准入前置，缺一不可）

| 编号 | 事项 | 缺什么（已验证） | 解除条件 | 命令 / 产出 |
|---|---|---|---|---|
| G0-1 | 真机 difftest 三面双跑，归一化 diff=0 | ES 可达：`192.168.82.26:9200` / `omat4htc:9200` / `192.168.83.20:9200` 均 HTTP 000（仅 `http://192.168.83.20/tap` 通） | 任一 ES 端点放通 + Python 基线与 Go 目标同连 | `go run ./cmd/difftest -cases tools/difftest/cases.json -baseline <py:8000> -target <go:8080> -out /tmp/phase4/difftest.json -token … -job … -cluster …`；报告 `docs/performance/phase4-difftest.md` |
| G0-2 | 前端 Playwright 全绿（登录/列表/详情/分享/仪表盘） | ES + 前端 E2E 栈；`frontend/` **无 Playwright 配置**（实测 `package.json` 无依赖，仅 Vitest） | 搭建 E2E 栈（`frontend/playwright.config.ts` + `e2e/**`）并起双后端 | 报告 `docs/performance/phase4-e2e.md` |
| G0-3 | 真机性能对照（p50 不劣化 / 墙钟 / 请求数） | 同上（需真实 ES 且需 Python 基线双跑） | 同 G0-1 | `query_job`（命中/未命中）、`is_recorded`、`health` p50；`job_monitor_data` raw 墙钟；availability tags×5→1、is_monitoring tags×(5+1)→1 请求数与墙钟；报告 `docs/performance/phase4-perf.md` |

**现有替代证据（不可替代真机）**：T4/T5/T8 单测已锁定每次请求的 ES 调用次数（collector 并发 search 数不变、per tag 单次 terms 聚合）。

### B. 代码 / 配置债务（非阻塞，Phase 4 需复核或收敛）

| # | 事项 | 现状 | 处理时机 |
|---|---|---|---|
| 1 | pydantic 422 列表形状折叠为字符串 | T6 已对齐错误体三形状；未逐字段复刻 | G0-1 真机对拍复核 |
| 2 | `job_visible_to_user` 403 | 接缝已落地（`internal/vizapi/jobs.go`、`streaming.go`、`internal/viz/jobs/service.go`），单测覆盖 | G0-1 真机覆盖 + 灰度观察 |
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

1. **Gate 0**：G0-1 真机 difftest → G0-2 Playwright → G0-3 性能对照；三项归档证据。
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
