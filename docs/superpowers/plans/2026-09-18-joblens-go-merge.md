# JobLens 后端 Go 重写与 JobLens-TAP 合并 · 总体方案 v3

> **For agentic workers:** 执行任一 Phase 时使用 `superpowers:subagent-driven-development` 或 `superpowers:executing-plans`，步骤用 `- [ ]` 跟踪。
> 本文档是**架构蓝图 + 契约冻结清单 + 分阶段路线图**；每 Phase 执行前展开为细粒度 TDD 计划。

**变更记录**
- v1：全量合并方案（前端并入、双 cmd）。
- v2：只合并后端、单体服务、新增存储抽象。
- **v3：取消存储抽象（全部直连 ES）；重心转为「消除两跳后的请求路径合并与优化」——本文档将其列为整合的最大收益点（第 2 节）。**
- v3.1（review 修订）：增补 `/share/{token}/availability` 与 `monitoring_time`（duration）两条路径合并；修正默认配置（`scalar_source=raw`）与 5 collector 口径；新增共享 PIT 粒度/routing 决策点（PIT 粒度方案 A/B）；预算语义变化显式化；性能目标按图拆解、6h 降档为分档目标（§2.1/§2.2/§2.5/§7/§11/§12）。
- **v3.2（仓库结构修订，2026-09-18）**：**D1/D2 修订**——底座由「JobLens-TAP 后端仓 + joblens_front 前端仓」改为 **JobLensSpectra monorepo**（`backend/` Go 单体 + `frontend/` Vue3 + `legacy/` Python 过渡快照），前端已并入（提交 `24e8abb`，含工作区改动）；module path 保留 `github.com/joblens/tap` 不变，**Go 代码位于 `backend/`**（`$TAP=/home/nowzycc/code/JobLensSpectra/backend`，Go 命令均在 `backend/` 下执行）；计划 home 迁入本仓 `docs/superpowers/plans/`（POC 结论在 `docs/performance/`）；**前端测试栈收编**（Phase 2/3 的前端验证改用本仓 `frontend/`，不再跨仓）。
- **v3.2.1（分支与资产收口，2026-09-18）**：`with-deploy`/`without-deploy`（tap-origin 独立历史线）与 `main` 无共同祖先，采用**内容移植**（非跨历史 merge）：部署套件 `backend/deployments/{docker-compose.yml,ihep-condor.py,ihep-slurm.py,collector-registry.json}`、`backend/AGENTS.md`、`backend/doc/{design.md,implementation_checklist.md}` 已迁入；其余分支（`feat/go-merge-phase0/phase1`、`feat/query-resource-guard-and-streaming`）变更全部已包含于 `main`。**工作流：后续修改直接在 `main` 分支进行（不再开 feature 分支）。**

**Goal:** 用 Go 重写 joblens_front 后端并与 JobLens-TAP 合并为**单仓、单体服务**；viz 与 TAP 同进程后，把原先「viz→TAP→ES」的两跳调用链重构为「单体→ES」，合并重复查询路径、消除 NDJSON 编解码与双层预算/游标，对外契约（前端面 + Agent 面）保持不变。

**Architecture:** 单 Go module / 单 cmd；路由分三组（TAP 数据面、前端面、Agent 面）；`viz`/`detail` 直接调用 TAP `service`/`repository`（ES 直连，无抽象层）；detail 管线消费 `service` 的进程内流。

**Tech Stack:** Go 1.25 / Gin v1.11 / go-elasticsearch v8 / modernc.org/sqlite / golang-jwt + x/crypto / iter.Seq2 / errgroup。

---

## 0. 范围与决策点

| # | 决策 | 结论/推荐 | 备注 |
|---|---|---|---|
| D1 | 底座仓库 | **JobLensSpectra monorepo**（`backend/` + `frontend/` + `legacy/`；module path 保留 `github.com/joblens/tap`） | v3.2 修订：原「JobLens-TAP 仓库」方案作废；「TAP 若独立发版则新建 monorepo」的备选路径已采纳 |
| D2 | 前端 | **并入** `frontend/`（自 `joblens_front` 移植，含工作区改动；提交 `24e8abb`） | v3.2 修订：原「不并入」作废（原方案为两仓靠契约文档 + fixtures 复制解耦） |
| D3 | 目标进程 | **单体服务** `cmd/joblens`；`cmd/tap` 过渡期保留对拍，Phase 5 删除 | |
| D4 | 存储抽象 | **不做**。全部直接使用 ES（`repository`/`query.go` 保持原位） | 未来其他存储后端使用模式未定，先不预留接口；届时按实际模式设计 |
| D5 | 收益优先级 | **路径合并与优化优先于语言移植**（第 2 节）；detail 管线是最大单项 | 先做 POC 验证收益 |
| D6 | 灰度期 SQLite | Python 单写 / Go 只读；dev 整栈先切 | 见第 9 节 |

---

## 1. 目标架构

### 1.1 仓库与部署边界

```
JobLensSpectra/（统一 monorepo）
├── backend/                    # Go 后端（module path github.com/joblens/tap）
│   ├── cmd/joblens/main.go     # 【唯一生产二进制】单体装配：TAP 面 + 前端面 + Agent 面
│   ├── cmd/tap/main.go         # 【过渡】原 TAP 装配（对拍/回滚），Phase 5 删除
│   ├── cmd/difftest/main.go    # 双跑对拍
│   ├── internal/               # 见 1.3（不新增 storage 层）
│   ├── tests/ tools/           # Go 集成测试 + fixtures、difftest/POC 工具
│   ├── deployments/ scripts/   # TAP 镜像与运维/POC 脚本
│   └── doc/                    # TAP API 文档（对外契约）
├── legacy/backend/             # Python 后端快照（对拍参考），Phase 5 删除
├── frontend/ + nginx/          # 前端（Vue3 + Vite + Vitest）与容器配置
└── docs/contracts/             # 契约冻结（本仓）
```

### 1.2 单体服务与路由分组

| 组 | 路由 | 认证 | 消费者 |
|---|---|---|---|
| TAP 数据面 | `/health` `/ready` `/data/*` `/schema` `/skill` `/collect*` | 无（内网） | 外部 Agent、管理栈、**Grafana/第三方** |
| 前端面 | `/api/v2/joblens/*`、`/api/v2/*`、`/auth/*` | session + CSRF | 可视化前端 |
| Agent 面 | `/api/v2/agent/{token}/*`、`/api/v2/share/{token}/*`、`/api/v2/docs/data-intro*` | URL token（无 cookie） | 用户 Agent / 外部 AI |
| 第三方接入面 | TAP 数据面的 timeseries 子集（`/data/timeseries`、`/data/timeseries/stream`、`/data/raw`、`/schema`） | 内网/前置网关 | Grafana、外部监控系统 |

- Agent 面是外部契约，冻结优先级与前端面相同；日志对 URL token 段脱敏 `***`。
- **第三方接入面必须保留**：TAP 现有 timeseries/stream 接口即使字段覆盖不完整也不得删除或改语义（详见 §3.1）。

### 1.3 目录结构

```
internal/
├── config/ cluster/ model/           # TAP 现有 + VizConfig、YAML mappings、逻辑 alias
├── repository/                       # ES 客户端/PIT（原位，不做抽象）
├── service/                          # TAP 语义：查询编排、多集群归并、预算、流控
│   ├── query.go                      # 保留 ES DSL 构建（viz 也直接复用）
│   └── stream*.go                    # 新增进程内流接口（见 2.3）
├── handler/ middleware/              # TAP 面 handlers（原样）
├── auth/ store/ scheduler/ collectors/   # viz 基础层
├── detail/                           # v2 详情管线 + 路径合并编排（第 2 节）
├── viz/                              # jobs/monitor/share/usergroups
└── vizapi/                           # 前端面 + Agent 面 handlers + envelope
```

依赖方向：

```
cmd/joblens → vizapi/handler → {viz, detail, service, auth, store, scheduler}
viz/detail    → service → repository(ES)        # 直连，无中间抽象
handler/vizapi→ service（进程内，不经 HTTP）
```

---

## 2. 两跳消除与路径合并优化（核心收益）

### 2.1 现状：每个前端请求的真实调用链

**A. 详情流** `POST /joblens/job_monitor_data/stream`（`detail_aggregation.py` → `detail_collectors.py`）

```
selected_detail_stream
 └─ for cluster in split(",")          # 【串行】cluster tag 逐个来
     └─ detail_stream
         └─ collector_messages          # 分支并发 ≤ branch_concurrency(3)
             ├─ raw 分支   → TAP GET /data/raw/stream            # 每 collector 一次
             └─ 聚合分支   → TAP GET /data/timeseries/stream ×2  # agg=min + agg=max 两次
                                                            # 【仅 scalar_source=timeseries 时】
```

- 每分支一次 HTTP 流；TAP 侧逐条 `marshal`（预算统计）+ viz 侧逐行 `parse_messages`/`model_validate_json`
- **默认配置 `scalar_source=raw`（`tap/stream_config.py:38`）**：可聚合图也走 raw 分支；2 tag、3 个有图分支时 TAP 流请求为 2×3=6。聚合双查（2×(3+3×2)=18）仅在显式开启 `JOBLENS_STREAM_SCALAR_SOURCE=timeseries` 时出现
- 聚合分支每次发 **两个** timeseries 流（min/max 双查），Python 端合成
- 分支规划已做同 collector 字段并集合并（P1.5），但**跨分支/跨 tag/跨查询形态无法合并**

**B. 单次监控数据** `POST /joblens/job_monitor_data`（`monitor_service.py`）
- 三路径分派：`sections+interval → timeseries`、`sections → raw`、默认 `raw`
- `tap_query_raw_by_cluster`：多 tag 合成一次 TAP 调用（TAP 内并行），但 **collector 维度串行 `for collector`**（TAP 只接受单 collector）；`selected_collectors(None)` 为**全部 5 个 collector**（cpumem/net/gpu/new_io_usage/fs_metadata），即现状最多 **5 次 HTTP**（"3"是"有数据分支"口径）
- **timeseries 路径相反**：`tap_query_timeseries_by_cluster` 是**逐 tag 串行 HTTP**（`tap/router.py:83-99`），同样需要合并
- 双层 cursor：外层 viz `RawCollectorCursor`（scope 校验）包内层 TAP cursor（`tc`）
- delta `since` 过滤在 Python 端做（`filter_monitor_data_by_since`）

**C. `job_is_monitoring`**（`api/joblens.py:528`）
- `tap_check_job_by_cluster`：**per tag × per collector** 串行 `tap_query_raw(size=1, full_range=true, fields=data.job_id)` 做存在性检查，再 **per tag** 调 `/data/check-job`（`tap/monitoring_time.py`）算 `duration_sec`；**不读 SQLite**
- 2 tag 场景约 2×(5+1)=12 次 HTTP，是"轻接口"里的重路径

**D. `job_opt`**（`api/joblens.py:249`）
- `tap_check_job_by_cluster`（幂等预检，同 C 的重路径）→ `tap_trigger_collect`（TAP 内脚本 + registry + agent 重试）

**E. share 车道**（`share/relay.py`、`api/stream_availability.py`）
- `/share/{token}` 全量中转：**页循环**（PAGE_CAP）逐页 HTTP → 内存聚合
- `/share/{token}/stream`：转发 TAP 流（Python 转发时再编解码一轮）
- `/share/{token}/availability`：**逐 cluster tag × 逐 collector 串行** `/data/raw`（size=1, full_range）；Agent 文档要求每 10s 轮询、最长 5 分钟等待采集（`share/intro.py`），请求量 = tags×5

**F. 通用**
- viz 与 TAP 各有一套集群元数据拉取/缓存（都访问管理 API `/api/clusters/scheme`）、两套 tag 解析、两套 ES 连接池、两套超时/错误码/游标/预算

### 2.2 合并点清单（按收益排序）

#### ① 详情流：分支查询进程内化 + 共享 PIT（最大单项）

| # | 现状 | 合并后 | 预期收益 |
|---|---|---|---|
| 1 | 每分支一次 `StreamClient.messages` HTTP，TAP marshal + viz 逐行解析 | 进程内 `service.StreamRawInProc`，`Record` 结构体直传 | 去掉宽文档 marshal 23% + viz 解析开销（性能文档热点之一） |
| 2 | 每分支独立 PIT open/close（含分页往返） | **按 cluster_name（或 tag，见 2.3 决策）共享 PIT**，同快照多路 `search_after` | PIT 往返 N→1；快照一致性（消除同 PIT 内分支时间漂移） |
| 3 | 聚合 min/max **两次** timeseries 流（仅 `scalar_source=timeseries`；被否决为默认） | 一次 ES 查询：同一 `date_histogram` 下挂 min+max 两个子聚合 | 往返减半、桶计算共享；重估长窗口（6h）聚合下推（2.4 前置条件） |
| 4 | 多 cluster tag **串行** | 并行拉取、按 tag 顺序释放帧（或验证前端可接受交错后全并行） | 2 tag 场景总时长显著下降 |
| 5 | 参数以字符串 map 拼装（`fields="data.a,data.b"`、URL 编码） | Go struct 直传（`BranchPlan` 等价物） | 消除拼接/解析错误面与开销 |
| 6 | 双层预算/准入（viz Admission/lease + TAP StreamMax*）+ 双层游标 | 单层：detail 语义预算 + 页/字节上限；游标只保留对外 HMAC 一层 | 少一套记账与 TAP cursor 封装 |
| 7 | TAP 侧 meta/records/done 信封 + viz 解析后再组帧 | 管线内部直接消费记录，仅对外发前端帧 | 去掉中间信封的序列化/反序列化 |

调用数量化（全 tab 2h，2 tag、3 个有图分支）：

| | 默认（`scalar_source=raw`） | 开启 timeseries 后端 | 合并后 |
|---|---|---|---|
| TAP 流 HTTP 请求 | 2 × 3 = **6** | 2 × (3 + 3×2) = **18** | **0**（1 次进程内调用） |
| PIT 建立/关闭 | 每分支独立（6 次建立） | 每分支独立（18 次建立） | **1~2**（粒度见 2.3 决策点） |
| 编解码轮次 | ES→TAP marshal→viz parse→viz marshal（前端帧） | 同左 | ES→Go struct→前端帧（单次 encode） |

#### ② 单次监控数据 `job_monitor_data`

- 三路径统一为一个 Go 编排函数；raw/sections/timeseries 都是同一 ES 客户端上的查询
- collector 串行 → **同 tag 多 collector 并行**（`errgroup`），或进一步合并为一次多索引查询（同窗口）
- **timeseries 路径同样合并**：现状逐 tag 串行 HTTP（`tap/router.py:83-99`）→ 一次进程内查询（多 tag 结果归并）
- delta `since` 过滤下推为 ES range filter（省 Python 全量过滤）；下推后不再保留 Python 侧过滤（difftest 锁定等价）
- 双层 cursor → 单层（对外响应字段不变，difftest 锁定）
- 量化：默认 5 collector × 2 tag 现状最多 **5 次** TAP HTTP（每次 TAP 内并行 2 tag；"3"为有数据分支口径），合并后 1 次进程内并行编排

#### ③ `job_is_monitoring` / `monitoring_time`

- check 从 **per tag × per collector** 串行 HTTP 合并为**单次 ES 聚合**（terms on collector：count + min/max `@timestamp`），多 tag 并行；`new_io_ready` 判定不变
- `duration_sec`（`tap/monitoring_time.py`）由同一聚合结果的 `exists/time` 进程内计算，不再有 per tag `/data/check-job` 跳
- 量化：2 tag 现状约 12 次 HTTP → 1 次进程内编排（多 tag 并发聚合）

#### ④ `job_opt`

- check + collect 进程内直连（去掉 1 跳 HTTP）；耗时主体在 agent/脚本，收益小但链路与错误处理简化

#### ⑤ share 车道

- relay 页循环 → **单次 PIT 流式消费**（内存有界，批次仅内部概念），去掉每页 NDJSON 往返；保留 `full_range` 时间范围发现语义
- share stream → 直出（无 Python 解析/再编码）
- **availability → 单次 ES 聚合**（terms on collector，count），去掉 tags×5 次 `/data/raw` 串行；Agent 轮询文档与错误码（404/410/403/429/502）不变

#### ⑥ 通用合并

| 项 | 现状 | 合并后 |
|---|---|---|
| 集群元数据 | viz resolver + TAP manager 各拉一次管理 API | 逐步收敛为一套 `cluster.Manager`（Phase 1 落 mappings/tag；Phase 3 T2 做合并收口，不合并需记录理由） |
| tag 解析 | `resolve_tags`（viz）与 TAP 内各一套 | 一套 |
| collector 元数据 | Go 内嵌 FIELDS（viz）与 `collector-registry.json`（TAP） | 统一以 registry 为源（Phase 3 T2/T3 收口，评估后记录） |
| ES 连接池 | 两服务各一套（同 ES 双倍连接） | 一套 |
| 超时/取消 | viz timeout + HTTP client timeout + TAP timeout 叠加 | 一个 context deadline |
| 错误码 | TAP `QueryError` + viz HTTPException 两套映射 | 一套，对外形状不变 |
| 日志 | 两段链路（trace 断点） | 单段链路 + request_id 贯穿 |

### 2.3 进程内流接口（替代 HTTP 的关键改造）

保持 TAP handler 行为不变，为 viz 增加进程内入口：

```go
// internal/service/stream_inproc.go
// StreamRawInProc 与 StreamRaw 同语义，供进程内消费者使用：
// 不做消息级 marshal/HTTP 写出，直接以回调交付记录批次。
func (s *StreamService) StreamRawInProc(
    ctx context.Context, req *model.RawStreamRequest, clusterIDs []string,
    emit func(batch []repository.Record) error,
) (*model.StreamDone, error)
```

```go
// internal/detail/upstream.go
type RecordStream interface {
    // 同 cluster 多分支共享 PIT/页预算；按分支交付，调用方负责图级扇出。
    Messages(ctx context.Context, branches []BranchPlan) iter.Seq2[BranchEvent, error]
}
```

- 多分支 = 同 PIT 上多路并发 `SearchPIT`（`errgroup`），页大小/预取由统一调度器分配
- 提前退出：cancel ctx → 所有分支 Close PIT 并释放并发槽
- 聚合分支：`service` 内新增「单查询双 agg」方法，返回 min/max 两路点集
- `FullRange`：上游接口需支持 relay/share stream 的 `full_range` 时间范围发现（无数据按空结果成功返回，对齐 TAP `NoDataError`）

**PIT 粒度与 routing 决策点（Phase 2 Task 6 冻结，二选一）**

- **方案 A（推荐）**：按 `cluster_name` 共享 PIT（同 name 下所有 tag 一个快照）。tag 只是文档字段，collector 索引无需按 tag 区分；routing 传空（TAP 现有 `OpenPIT` 带 tag routing，共享后不能多 routing）——需验证对 ES 分片裁剪的影响可接受。
- **方案 B（保守）**：按 tag 各建 PIT（沿用 TAP routing 语义），快照一致性仅覆盖同 tag 内分支。
- 验收：跨 tag 单 PIT 正确性对拍（≥2 个有数据的 tag 的作业）+ routing 空/单值性能对比；选定后写入 `docs/contracts/stream-v2.md`，§2.5 红线按所选粒度表述。

### 2.4 ES 聚合下推重估（Phase 2 决策点）

性能文档结论「`timeseries` 聚合默认化被否决」的两个根因在合并后都改变：
1. **往返翻倍** → 合并为单查询双 agg（min+max 同 `date_histogram`），且与 raw 分支同 PIT 并行
2. **点数反超 raw** → 决策可基于 `target_points × 桶宽` 动态选择：短窗口 raw、长窗口（>4.6h 记录预算上限）聚合

**前置条件**：默认 `scalar_source=raw` 下该优化不生效（现状也没有双查开销）。本项是「长窗口自动切 timeseries」的配套，只有该策略开启后才有收益；单查询双 agg 的实测（Task 11/12）必须在 `JOBLENS_STREAM_SCALAR_SOURCE=timeseries` 下做。

验收目标（按图拆解，见 §11）：6h 目标分档——fs_metadata 类宽图（P2-3 决策明确不做下推）先保 ≤8s，聚合可覆盖的标量图（cpu/mem/net/gpu）≤5s；短窗口不劣化。全部以 Phase 2 实测为准，未达即按图回退 raw。

### 2.5 优化红线（不可借优化之名破坏）

- **帧序契约**：每图累加器单遍语义；跨 cluster 交错是否允许必须先验证前端 `detailMerge`；未验证前保持「并行拉取、按 tag 顺序释放」
- **对外契约不变**：envelope、`PROTOCOL_VERSION=2` additive-only、`covered_until` 语义、token/错误码
- **预算语义显式化（对外行为变化）**：现状 TAP 流 64MiB 超限是 `truncated=true + complete=false` 的 done 帧（前端可渲染部分数据）；合并后该预算消失，超限改由 detail `OutboundBudget`/`StateBudget` 发 `error` 帧（`detail_outbound_budget`/`detail_state_budget`）。这是有意的能力变化，必须写入契约文档并验证前端对 error 帧的处理（不再有"部分数据 + truncated"形态）
- **快照一致性（粒度按 Task 6 决策）**：同 PIT 范围内的分支看到同一时间点视图；跨 PIT（跨 cluster_name 或方案 B 的跨 tag）不承诺。difftest 使用封闭历史窗口，避免活跃写入下的快照漂移造成假失败

---

## 3. 契约冻结清单（Phase 0）

> **Phase 0 已冻结**：产出 `docs/contracts/{stream-v2,http-api,agent-api,tap-data-plane,auth-storage}.md`（全部条目附代码 `file:line`，253 条引用已核验；v3.2 后 Go 路径引用已加 `backend/` 前缀）。下表数字以契约文档实测口径为准（原计划数字的口径差已对账）。

| 契约 | 权威来源 | 验证 |
|---|---|---|
| TAP 数据面 13 端点 | TAP `cmd/server/main.go` + `doc/API.md` | `docs/contracts/tap-data-plane.md`（已冻结）+ TAP 回归 + difftest |
| 前端面 **46 条路由 / 45 唯一路径** + envelope 三形态（原"44 端点"口径差见契约文档 §计数对账） | `backend/api/envelope.py` 等 | `docs/contracts/http-api.md`（已冻结）+ difftest |
| Agent 面（token/流/文档/错误码） | `backend/api/{share,relay,agent,streaming,stream_availability}.py` | `docs/contracts/agent-api.md`（已冻结）+ difftest |
| 详情流 v2 NDJSON | `backend/services/detail_protocol.py` | `docs/contracts/stream-v2.md`（已冻结）+ 帧序列对拍 + 35MB fixtures |
| 认证（cookie/CSRF，**6 取值 / 5 类行为**：external_ticket 与 legacy_compat 行为等价） | `backend/auth/*` | `docs/contracts/auth-storage.md`（已冻结）+ 三模式真机冒烟 |
| SQLite schema（**10 表**） | `backend/db`、`auth/*` | `docs/contracts/auth-storage.md`（已冻结）+ 双向互操作测试 |
| `collector-registry.json` | TAP `model/registry.go` | `docs/contracts/tap-data-plane.md` + SIGHUP + 别名用例 |
| **第三方接入（timeseries/raw/schema 响应形状与查询语义）** | TAP `doc/API.md`、`collector-registry.json` | `docs/contracts/tap-data-plane.md` + 第三方 difftest 用例（§3.1） |

### 3.1 第三方接入面（Grafana / 外部监控）

**保留原则**：TAP 的 `/data/timeseries`、`/data/timeseries/stream`、`/data/raw`、`/schema`、`/health`、`/ready` 是面向第三方的公共接口，合并过程中**只增不删、不改语义**；字段覆盖不完整按设计处理，不是缺陷。

- **字段承诺范围**：仅保证 `collector-registry.json` 中声明了 `summary_agg` 的别名或可聚合别名（如 `cpu`/`mem`/`net_send_rate` 等）；任意字段/任意下钻查询不在承诺内（返回明确的参数错误而非静默空数据）。
- **Grafana 接入路径**（按需选择，均不阻塞主线）：
  1. Grafana Elasticsearch datasource 直连 ES：现有能力，不受合并影响；多集群路由与权限仍由 Grafana 侧配置。
  2. Grafana SimpleJSON/Infinity 接入 TAP：后续可新增独立适配层（`/grafana/`、`/grafana/query`、`/grafana/search`），把 `/data/timeseries` 映射为 `{target, datapoints:[[value, ts], ...]}`；仅暴露注册表可聚合指标，**不改动 TAP 原始端点**。
- **稳定性约束**：第三方端点纳入 difftest 回归；新增字段/端点允许，删除/改语义禁止；鉴权沿用现状（内网无认证或前置网关注入）。
- **与 detail 的关系**：第三方接口是图表级粗聚合，与前端详情流的 detail 管线**互不替代**（详见 P2-3 决策记录）。

---

## 4. 模块映射总表

| Python 模块（行数） | Go 目标 | 难度 | 批次 |
|---|---|---|---|
| `config/__init__.py` (369) | `internal/config`（VizConfig 嵌套） | ★☆☆ | P1 |
| `clusters/resolver.py`(326)+`registry.py`(167) | `internal/cluster`（合并 TAP manager） | ★☆☆ | P1 |
| `collectors/*` (611) | `internal/collectors` + `model.Registry` | ★★☆ | P1 |
| `schedulers/*` (1,402) | `internal/scheduler`（RESTD + CLI 开关） | ★★☆ | P1 |
| `db/*` (611) | `internal/store` | ★★☆ | P1 |
| `auth/*` (1,389) | `internal/auth` | ★★★ | P1 |
| `tap/client.py`(205)+`router.py`(229)+`cursor.py`(239) | **HTTP 调用层删除**；router 的 tag 路由/合并语义迁入 `service`/`viz`，`cursor.py` 的 HMAC cursor 语义迁入 `viz/monitor` | ★☆☆ | P2 |
| `tap/presence.py`+`monitoring_time.py`+`collector_selection.py` | `internal/viz/monitor`（存在性/时长聚合）与 `internal/collectors`（collector 选择） | ★★☆ | P3 |
| `tap/stream_client.py`+`stream_protocol/budget/cursor/config` (459) | `internal/detail/upstream.go` + `service/stream_inproc.go`（2.3） | ★★★ | P2 |
| `services/detail_*` (~3.5k) | `internal/detail` | ★★★★ | P2 |
| **路径合并优化（2.2 ①–⑥）** | `internal/detail` + `service` + `viz` 改造 | ★★★★ | P2/P3 |
| `services/monitor_service.py`(243)+`record/collect` | `internal/viz/monitor` | ★★★ | P3 |
| `services/job_*.py` (427) | `internal/viz/jobs` | ★★★ | P3 |
| `services/user_groups.py` (131) | `internal/viz/usergroups` | ★★☆ | P3 |
| `share/*` (728) + `api/{share,relay,agent,stream_availability}.py` (551) | `internal/viz/share` + `vizapi`（含 availability 聚合） | ★★☆ | P3 |
| `api/{joblens,collectors,dashboards,streaming}.py` (~1,058) | `internal/vizapi` | ★★★ | P3 |
| `app/main.py` (332) | `cmd/joblens` + `middleware` | ★★☆ | P3 |
| `tests/*` (66 文件 9.8k) | Go 单测 + difftest + fixtures | ★★★★ | 随批次 |

---

## 5. Phase 0：合并准备（1–2 周）

- [x] 后端并入（**执行偏差：本机无 git-subtree，改用 `git archive` 快照导入 `legacy/backend/`**——目录名去 `-python` 后缀，保证 `import backend` 与 pytest 原样可用；快照 @ `joblens_front/cf6cb12`，168 文件逐字节校验）；后端 CI：TAP 新增 `.gitlab-ci.yml`（go test + pytest + 后端镜像；部署触发 job 需配置 `GITLAB_URL/GITLAB_PROJECT_ID/GITLAB_TOKEN` 后自动启用）
- [x] 前端仓 CI 改仅前端；fixtures 复制进 `frontend/tests/fixtures/`（TAP 镜像 `:dev` tag 由后端仓 CI 产出，部署触发保持前端仓单一入口）
- [x] 契约冻结文档（第 3 节五项）→ `docs/contracts/{stream-v2,http-api,agent-api,tap-data-plane,auth-storage}.md`（253 条 `file:line` 引用已核验）
- [x] 35MB fixtures 复制到后端仓（`tests/fixtures/detail_v1/`）；v2 golden **26 个 case**（`tests/fixtures/detail_v2_golden/`，输入记录+输出帧+case 描述三件套，重跑幂等）
- [x] `cmd/difftest`（双跑 + 归一化 + 白名单 + NDJSON 逐帧）；三面 **13 用例（含 3 条流式）**；单测 21 项 + vet 绿
- [ ] 验收：两仓 CI 绿（**需推送后由 GitLab runner 验证**，属外部依赖）；对拍跑通（自检：TAP 面 6/6 连续 3 次 + 前端 health ✓；**真双跑待 Phase 2/3 Go 单体就绪**）；Phase 1 计划已产出（`2026-09-18-joblens-go-merge-phase1.md`）

---

## 6. Phase 1：基础层（2–3 周）

> **删除存储抽象全部工作**（代码不搬家，ES 查询原位复用）。
> **执行状态（2026-09-18 完成）**：分支 `feat/go-merge-phase1`；`go vet ./...` 干净、`go test -race -short ./...` 12 包全绿；详细计划见 `2026-09-18-joblens-go-merge-phase1.md`。

- [x] config：`VizConfig` 嵌套（TAP 字段不动）——35 个 legacy `get_*` 逐函数对表 + 6 缺项补齐；默认值/校验/归一化对齐 legacy（DBPath 默认值、正整数校验、bool 词表）
- [x] cluster：本地 YAML mappings（**生产顶层 map 格式** + `pool`/`fallback_schedd`/`group_schedd_map`/`slurm_conf`）+ `ResolveTags`（五分支对齐 `resolve_tags`）+ 正向 `Validate`（错误聚合）；`cmd/server` 可选接线（未配置跳过）
- [x] collectors：6 个 Transform 逐字段对齐 `base.py`（含 FsMeta 分组升序、GpuSummary nil 语义、NewIo iops 时序）+ registry 的 outputs/section 归属
- [x] store：`modernc.org/sqlite` + 10 表 DDL 原样复用 + 双向互操作（含 `user_groups` canonical JSON 逐字节对齐 Python `json.dumps`）
- [x] scheduler：RESTD provider（httptest 替身，URL/响应结构/状态大写/时间格式逐条对齐 legacy）+ CLI 开关（参数可注入）+ Slurm 404 双语义
- [x] auth：session/OIDC/passwd/CSRF（scrypt 与 Python 双向互认；复用 store 表；OIDC TLS 零值安全；`validate_auth_config` 6 取值）
- [x] 每模块单独提交（每任务均经任务评审 + fix 轮）；验收：`go test -race -short ./...` 全绿、SQLite 互操作、scrypt 回放

---

## 7. Phase 2：detail 管线 + 路径合并（3–5 周，收益核心）

### P2-0 POC（2026-09-18 **已完成，判定：继续**）

- [x] 2 张图（cpumem raw + new_io 28 字段）实现 `StreamRawInProc` + 共享 PIT，生产 ES 对拍通过
- [x] 三项指标：① 宽字段单图 1847ms → 491ms（−73%）、两图 1947ms → 539ms ② PIT 2→1（单 tag 内 2 collector）③ TAP 消息层编解码不经过（`marshal_bytes/protocol_parse` 为构造性 0，非量化实测）
- [x] 结论：`docs/performance/go-merge-poc.md`；前置 PIT+`_index` 验证：`docs/performance/poc-pit-index-filter.md`
- **口径修正**：POC 的 cluster 参数经 `buildRawPlan`/`ParseClusterFilter` 解析为单 name+单 tag，**未验证多 tag 共享/并行 PIT**（对拍通过表明该作业数据仅落在一个 tag）；多 tag 用例是 Phase 2 Task 6 的必做验证项
- Phase 2 增量结论：页大小必须按 registry 推荐值协商（new_io=256，500 会触发 8MiB 413）；**并发分页/预取为必做项**（fs_metadata 181/1081 页时顺序轮询收益归零；page_size=64 时 1h −57%）；长窗口需替代 TAP 的 64MiB 字节预算（6h 基线 `byte_limit` 截断 2016/4320 条，POC 完整返回）

### P2-1 进程内流与上游适配（2.3）（2026-09-18 完成；Task 6 部分项见下）

- [x] `service.StreamRawInProc`（多分支版）；`detail.RecordStream`（多分支共享 PIT、取消释放；并发采用 channel-1 预取而非 errgroup）
- [x] 单测：10 消息 + 中途取消；多分支页预算分配；PIT 生命周期（open 1 次/close 1 次）（`-race` 全绿：service 4 用例 + detail 5 用例）
- [x] 提交：`feat(service): 进程内流与多分支 PIT`（实际拆分见 phase2 计划 Task 6 注记）
- 遗留（Task 6 内、P2-1 外）：**单层预算已接入（2026-09-18，`service.StreamBudget` + `detail.Admission` + `JOBLENS_STREAM_*` 配置，契约 §7）**；多 tag 并行车道（Task 10）、真实 ES 对拍（Task 12）待做；多 tag 用例为 fake ES 层，生产对拍待 Task 12

### P2-2 detail 管线（协议/预算/桶/稀疏/编排）（2026-09-18 完成）

- [x] 协议与预算（`protocol.go`/`budget.go`/`frames.go`）→ 测试 `test_detail_protocol_v2.py` / `test_detail_budget_regression.py`
- [x] 桶累加器（`buckets.go`）→ 测试 `test_detail_buckets.py`
- [x] raw 车道/稀疏树/降采样 → 测试 `test_detail_sparse*.py` / `test_detail_downsample.py`
- [x] 单遍编排（`pipeline.go`）+ 分支扇出 → 测试 `test_stream_pipeline_v2.py`(657) / `test_detail_watermark.py` / `test_detail_global_axis.py`
- [x] 提交按文件组拆分（Task 1+2 / 3+5 / 4 / 7 / 8 / 9+10+11 / 12 各一提交）

### P2-2/3/4 执行注记（2026-09-18）

- **完成**：`internal/detail` 全量移植（15 文件 4200+ 行）+ golden 26/26 逐帧回放通过；
  单查询双 agg 落地于 `service/dualagg.go` + `detail/timeseries.go`；单层预算/准入已接入（见 Task 6/9 注记）。
- **真实数据验证已完成**（`docs/performance/phase2-realdiff.md`）：经生产 TAP 网关（无需 ES 凭据）
  取真实记录做 Go/Python 同输入回放，5 用例全部一致；6h 宽图管线 1.37s（≤8s 目标达成）、
  io raw 1h 311ms；并修复 2 个真实环境缺陷（`+0800` 时区解析、pid 数值键科学计数法）。
- **未完成（依赖 Phase 3 / 环境）**：HTTP 级 difftest 真双跑（需 `vizapi` 详情流端点）、
  多 tag 并行车道（Task 10 feature flag）、前端 Playwright（需 `cmd/joblens`）、
  并发 4/429/RSS 与端到端（含取数）耗时。
- **步骤 12.1–12.6 状态**：12.1 golden 完成；12.2 用例定义与真实数据管线级对拍完成（HTTP 级待 Phase 3）；
  12.3 管线耗时已采集（并发/端到端待补）；12.4 Playwright 待 Phase 3；12.5/12.6 完成。

### P2-3 路径合并优化（2.2 ①②的 Go 实现）

- [ ] 单查询双 agg（min+max）替代两次 timeseries 流（仅 `scalar_source=timeseries` 路径生效，默认 raw 无此开销；须与长窗口自动切换策略配套）；接入聚合分支
- [ ] 多 tag：并行拉取 + 按序释放；验证前端帧序后用 feature flag 开放全并行
- [ ] PIT 粒度/routing 二选一冻结（2.3 决策点）
- [ ] 双层预算/游标收敛为单层（对外契约 difftest）
- [ ] 测试：`test_detail_timeseries.py`、`test_detail_collectors_parallel.py`、`test_stream_pipeline_v2.py`
- [ ] 提交：`perf(detail): 路径合并与共享 PIT`

#### P2-3 决策记录：复杂桶合并的 ES 下推边界（2026-09-18）

**背景**：热力图（`job_latency.read/write_hist`，long[64]，按 `host` 分流）与 fs_metadata（`job_ops[].latency_hist`，long[64]，按 `host+op_id` 分流）由状态机做 diff-then-sum 桶合并（`backend/services/detail_buckets.py`）。评估将其下推 ES。

**结论：不做全量下推；仅允许「选样」级下推（逐图 feature flag，默认关）**。理由：
1. **字段约束**：实测映射为 `long` 数组而非 ES `histogram` 类型；doc values 不保序，Painless 只能走 `_source`（109KB 宽文档逐 doc 解码），ES CPU 代价高。
2. **语义约束**：diff-then-sum 是跨桶状态机（每流留存差分基线）；首桶三规则（有前驱/多样本/单样本 `null`）、负值钳 0、同 ts 去重无法用 ES bucket 聚合表达；`serial_diff` 仅为近似，且 64 维 × 多流分组会让查询规模爆炸；`scripted_metric` 需跨 shard 分布式状态机。
3. **写端改造也解决不了 diff**：即便字段改为 `histogram` 类型，只解决逐元素 sum（区间型）；累积型仍需读端差分。
4. **收益账**：合并后 Go 内合并已很便宜（POC：fs_metadata 1h 937ms）；ES 是共享资源，下推放大的 CPU 可能超过传输节省。

**允许的下一步**：
- 标量/计数器：`date_histogram` + `min/max` 下推（与 §2.4 合并评估）。
- 直方图/明细：ES `top_hits` 选样（每桶/每流取首末样本或最后快照，字段投影），**diff-then-sum 与 last-wins 保留在 Go**。
- 长期：写端改 `histogram` 字段类型，可下推 sum 模式图表（diff 类仍在读端）。
- 启用门槛：profile 证明该图 ES 拉取/传输是瓶颈 + 语义对拍通过 + ES 负载测量可接受；逐图开关可回退。

**与第三方接口的关系**：`/data/timeseries` 等第三方接口是图表级粗聚合，与 detail 桶合并是两条路径，互不替代。

**详细分析**：`docs/performance/go-merge-poc.md` §5。

### P2-4 对拍与性能

- [ ] 流式对拍 ≥15（20+ 图、1h/2h/3h、Agent 车道）；golden 逐帧一致
- [ ] 性能：全 tab 1h ≤0.8s、并发 4 无 429、ES 往返数下降报告
- [ ] 聚合下推重估（2.4）：6h 目标 ≤5s
- [ ] 前端 Playwright 对 Go 后端全绿

---

## 8. Phase 3：其余路径合并 + 单体 + 两面（2–3 周）

- [ ] envelope + 脱敏中间件（`test_api_envelope.py`）
- [ ] 前端面 14 端点 + dashboards/collectors + 详情流路由（raw 复用 detail）
- [ ] `job_monitor_data` 三路径统一：collector 并行、timeseries 多 tag 合并、since 下推、单层 cursor（2.2 ②）
- [ ] `job_is_monitoring`（聚合 check + duration）/ `job_opt` 进程内组合（2.2 ③④）
- [ ] Agent 面：share/agent/relay/intro/availability；relay 改单次 PIT 流、availability 改单次聚合（2.2 ⑤）
- [ ] **第三方接入面回归**：`/data/timeseries`、`/data/timeseries/stream`、`/data/raw`、`/schema` 响应形状与查询语义 difftest（注册表可聚合指标集）
- [ ] （可选）Grafana SimpleJSON 适配层：独立开关，仅暴露注册表可聚合指标，**不改动 TAP 原始端点**
- [ ] auth 13 路由 + `cmd/joblens` 三组路由装配 + 冒烟脚本
- [ ] 测试：`test_query_job_endpoint.py`、`test_job_monitor_data_auth.py`、`test_share_api.py`(430)、`test_relay.py`(397) 等
- [ ] 验收：difftest 全部通过；Agent curl 冒烟；产出 Phase 4 计划

---

## 9. Phase 4：灰度与切换（1–2 周）

- [ ] nginx 白名单/比例分流；SQLite 单写约束；回滚演练 ≤5 分钟
- [ ] 指标对比：p50/p95、错误率、429、RSS、流字节/帧、ES 往返数、SQLite busy
- [ ] dev 全量 Go 观察 1 周；性能报告归档；management 栈 TAP 切单体评估

---

## 10. Phase 5：清理（1 周）

- [ ] 删除 `cmd/tap`、`legacy/backend/`、过渡开关
- [ ] `joblens_front` 删 `backend/` 并更新 CI/README
- [ ] 更新部署编排与 `AGENTS.md`

---

## 11. 验收与对拍

| 层级 | 方法 | 判定 |
|---|---|---|
| 单元 | Go 单测移植断言意图 + fixtures | `go test -race ./...` |
| 契约 | `cmd/difftest` 三面双跑 | 归一化 deep-equal；流式逐帧（白名单 `id/cursor/duration_ms/timestamp`） |
| 端到端 | Playwright 对 Go 后端 | 与 Python 相同用例全绿 |
| 性能 | 同环境 ABBA | 按图预算拆解（Phase 2 Task 12 表）：全 tab 1h ≤0.8s；fs_metadata 1h ≤1.0s（p64）；6h 分档（宽图 ≤8s 保完整、标量聚合图 ≤5s）；并发 4 无 429；ES 往返数下降；OutboundBudget 触发口径记录 |
| 第三方 | TAP timeseries/raw/schema difftest | 响应形状与查询语义不变；字段承诺集与注册表一致 |
| 路径合并 | POC/阶段报告 | 每项合并有前后对照数据，不达标回退该项；availability（tags×5→1）与 job_is_monitoring（tags×(5+1)→1）单独报告 |

白名单变更必须记录 `docs/contracts/stream-v2.md`。

---

## 12. 风险登记册

| 风险 | 等级 | 对策 |
|---|---|---|
| 路径合并破坏帧序/覆盖语义 | 高 | POC 前置；帧序专项对拍；feature flag 可回退单项优化 |
| 共享 PIT 的页调度引入饥饿/内存峰值 | 中 | 页预算统一分配；RSS 压测；fake ES 单测 |
| 共享 PIT 粒度/routing 决策错误（跨 tag 快照、分片裁剪） | 中 | Task 6 二选一验证（≥2 有效 tag 对拍 + routing 空/单值对比）；feature flag 可回退方案 B |
| availability / monitoring_time 路径未合并（遗漏） | 中 | 已补入 Phase 3 T5/T8；独立对拍与量化报告 |
| detail v2 语义漂移 | 高 | golden + 逐图对拍 |
| 测试等价重写漏覆盖 | 高 | 移植断言意图；httptest；fixtures |
| anyio 取消/预算时点差异 | 中 | 适配器取消单测；`-race`；终止帧保证 |
| auth 安全回归 | 中 | 固定哈希回放；安全用例必移植 |
| Agent 面外部消费者被破坏 | 中 | 契约文档 + difftest + token 脱敏测试 |
| 第三方（Grafana 等）接入被合并破坏 | 中 | timeseries/raw/schema 端点只增不删；difftest 回归；适配层独立开关 |
| 双栈共享 SQLite 冲突 | 中 | 单写窗口；busy_timeout + WAL |
| 工期超支 | 中 | 每 Phase 可停；单项优化独立开关 |

---

## 13. 工期与里程碑

| 里程碑 | 内容 | 单人 | 3 人并行 |
|---|---|---|---|
| M0 | Phase 0 契约 + 对拍 | 1–2 周 | 1 周 |
| M1 | Phase 1 基础层 | 2–3 周 | 2 周 |
| M2 | Phase 2 详情流 + 路径合并（收益核心） | 3–5 周 | 3 周 |
| M3 | Phase 3 其余路径 + 单体两面 | 2–3 周 | 2 周 |
| M4 | Phase 4/5 灰度 + 退役 | 2–3 周 | 1–2 周 |
| 合计 | | 10–16 周 | 9–10 周 |

折中路径（P0 + P1 关键模块 + P2 详情流合并，Python 保留其余业务薄壳）约 5–6 周，可先拿到最大单项收益。

---

## 14. Phase 展开清单

- [ ] `2026-09-18-joblens-go-merge-phase1.md`：config/cluster/collectors/store/scheduler/auth 逐 TDD
- [ ] `2026-09-18-joblens-go-merge-phase2.md`：POC + detail 逐文件 + 路径合并逐项（含前后指标）
- [ ] `2026-09-18-joblens-go-merge-phase3.md`：其余路径合并 + 两面逐端点
- [ ] `2026-09-18-joblens-go-merge-phase4.md`：灰度检查单/回滚演练
