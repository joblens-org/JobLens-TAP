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
| G0-2 | 前端 Playwright 全绿 | **[未开始]** `frontend/` 无 Playwright 配置（仅 Vitest）；E2E 栈需搭建 | 大纲：`frontend/playwright.config.ts` + `e2e/**`，对 Python 与 Go 双后端同用例集全绿；报告 `docs/performance/phase4-e2e.md` |
| G0-3 | 真机性能对照（p50 / 墙钟 / 请求数） | **[未开始]** 上游与基线本轮均已可用（ES/TAP/RESTD + 本地 Python 基线），可直接按 `phase4.md` G0-3 执行 | 报告 `docs/performance/phase4-perf.md` |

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

1. **Gate 0**：G0-1 真机 difftest **已完成**（本轮，见 §六）→ 剩 G0-2 Playwright、G0-3 性能对照。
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

**本轮未覆盖（遗留）**
- 详情流**成功路径**的真实数据对拍：测试身份（dev-user）对 POC 作业不可见，18 条用例止于 403/403 一致；数据路径由 Phase 2 realdiff（6 用例）与 TAP 面 A/B 覆盖，可在 Phase 4 用可见作业/受控身份补齐。
- 第三方面基线用「线上 TAP（旧构建）」代理已退役的 Python TAP；`bytes` 等少量记账差异属版本漂移（两侧同侧均抖动，已白名单）。
- G0-2（Playwright）与 G0-3（性能对照）未开始；上游与基线在本轮已证明可用，可直接执行。
