# 管理员级集群总览面板（自建路线）实施方案 v3

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.
> **修订史**：v2 吸收第一轮评审 10 条；v3 吸收第二轮 8 条；v4 吸收第三轮 5 条；v4.1 吸收第四轮 1 条：时序缺失点契约贯通全链路——Go `[]*float64`（nil=null 缺失、&0=实测零）、TS `(number|null)[]`、composable 不得 `?? 0` 消除缺失；LinePanel 经读码确认已支持含 null 序列，组件零改动（#1R4）。

**Goal:** 在 JobLensSpectra 自建集群级汇总面板（对标 dci-grafana INK 仪表盘），复用 JobDetail 页仪表盘基建（GridStack + panelRegistry + LinePanel/StatPanel + dashboards API），不依赖 Grafana/Prometheus。

**Architecture:** 数据层两个底座接缝（`viz/jobs.AllJobs` 全量授权作业、`viz/monitor.LatestByJobs` 运行中作业 ES 最新样本）+ 三个新只读端点（`cluster_overview`、`running_jobs_live`、`cluster_timeseries`）。**所有 ES 查询的过滤均为服务端生成的（tag, jobid）配对约束，绝不透传请求参数。** 前端新增 `/joblens/overview` 页：GridStackPanel 只读布局 + overview 专用 panelRegistry + 30s 轮询，数据契约对齐 `{timestamp, value}` 使 LinePanel/StatPanel 零改动复用。

**Tech Stack:** Go 1.27（gin、repository.ESClient、既有 viz/jobs 与 viz/monitor 接缝）；Vue 3 + TypeScript + Element Plus + ECharts（既有封装）；无新依赖。

**Spec:** `docs/superpowers/plans/2026-11-03-admin-summary-breakdown.md`；原始需求为 Grafana 仪表盘 `dequ0pxht3ldsa` 面板规格。JobDetail 不做。

## 范围声明（与需求拆解逐项对齐）

- **本期覆盖**：#1 状态统计卡、#2 jobtype 运行数卡、#3 Job Table 实时列、#4 连接总量时序（降级线图）、#5 host/group/jobtype 快照分布 + host 资源时序、#6 集群 CPU/Mem 时序、#7 GPU 区时序、#9 子集筛选（cluster + 时间窗 + 「在作业列表中查看」跳转）。
- **本期不做（后置清单）**：#5 分布时序双联图、#8 状态时间线、#9 完整维度筛选条、布局编辑器接入、jobtype/group 时序维度、CPU avg 独立口径、GPU 数据有效性真机确认、Grafana 供数桥。

## 前置验证项（Task 0，阻塞 admin 语义）

**事实**：`queryUserJobsAcrossTags` 以 `provider.GetUserJobs(ctx, scheduler.Query{Username: username, UserGroups: groups})` 查询（`viz/jobs/providers.go:100`），Owner 过滤在 provider 层；`ResolveTags(rc.Meta, rc.Entry, groups)`（`cluster/tags.go:20-40`）按会话组解析 tags——**admin 若沿用本人组解析，仍可能只查到本人组对应的 schedd**。

**Task 0: 验证调度器全量查询能力并定义 admin 范围语义**
- [ ] 核实 condor restd / `condor_q -json` 是否支持不带 Owner 的全量查询（读 `backend/internal/scheduler/restd_condor.go` 查询构造，对照调度器 API；测试环境只读跑一次验证，记录命令与输出）
- [ ] **范围语义定义（成功分支固化进实现）**：

```go
// allUsers 仅在「管理员且未代查」时为真；代查必须回到目标用户的 Owner 过滤路径。
allUsers := isAdmin && targetUsername == ""
// allUsers=true：查询范围 = 已启用逻辑集群的全部可信 tags（不按会话组收窄），无 Owner 过滤
// allUsers=false：范围 = ResolveTags(groups) + Owner 过滤（含代查：目标用户及其有效组）
// 缓存键按范围三分：all / self:<user> / proxy:<target>
```

- [ ] 结论三分支：a) 支持 → Task 1 实装上述语义；b) 不支持但可扩 `scheduler.Query`（受控 `AllUsers bool`，仅服务端授权路径可置位）→ 扩 provider；c) 均不可 → admin 视角降级或维持旧 exporter，**停下向用户报告**，不标记 admin 能力已验证
- [ ] **同步核实 tag 映射**：调度器 `Raw["schedd"]` 与集群配置 tag（`ResolveTags` 产物、ES `job_info.clusterTag`）是否同值域；结论写入 Task 1 的注入实现（见下）

## Global Constraints

- 新端点一律 cookie 面 fail-closed，授权链逐行对齐 `queryJob`（`vizapi/jobs.go:177`）。
- **授权→查询约束**：ES 过滤由服务端授权结果生成的 **(tag, jobid) 配对**（`[]JobRef`）构成 should 子句；独立 `terms(jobid)`+`terms(tag)` 组合是笛卡尔积，**禁止使用**。空 refs 直接返回空结果、不发起查询。
- **来源 tag**：调度器 `Raw` 只有 `schedd` 键、无 `clusterTag`（`scheduler/provider.go:205-218`）——tag 必须在逐 tag 查询上下文注入（Task 1），不得由请求补填；全链路（查询分桶/DTO/handler join/前端 map）使用复合键 `(tag, jobid)`。
- ES 精确匹配一律 `.keyword`。
- ES 文档无 jobtype/group 字段——时序 group_by 限定 `none|job|host`。
- 面板数据契约 `{timestamp, value}`；Go 响应 struct 必须带全量 json tags（Task 6 fixture 与 vizapi 真实序列化断言同源）。
- vizapi 新依赖一律新窄接口（照 `checkService` 模式），不扩大 `monitorService`。
- 聚合桶预算按查询树实际内部桶数上界（Task 5 公式），超限 400 且 **Searcher 调用次数为 0**；65536 为 ES 默认值，实施时以生产 `search.max_buckets` 实际配置复核。
- 不引入新 Go/npm 依赖；gofmt（tab）、Go 注释中文、前端两空格/单引号/无分号。
- `go vet ./... && go test -race -short ./...` 与 `npm run test:unit && npm run build` 全绿；测试用接缝隔离调度器/ES。
- 提交信息 `type(scope): 中文描述`。

---

### Task 1: viz/jobs AllJobs 接缝（来源 tag 注入 + admin 范围语义）

**Files:**
- Modify: `backend/internal/viz/jobs/service.go`、`backend/internal/viz/jobs/providers.go`（`queryUserJobsAcrossTags` 回调处注入来源 tag）
- Test: `backend/internal/viz/jobs/service_test.go`（追加）

**Interfaces:**
- Produces:
  - `type AllJobsParams struct { ClusterName, Username string; Groups []string; ForceRefresh bool; IsAdmin bool; TargetUsername string }`
  - `func (s *Service) AllJobs(ctx context.Context, p AllJobsParams) (jobs []map[string]any, partial bool, err error)`
  - **来源 tag 注入**：`queryUserJobsAcrossTags` 的 `runParallel` 回调内，对每条 `job` map 注入 `job["_cluster_tag"] = tag`（下划线前缀避免撞 classad 键；一处小改，既有消费者不读该键、行为不变，全量回归确认）。实施时按 Task 0 核实结论可改用 `Raw["schedd"]` 直读，二选一并在代码注释记录依据
  - **admin 范围**（Task 0 分支 a/b 落地处）：`allUsers := p.IsAdmin && p.TargetUsername == ""`；allUsers → 全部可信 tags + 无 Owner 过滤；否则 `ResolveTags(groups)` + Owner 过滤（代查时 Username=TargetUsername）
  - **缓存键**：`BuildCacheKey(rc.Name, scopeUser, groups)` 之外并入范围维度（`all` / `self` / `proxy:<target>`），三分支缓存互不命中
  - 内部 helper `allJobs(ctx, p, forceRefresh)`：`QueryJobs` 传 `p.ForceRefresh`、`AllJobs` 恒 false——不丢失既有 ForceRefresh 绕过行为

- [ ] **Step 1: 写失败测试**（① 正 TTL 命中 / ② TTL=0 穿透 / ③ ForceRefresh 穿透并回写；④ 双 tag fixture 断言每条作业 `_cluster_tag` 等于其来源 tag（含两 tag 同 `1.0` 的用例）；⑤ admin 三范围缓存键互不命中；⑥（分支 a/b 后）admin allUsers 覆盖非本人组 tag、代查收窄到目标用户）
- [ ] **Step 2: 确认失败** — `go test ./internal/viz/jobs/ -run TestAllJobs -v` → FAIL
- [ ] **Step 3: 最小实现**（按上述 Interfaces；`QueryJobs` 缓存段替换为 helper 调用，行为逐字节不变，包内全量回归）
- [ ] **Step 4: 确认通过** → PASS
- [ ] **Step 5: 提交** — `feat(jobs): AllJobs 全量授权作业接缝（来源 tag 与 admin 范围）`

---

### Task 2: monitor LatestByJobs（配对授权 + 字段级合并 + 族采样时间）

**Files:**
- Create: `backend/internal/viz/monitor/latest.go`
- Test: `backend/internal/viz/monitor/latest_test.go`

**Interfaces:**
- Consumes: `Service.searcherFor`（`monitor/service.go:105`）
- Produces:

```go
// JobRef 是服务端授权产生的 (tag, jobid) 配对，禁止拆成两个独立 terms。
type JobRef struct { JobID, Tag string }

type JobLive struct {
	JobID         string  `json:"job_id"`
	Tag           string  `json:"cluster_tag"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemMB         float64 `json:"mem_mb"`
	Connections   int     `json:"connections"`
	PID           string  `json:"pid"`
	CPUSampleTime string  `json:"cpu_sample_time"` // cpumem 族最新样本时间；空=该族无样本
	NetSampleTime string  `json:"net_sample_time"` // net 族最新样本时间；空=该族无样本
}

func (s *Service) LatestByJobs(ctx context.Context, rc *jobs.ResolvedCluster, refs []JobRef) ([]JobLive, error)
```

- [ ] **Step 1: 写失败测试**（fake Searcher 记录查询体并回放聚合 JSON；断言——

```text
查询体（cpumem/net 两族各一次；bool 外层 filter = 时间 range + 授权配对条件；
分桶用具名 filters——一 ref 一桶，无 terms size 截断问题，桶键即 ref 索引）：
{"bool":{"filter":[
  {"range":{"@timestamp":{"gte":"now-10m"}}},
  {"bool":{"should":[
    {"bool":{"filter":[{"term":{"job_info.clusterTag.keyword":"tagA"}},
                       {"term":{"job_info.NativeJobID.keyword":"1"}}]}},
    {"bool":{"filter":[{"term":{"job_info.clusterTag.keyword":"tagB"}},
                       {"term":{"job_info.NativeJobID.keyword":"2"}}]}}
  ],"minimum_should_match":1}}]}
聚合：by_ref = filters({ref_0:{bool:{filter:[term tag,term jobid]}}, ref_1:{...}}, other_bucket=false)
  子桶 latest = top_hits(size 1, sort @timestamp desc)
断言：①配对隔离反例——文档 (tagA,"2")、(tagB,"1") 不入结果；②双 tag 同 "1.0"（CPU 100/200、
  owner 不同）返回两行互不覆盖（filters 一 ref 一桶天然保证，测试仍固化）；③字段级合并：
  CPUPercent/MemMB/PID 只来自 cpumem 族、Connections 只来自 net 族，任一族缺失时对应字段
  零值但两族时间戳独立（net-only 时 CPUSampleTime==""，展示端据此显示 — 而非 0）；
  ④输出按 refs 入参顺序；⑤空 refs 不发查询；⑥terms 字段带 .keyword、routing 空串；
  ⑦ref 的 tag 不可为空串；⑧refs 先去重（同 (tag,jobid) 重复入参合并为一桶）。
```

- [ ] **Step 2: 确认失败** → FAIL
- [ ] **Step 3: 最小实现**（聚合解析结构体完整定义；mem `/1024`；PID 取 `process_data[].pid` 最小值）
- [ ] **Step 4: 确认通过** → PASS
- [ ] **Step 5: 提交** — `feat(monitor): 配对授权边界的实时样本查询`

---

### Task 3: GET /joblens/cluster_overview（快照统计与分布）

**Files:**
- Modify: `backend/internal/vizapi/jobs.go`
- Test: `backend/internal/vizapi/jobs_test.go`

**Interfaces:**
- Consumes: Task 1 `AllJobs`（admin 三范围语义）、`EffectiveUserGroups`、`envelope.WriteOK`
- Produces: `GET /api/v2/joblens/cluster_overview?cluster_name=&target_username=` →

```json
{"data":{"total":103,
  "stats":{"total":103,"running":60,"idle":30,"holding":10,"completed":0,"other":3},
  "by_job_type":[{"name":"jupyter","count":12}],
  "by_host":[{"name":"node01","count":8}],
  "by_group":[{"name":"juno","count":20}]}}
```

分布只统计 RUNNING；count 降序、同数 name 升序、top 20；`jobTypeOf`：`HepJob_JobType` 优先回退 `jobType`；host 用 `ShortHostnameFromNodelist`。范围 = AllJobs 的三范围语义（allUsers 时为全集群；代查时为目标用户）。集群错误分支与 `queryJob` 同码。

- [ ] **Step 1: 写失败测试**（stub：3 RUNNING 两 type 两 host 两 group + 1 IDLE + 1 HOLDING；计数/排序/top20；无会话 401；**admin 会话组只映射 tagA 而集群含 tagB 时，allUsers 总览覆盖 tagB**；代查只含目标用户）
- [ ] **Step 2–4:** FAIL → 实现（`overviewTop` + `NameCount` json tags）→ PASS（含 race）
- [ ] **Step 5: 提交** — `feat(vizapi): cluster_overview 端点`

---

### Task 4: GET /joblens/running_jobs_live（配对 refs + 基础字段内联 + 复合键）

**Files:**
- Modify: `backend/internal/vizapi/jobs.go`（`liveService` 窄接口 + handler）
- Test: `backend/internal/vizapi/jobs_test.go`

**Interfaces:**
- Produces:

```go
// liveService 是 running_jobs_live 的接缝（生产 *monitor.Service 方法值，测试注入 fake）。
type liveService interface {
	LatestByJobs(ctx context.Context, rc *jobs.ResolvedCluster, refs []monitor.JobRef) ([]monitor.JobLive, error)
}
```

- `GET /api/v2/joblens/running_jobs_live?cluster_name=&target_username=`：`AllJobs` → RUNNING → refs `[(tag=_cluster_tag, jobid)]`（≤500，jobStartTime 降序）→ `live.LatestByJobs` → 基础字段合并：

```json
{"jobs":[{"job_id":"21601.0","cluster_tag":"tagA","owner":"wzycc","job_type":"jupyter",
  "group":"juno","host":"node01","job_start_time":"2026-11-03T09:00:00+08:00",
  "cpu_percent":250,"mem_mb":2,"connections":2,"pid":"4320",
  "cpu_sample_time":"...","net_sample_time":"..."}]}
```

无样本 RUNNING 作业也返回（live 字段零值、两采样时间为空）；**handler join 与前端 map 一律复合键 `[cluster_tag, job_id]`**（Go 侧 map key `tag+"\x00"+jobid`）。
- [ ] **Step 1: 写失败测试**（fake liveService：基础字段+live 齐全；**双 tag 同 jobid 两行保留**；IDLE 不出现；无会话 401；既有 monitor fake 不回归）
- [ ] **Step 2–4:** FAIL → 实现 → PASS（含 race）
- [ ] **Step 5: 提交** — `feat(vizapi): running_jobs_live 端点`

---

### Task 5: GET /joblens/cluster_timeseries（配对授权 + filters 分桶 + 两阶段 TopN）

**Files:**
- Create: `backend/internal/viz/monitor/timeseries_agg.go`
- Modify: `backend/internal/vizapi/jobs.go`（`timeseriesService` 窄接口 + handler + 路由）
- Test: `backend/internal/viz/monitor/timeseries_agg_test.go`、`backend/internal/vizapi/jobs_test.go`

**Interfaces:**
- Produces:

```go
type TSParams struct {
	Collector      string        // cpumem|net|gpu
	GroupBy        string        // none|job|host
	From, To       string        // RFC3339；from<to；窗 ≤24h
	Interval       time.Duration // [60s,1h]，默认 60s
	TopN           int           // host/job 模式序列数上限；缺省 20，显式须 ∈[1,50]；none 忽略
	AuthorizedRefs []JobRef      // 服务端授权配对；去重后 ≤1000，超出 400
}
type TSResult struct {
	Timestamps []string                         `json:"timestamps"`
	Metrics    map[string]map[string][]*float64 `json:"metrics"` // metric → seriesKey → 值；nil=null（该桶无样本，断线），&0=实测零
}
// GET /joblens/cluster_timeseries?cluster_name=&collector=&group_by=&from=&to=&interval=&top_n=
```

**参数校验（全部在 Searcher 调用前拒绝，400 INVALID_REQUEST）**：`from<to`、窗 ≤24h、interval ∈[60s,1h]、TopN 缺省 20 且显式值 ∈[1,50]（none 模式忽略）、collector/group_by 白名单、`len(refs)` 去重后 ≤1000。

**聚合语义与查询树（v4：filters 一 ref 一桶 + 两阶段固定 TopN）**：

```text
共同外层：bool.filter = [时间 range, 授权配对 should（Task 2 同构）]
by_ref 分桶统一用具名 filters：{filters:{ref_0:{bool:{filter:[term tag,term jobid]}},...},other_bucket:false}
  ——一 ref 一桶，配对天然成立，不存在 terms size 截断；作业数上界由参数校验（≤1000）保证。

group_by=none（集群总量，全量 refs，不截断）：
  by_time(date_histogram) → by_ref(filters) → avg(cpu/mem/…)
  → cpu_total/mem_total = sum_bucket(by_ref>…)
  语义：桶值 = 每作业桶内均值的跨作业合计；21 个 100% 作业返回 2100%；
  双 tag 同 ID（100%/200%）返回 300%，不混桶。

group_by=host / group_by=job（TopN 序列——两阶段，序列集合整窗固定，不逐桶漂移）：
  阶段 1（选集合）：整窗 [from,to] terms(host 或复合 ref 键, size=topN, order doc_count desc
            ——覆盖度排序，明确非资源排序) 得到固定 keys
  阶段 2（时间聚合，仅对固定 keys）：
    host：by_time → by_host(filters，固定 keys) → by_ref(filters) → avg(cpu/mem)
          → host 内 sum_bucket(by_ref>…)
    job： by_time → by_ref(filters，固定 keys) → avg(cpu/mem)
  序列数恒 ≤ topN；**入选固定 key** 在窗内某桶无样本时该点输出 null（断线），实测为零输出 0，
  不用零冒充缺失；未入选 key 不出现在响应里。
  两阶段为两次 Searcher 调用，测试 fake 按调用次序回放。

metrics 键：cpumem → cpu_percent / mem_mb（avg 后求和，mem 合计再 /1024）；
  net → connections（avg script：params._source?.data?.summary?.connections?.size()）；
  gpu → gpu_util / mem_mb（summary.avg_gpu_util / total_mem_used_bytes，mem /1048576）。

桶预算（拒绝在 Searcher 之前；timeBuckets = ceil((to-from)/interval)+1 含端点桶）：
  none：           timeBuckets × (1 + len(refs))
  job：            阶段1 terms（1 桶层）+ 阶段2 timeBuckets × (1 + topN)
  host：           阶段1 terms + 阶段2 timeBuckets × (1 + topN×(1 + avgRefsPerHost))，
                   avgRefsPerHost 保守取 len(refs)
  任一上界 > 65536（ES 默认，生产值实施时复核）→ 400 INVALID_REQUEST
```

- [ ] **Step 1: 写失败测试**（①**配对隔离反例**：alice refs=[(tagA,1),(tagB,2)]，回放含 (tagA,2)/(tagB,1) 文档，断言不计入且查询体是配对嵌套结构；②空 refs 不发查询；③**采样密度不变性**：固定资源值下每桶 1/2/6 文档结果一致；④双 tag 同 ID（100%/200%）：none=300%、同 host=300%、job 模式两条线；⑤none 模式 21 作业×100% → 2100%（不截断）；⑥**两阶段固定集合与 null 契约**：TopN=1 两桶 doc_count 冠军不同（A 桶 1、B 桶 2），阶段 1 只取整窗冠军、阶段 2 输出该 key 的完整曲线；**入选固定 key** 构造连续三桶「有值 100 / 无样本 / 实测零」，断言真实 HTTP JSON 为 `[100,null,0]`、API 解包与 composable 转换原样保留（不得 `?? 0`）、LinePanel 收到的序列仍为 `[100,null,0]` 且中间断线；未入选 key 不出现在响应中；⑦预算与参数校验拒绝且 Searcher 调用次数 0（恰好阈值、非整分钟 from/to、refs 去重后>1000、TopN=0/-1/51、反向窗口、窗>24h、interval 越界）；⑧mem/gpu 换算；⑨`data.timestamps`/`data.metrics` 真实序列化键断言。vizapi 层：401、参数白名单、fake timeseriesService）
- [ ] **Step 2–4:** FAIL → 实现 → PASS（两包 + race）
- [ ] **Step 5: 提交** — `feat(vizapi): 配对授权的集群聚合时序端点`

---

### Task 6: 前端 API 客户端与类型

**Files:**
- Modify: `frontend/src/api/types.ts`、`frontend/src/api/joblens.ts`
- Test: `frontend/src/api/__tests__/`

**Interfaces:**

```ts
export interface NameCount { name: string; count: number }
export interface ClusterOverview {
  total: number
  stats: { total: number; running: number; idle: number; holding: number; completed: number; other: number }
  by_job_type: NameCount[]; by_host: NameCount[]; by_group: NameCount[]
}
export interface JobLiveRow {
  job_id: string; cluster_tag: string; owner?: string; job_type?: string; group?: string; host?: string
  job_start_time?: string
  cpu_percent: number; mem_mb: number; connections: number; pid: string
  cpu_sample_time: string; net_sample_time: string
}
export interface ClusterTimeseries {
  timestamps: string[]
  metrics: Record<string, Record<string, (number | null)[]>> // null=该桶无样本（断线），非实测零
}
export async function fetchClusterOverview(clusterName: string, targetUsername?: string): Promise<ClusterOverview>
export async function fetchRunningJobsLive(clusterName: string, targetUsername?: string): Promise<JobLiveRow[]>
export async function fetchClusterTimeseries(params: {
  clusterName: string; collector: 'cpumem' | 'net' | 'gpu'; groupBy: 'none' | 'job' | 'host'
  from: string; to: string; interval?: string; topN?: number
}): Promise<ClusterTimeseries>
```

（**fixture 直接取 vizapi 测试的真实序列化 JSON**，保证 Go↔TS 契约同源；复合键 helper `jobKey(row) = JSON.stringify([row.cluster_tag, row.job_id])` 放 `types.ts` 导出）
- [ ] **Step 1–5:** 测试先行 → 实现 → PASS → 提交 `feat(frontend): 集群总览三端点 API 客户端`

---

### Task 7: useClusterOverview composable 与默认布局

**Files:**
- Create: `frontend/src/views/joblens/overview/composables/useClusterOverview.ts`、`defaultOverviewDashboard.ts`
- Test: 同目录 `__tests__/`

**Interfaces:**

```ts
export function useClusterOverview(clusterName: Ref<string>) {
  // overview: Ref<ClusterOverview | null>      // 30s
  // liveJobs: Ref<JobLiveRow[]>                // 30s（含基础字段与复合键）
  // tsPanels: Ref<Record<string, PanelData>>   // {timestamp, value}：
  //   'ts_cpu'(cpumem/none cpu_percent.total)  'ts_mem'(mem_mb.total)
  //   'ts_conn'(net/none connections.total)    'ts_cpu_by_host'(cpumem/host cpu_percent)
  //   'ts_gpu_util'(gpu/none gpu_util.total)   'ts_gpu_mem'(gpu/none mem_mb.total)
  // timeseriesRange: Ref<'1h'|'6h'|'24h'>      // 变更即重拉
  // start()/stop()  // 单定时器；页面隐藏暂停
}
export interface PanelData { timestamp: string[]; value: (number | null)[] | Record<string, (number | null)[]> }
export const DEFAULT_OVERVIEW_DASHBOARD: DashboardConfigV2
// 面板：jobtype 卡、dist_host、dist_group、ts_cpu、ts_mem、ts_conn、ts_cpu_by_host、
//       ts_gpu_util、ts_gpu_mem、jobs_table（type 'jobs'）
```

- [ ] **Step 1: 写失败测试**（fake api + fake timers：轮询节奏、形状转换、range 重拉、stop 停止、GPU 键存在且 collector=gpu）
- [ ] **Step 2–4:** FAIL → 实现（from/to 用 `domain/datetime`）→ PASS
- [ ] **Step 5: 提交** — `feat(frontend): 集群总览 composable 与默认布局`

---

### Task 8: OverviewPanelHost 与分布/卡片/表格面板

**Files:**
- Create: `frontend/src/views/joblens/overview/components/OverviewPanelHost.vue`、`DistributionPanel.vue`、`JobTypeCards.vue`、`JobsTablePanel.vue`、`panelRegistry.ts`（overview 专用：`distribution/jobtype/jobs` 新组件 + 复用 detail 的 `line/stat/text`）
- Test: `frontend/src/views/joblens/overview/components/__tests__/`

**Interfaces:**
- `OverviewPanelHost.vue` props `{panel, data, loading?}` 按 type 分发
- `DistributionPanel.vue` props `{data?: NameCount[]}` —— ECharts 水平条形（EchartsLine option 透传）；空态 `.overview-empty`
- `JobTypeCards.vue` props `{data?: NameCount[]}` —— 复用 stat-card 样式
- `JobsTablePanel.vue` props `{rows?: JobLiveRow[]}` —— el-table：Job ID/Owner/Type/Group/Host/开始时间/CPU%/Mem/连接/时长；**族有效性展示规则**：CPU%/Mem/PID 按 `cpu_sample_time` 非空显示（否则 `—`），连接按 `net_sample_time` 非空显示；时长 = `job_start_time`→now（`domain/datetime`）；无监视操作列
- [ ] **Step 1–5:** spec（分发、条形、空态、**四组 fixture：仅 net / 仅 cpumem / 双族 / 双无——缺失族显示 `—`，实测零显示 `0`**；复合键不冲突）→ 实现 → PASS → 提交 `feat(frontend): 总览面板组件`

---

### Task 9: overview 页面、路由与筛选条

**Files:**
- Create: `frontend/src/views/joblens/overview/index.vue`
- Modify: `frontend/src/router/index.ts`（一行）、`frontend/src/components/AppHeader.vue`（导航入口）
- Test: `frontend/src/views/joblens/overview/__tests__/index.spec.ts`

**Interfaces:**
- 页面 = 顶栏（cluster 下拉 + timeseriesRange 段选 + 「在作业列表中查看」跳转）→ JobStatsCards（import `joblist/components/JobStatsCards.vue`，props overview.stats）→ GridStackPanel readonly 默认布局；URL `?cluster=` 同步
- [ ] **Step 1–5:** 页面 spec → 实现 → PASS + `npm run build` → 提交 `feat(frontend): /joblens/overview 页面`

---

### Task 10: joblist 页 RunningJobTable 实时列（复合键合并）

**Files:**
- Modify: `frontend/src/views/joblens/joblist/index.vue`、`components/RunningJobTable.vue`
- Test: `frontend/src/views/joblens/joblist/components/__tests__/RunningJobTable.spec.ts`

**Interfaces:**
- joblist 页 30s 轮询 `running_jobs_live`，按复合键合并进现有行；**字段名适配**：现有 `query_job` 行键是 `jobId`（tag 为 Task 1 注入的 `_cluster_tag`），live 行键是 `job_id`/`cluster_tag`——

```ts
// 现有调度器行的复合键（字段名与 live 行不同，不得混用 jobKey）
const schedulerJobKey = (row: HtcJob & { _cluster_tag?: string }) =>
  JSON.stringify([row._cluster_tag, row.jobId])
const liveByKey = new Map(liveRows.map(row => [jobKey(row), row]))
// 查找：liveByKey.get(schedulerJobKey(job))
```

（fixture 必须用真实 `query_job` 行键（`jobId/_cluster_tag`）与真实 live 行键（`job_id/cluster_tag`），不得预统一字段名；**双 tag 同 ID 的两行分别合并到正确的调度器行**，CPU 不串行）新列 CPU%/Mem/连接/时长；族有效性规则同 Task 8；监视操作列行为不动
- [ ] **Step 1–5:** spec（有/无样本、**双 tag 同 ID 不串行**、着色）→ 实现 → PASS + 类型检查 → 提交 `feat(frontend): 作业表实时资源列`

---

### Task 11: 契约文档与全量验证

**Files:**
- Modify: `docs/contracts/http-api.md`（§1.1 追加三行）

```markdown
| 47 | GET /joblens/cluster_overview | cookie | Q: cluster_name*, target_username | 新 `ok({total,stats,by_job_type[],by_host[],by_group[]})`（授权范围快照统计与分布，top20；admin 未代查=全集群）|
| 48 | GET /joblens/running_jobs_live | cookie | Q: cluster_name*, target_username | 新 `ok({jobs:[{job_id,cluster_tag,owner,job_type,group,host,job_start_time,cpu_percent,mem_mb,connections,pid,cpu_sample_time,net_sample_time}]})`（RUNNING + 配对授权最新样本，≤500；族采样时间为空表示该族无样本）|
| 49 | GET /joblens/cluster_timeseries | cookie | Q: cluster_name*, collector, group_by, from*, to*, interval, top_n | 新 `ok({timestamps[],metrics})`（每作业桶内均值归约；(tag,jobid) 配对授权过滤；组合桶预算 ≤65536 超限 400）|
```

- [ ] **Step 1:** 契约增补
- [ ] **Step 2:** `go vet ./... && go test -race -short ./...` 与 `npm run test:unit && npm run build` 全绿
- [ ] **Step 3:** 手工联调清单（82.26 dev 栈）：① 各面板出数且与 joblist stats 一致；② **alice/bob 配对隔离实测**（含双 tag 同 ID 作业）；③ admin 三范围（全集群/本人/代查）；④ 24h 窗口响应时间与生产 `search.max_buckets` 复核；⑤ 族缺失退化展示（`—` vs `0`）
- [ ] **Step 4:** 提交 — `docs(contracts): 集群总览三端点契约`

## 后置清单（本期不做）

1. 状态时间线（#8，需快照存储）。
2. 维度筛选条（#9 完整形态：jobid/user/jobtype/group/host 下拉）。
3. 分布时序双联图（#5 时序联动；host 资源时序已含）。
4. 布局编辑器接入 overview uid（dashboards API 本期只读）。
5. jobtype/group 时序维度（需采集器写 jobtype 字段）。
6. CPU avg 独立口径（cpumem 无均值字段）。
7. GPU 数据有效性（节点 gpu.py 对 Ascend NPU 支持，真机确认）。
8. Grafana 供数桥（底座接缝 Task 1/2 可复用）。

## Self-Review 记录（v4）

- 第三轮评审 5 条落点：#1R3 时序分桶统一 filters 一 ref 一桶（Task 5 查询树 + ④ 双 tag 同 ID 300% 用例）、#2R3 joblist 消费端 `schedulerJobKey` 字段名适配（Task 10 + 真实键名 fixture）、#3R3 filters 结构消除内层 terms size 截断（Task 2 查询体）、#4R3 TSParams 补 TopN 与完整校验清单（Task 5 + ⑦ 用例组）、#5R3 TopN 两阶段固定集合（Task 5 查询树 + ⑥ 用例，无样本点 null 不补零）。
- 第二轮评审 8 条与第一轮 10 条的落点保留在 v3 记录与正文，未回退。
- 需求覆盖：范围声明逐项对应拆解 #1–#9，未覆盖项全部在后置清单。
- 已知风险：① Task 0 调度器全量查询能力与 `schedd`↔tag 映射是仅有的两个外部不确定点（三分支已定义，实施第一步验证）；② 65536 为 ES 默认，生产值未核验（联调 ④ 复核）；③ 两阶段 TopN 的阶段 1 terms 排序（doc_count）与固定集合语义已写明，host 内层 by_ref 桶数上界取保守值；④ filters 桶在 refs≤1000 时查询体体积可控（每 ref 约 120B，上限约 120KB，低于 ES http.max_content_length 默认 100MB）。
