# Grafana INK 面板供数桥（metrics bridge）实施规划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** JobLensSpectra 前端与 JobDetail 页不动；由后端把自家数据（调度器 + ES 采集器）组装成 Prometheus 指标输出，供 DCI Prometheus 抓取，使 dci-grafana 的 INK / INK Details 面板（现有前端）继续工作并逐步接管旧 exporter 管线。

**Architecture:** 后端新增 metrics bridge：后台采样器每 30s 取「调度器授权作业全量 + 运行中作业 ES 最新样本」，构建内存快照；`GET /api/v2/joblens/metrics`（bearer token 保护）以 Prometheus 文本 exposition 输出 9 个 gauge 序列。Prometheus 负责 PromQL 计算与历史存储，Grafana 面板只改 metric 名。自研 PromQL 子集引擎被否决（复杂度高、易错）；remote_write 被否决（协议复杂、无收益）。

**Tech Stack:** Go 1.27 标准库（手写 exposition 文本，不引 client_golang 依赖）、既有 `viz/jobs` 授权与缓存接缝、既有 `viz/monitor` Searcher 接缝。

**Spec:** 本文件内嵌（数据缺口对照表）。原始输入：Grafana 仪表盘 `dequ0pxht3ldsa`（INK）与 `ees9d46bplx4wf`（INK Details）的完整 JSON（datasource: Prometheus `fef6z432tg1dsd`）；JobDetail 部分确认不做（详情页已覆盖）。

## 数据缺口对照表（Grafana 消费 → JobLensSpectra 数据源 → 结论）

Grafana 面板消费 9 个 metric 序列，labels：`jobid, user, jobtype, group, host, pid, port`；API 能力：instant query、range query、`label_values(job_status, X)` 变量填充——后三者由 Prometheus 抓取后自动具备，无需实现。

| Grafana 序列 | JobLensSpectra 数据源 | 结论 |
|---|---|---|
| `job_status` | 调度器 classad `jobStatus`（IDLE/RUNNING/HOLDING/OTHER，`scheduler/provider.go:178`）映射回数值 1/2/5/0（对齐 Grafana 语义：1=QUEUE, 2=RUN, >3=HOLD） | ✅ 直接供 |
| `job_cpu_percent` | ES cpumem 最新样本 `data.summary.cpuPercent` | ✅ 直接供 |
| `job_cpu_avg` | cpumem 无均值字段；输出同 `cpuPercent` | ⚠️ 同值近似（面板 CPU avg 曲线与 CPU 重合，文档注明口径） |
| `job_mem_mb` | ES cpumem `data.summary.mem_rss_kb / 1024`（换算口径同采集器 Scale:1024） | ✅ 直接供 |
| `job_connection` | ES net 最新样本 `len(data.summary.connections)`（连接数） | ⚠️ 语义近似：Grafana 原义是状态枚举（0=Not LISTEN/1=LISTEN/2=ESTABLISHED），net 采集器无监听状态。表格 Connection 列需把 value mapping 改为计数着色；热力图 `max_over_time(...)>0` 逻辑兼容 |
| `job_runtime_seconds` | `now − jobStartTime`（classad，RUNNING/HOLDING 才有 jobStartTime；面板只在 status==2 展示） | ✅ 推导供 |
| `job_npu_aicore_percent` | ES gpu 最新样本 `summary.avg_gpu_util` | ⚠️ 语义近似映射；**前提是节点侧 gpu.py 支持 Ascend NPU 且 NPU 节点部署了采集器——本仓无法确认，见联调确认项** |
| `job_npu_hbm_used_mb` | ES gpu `summary.total_mem_used_bytes / 1048576` | 同上 |
| `job_npu_hbm_total_mb` | ES gpu `summary.total_gpu_mem_bytes / 1048576` | 同上 |
| label `pid` | ES cpumem `data.process_data[].pid`（取最小存活 pid；无则空串。`viz/share/guide_test.go:235` 证实该字段存在） | ⚠️ 尽力供 |
| label `port` | 无数据源（net connections 条目仅 send_rate/recv_rate，`collectors/sum_connections.go`） | ❌ 输出空串，建议面板删 Port 列 |

**metric 命名**：输出带 `joblens_` 前缀（`joblens_job_status` 等）。DCI Prometheus 上已存在旧 exporter 的同名 `job_*` 序列（hanx_test 面板正在消费），不加前缀两组序列会并存导致 `count()` 重复计数。Grafana 面板侧做一次性 metric 名替换（面板 JSON 中 9 个名字 `job_` → `joblens_job_`，非本仓代码）；旧 exporter 下线后可选回收原名，不在本计划内。

## Global Constraints

- 前端（Vue）零改动；JobDetail 相关零改动。
- 认证 fail-closed：metrics 端点要求 `Authorization: Bearer <JOBLENS_METRICS_TOKEN>`；环境变量未配置时端点注册即禁用（404），不提供匿名输出。Prometheus `scrape_config.authorization.credentials` 配同一 token。
- 采样器以 admin 视角拉全量（Grafana 面板即全集群视图）；不落盘、不加新存储表，快照只在内存。
- 单集群假设：v1 只输出配置的 `JOBLENS_METRICS_CLUSTER`（默认取 clusters 列表第一个；INK 部署即单集群），多集群留待需要时扩展。
- Go：`gofmt`、注释中文、`go vet ./... && go test -race -short ./...` 全绿；测试用可替换接缝隔离调度器/ES，不连生产。
- 不引入新 Go 依赖；提交信息 `type(scope): 中文描述`。
- ES 精确匹配一律 `job_info.NativeJobID.keyword`（text 类型，生产索引已核实）。

---

### Task 1: viz/jobs 全量作业接缝 AllJobs

**Files:**
- Modify: `backend/internal/viz/jobs/service.go`（QueryJobs 抽出全量获取路径共用）
- Test: `backend/internal/viz/jobs/service_test.go`（追加）

**Interfaces:**
- Consumes: `Service.ResolveCluster`、`Service.QueryUserJobs`（可替换接缝）、`BuildCacheKey`、`s.jobCache`
- Produces: `func (s *Service) AllJobs(ctx context.Context, clusterName, username string, groups []string) (all []map[string]any, partial bool, err error)` — 与 QueryJobs 同缓存键、同缓存语义的全量授权作业列表

- [ ] **Step 1: 写失败测试**

```go
func TestAllJobsUsesCacheAndSeam(t *testing.T) {
	s := NewService(nil, nil, nil)
	calls := 0
	s.QueryUserJobs = func(ctx context.Context, rc *ResolvedCluster, username string, groups []string) ([]map[string]any, bool, error) {
		calls++
		return []map[string]any{{"jobId": "1.0", "jobStatus": "RUNNING"}}, false, nil
	}
	s.ResolveFunc = func(name string) (*ResolvedCluster, error) { return &ResolvedCluster{Name: name}, nil }
	all1, partial, err := s.AllJobs(context.Background(), "c", "alice", []string{"g"})
	if err != nil || partial || len(all1) != 1 {
		t.Fatalf("first: %v %v %v", all1, partial, err)
	}
	all2, _, _ := s.AllJobs(context.Background(), "c", "alice", []string{"g"})
	if calls != 1 || len(all2) != 1 {
		t.Fatalf("第二次应命中缓存：calls=%d", calls)
	}
}
```

- [ ] **Step 2: 确认失败** — `cd backend && go test ./internal/viz/jobs/ -run TestAllJobs -v` → FAIL（未定义）
- [ ] **Step 3: 最小实现**——在 `service.go` 实现 `AllJobs`（ResolveCluster → `BuildCacheKey(rc.Name, username, groups)` → 命中 `s.jobCache.Get` 返回；未命中走 `s.QueryUserJobs` 后 `s.jobCache.Set`），并把 `QueryJobs` 内对应三段替换为调用 `AllJobs`（行为逐字节不变，全量回归确认）
- [ ] **Step 4: 确认通过** — `cd backend && go test ./internal/viz/jobs/ -v` → PASS
- [ ] **Step 5: 提交** — `feat(jobs): AllJobs 全量授权作业接缝`

---

### Task 2: monitor 运行中作业实时样本 LatestByJobs

**Files:**
- Create: `backend/internal/viz/monitor/latest.go`
- Test: `backend/internal/viz/monitor/latest_test.go`

**Interfaces:**
- Consumes: `Service.searcherFor`（`SearcherForFunc` 接缝，`service.go:105`）、`repository.SearchResult`
- Produces:
  - `type JobLive struct { JobID string; CPUPercent float64; MemMB float64; Connections int; PID string; SampleTime string }`
  - `func (s *Service) LatestByJobs(ctx context.Context, rc *jobs.ResolvedCluster, jobIDs []string) ([]JobLive, error)` — cpumem/net 两个索引族各一次查询，10 分钟窗口内每 job 最新样本

- [ ] **Step 1: 写失败测试**（fake Searcher 回放固定聚合 JSON；断言：CPU/Mem/连接数/PID 解析正确、查询体 terms 用 `.keyword` 字段、routing 为空串、空 jobIDs 返回空切片不发起查询）

```go
// 查询体（两个索引族同一构造函数）：
// {"size":0,"query":{"bool":{"filter":[
//   {"terms":{"job_info.NativeJobID.keyword":["21601.0"]}},
//   {"range":{"@timestamp":{"gte":"now-10m"}}}]}},
//  "aggs":{"by_job":{"terms":{"field":"job_info.NativeJobID.keyword","size":500},
//    "aggs":{"latest":{"top_hits":{"size":1,
//      "sort":[{"@timestamp":{"order":"desc"}}],
//      "_source":["@timestamp","data.summary.cpuPercent","data.summary.mem_rss_kb",
//                 "data.summary.connections","data.process_data.pid"]}}}}}}
// cpumem 回放样本 _source：{"@timestamp":"2026-11-03T10:00:00Z",
//   "data":{"summary":{"cpuPercent":250,"mem_rss_kb":2048},
//           "process_data":[{"pid":4321,"cpuPercent":100},{"pid":4320}]}}
//   → JobLive{JobID:"21601.0", CPUPercent:250, MemMB:2, PID:"4320"(最小), SampleTime:"..."}
// net 回放样本 summary.connections 长度 2 → Connections:2
```

- [ ] **Step 2: 确认失败** — `cd backend && go test ./internal/viz/monitor/ -run TestLatestByJobs -v` → FAIL
- [ ] **Step 3: 最小实现** `latest.go`：`latestByJobsQuery(jobIDs)` 构造上述查询体；`LatestByJobs` 先 `s.searcherFor(rc.Name)`，依次 Search `["cpumem_collector_*"]` 与 `["net_collector_*"]`（routing 空串），把聚合解析为按 jobIDs 顺序的 `[]JobLive`（聚合结构体完整定义在实现中：`Aggregations.ByJob.Buckets[].Latest.Hits.Hits[]._source`；mem 换算 `/1024`；PID 取 `process_data[].pid` 最小值；两族样本按 `@timestamp` 较新者覆盖）
- [ ] **Step 4: 确认通过** — 同 Step 2 路径 → PASS
- [ ] **Step 5: 提交** — `feat(monitor): 运行中作业最新实时样本查询`

---

### Task 3: metricsbridge 采样器与 exposition

**Files:**
- Create: `backend/internal/metricsbridge/sampler.go`
- Create: `backend/internal/metricsbridge/exposition.go`
- Test: `backend/internal/metricsbridge/sampler_test.go`、`exposition_test.go`

**Interfaces:**
- Consumes: Task 1 `jobs.AllJobs`、Task 2 `monitor.LatestByJobs`、`jobs.ResolvedCluster`
- Produces:
  - `type Snapshot struct { GeneratedAt time.Time; Jobs []Series }`
  - `type Series struct { JobID, User, JobType, Group, Host, PID string; Status int; CPUPercent, MemMB float64; Connections int; RuntimeSeconds float64; GpuUtilPercent, GpuMemUsedMB, GpuMemTotalMB float64; HasGpu bool }`
  - `type Sampler struct { ... }`；`func NewSampler(jobs AllJobsFunc, live LiveFunc, resolve ResolveFunc, cluster string) *Sampler`；`func (s *Sampler) Snapshot() Snapshot`（读锁拷贝）；`func (s *Sampler) Refresh(ctx context.Context) error`
  - 接缝类型：`type AllJobsFunc func(ctx, cluster, username string, groups []string) ([]map[string]any, bool, error)`、`type LiveFunc func(ctx, rc *jobs.ResolvedCluster, jobIDs []string) ([]monitor.JobLive, error)`——测试注入 fake，生产在 main.go 绑定真实服务
  - `func WriteExposition(w io.Writer, snap Snapshot) error` — 文本格式输出

- [ ] **Step 1: 写失败测试**（sampler_test：注入 fake AllJobs 返回 2 RUNNING + 1 IDLE，fake Live 返回其中一个的样本 → 断言 Series 状态映射（IDLE→1/RUNNING→2/HOLDING→5/OTHER→0）、RuntimeSeconds = now−jobStartTime、无样本 RUNNING 作业 CPUPercent=0；exposition_test：golden 字符串逐行比对输出——

```text
# HELP joblens_job_status HTCondor job status: 1=IDLE(QUEUE) 2=RUNNING 5=HOLDING 0=OTHER
# TYPE joblens_job_status gauge
joblens_job_status{jobid="1.0",user="alice",jobtype="jupyter",group="juno",host="node01",pid="4320",port=""} 2
# HELP joblens_job_cpu_percent Job CPU percent (latest cpumem sample)
# TYPE joblens_job_cpu_percent gauge
joblens_job_cpu_percent{jobid="1.0",...} 250
...
```

格式规则：labels 恒 7 个（值转义 `\` `"` `\n`；空值输出空串）；数值 `strconv.FormatFloat(v, 'g', -1, 64)`；无 GPU 的作业不输出 gpu 三序列行）
- [ ] **Step 2: 确认失败** — `cd backend && go test ./internal/metricsbridge/ -v` → FAIL
- [ ] **Step 3: 最小实现**（sampler：Refresh 用 `AllJobs`（admin 视角，groups=nil）过滤 RUNNING → 抽 jobID（≤500，按 jobStartTime 降序保最新）→ `LiveFunc` 取样本 → 组装 Series 存 `atomic.Pointer[Snapshot]`；exposition：按 metric 顺序写 HELP/TYPE + 各 Series 行）
- [ ] **Step 4: 确认通过** → PASS
- [ ] **Step 5: 提交** — `feat(metricsbridge): 作业指标采样器与 exposition 输出`

---

### Task 4: HTTP 端点与 main.go 接线

**Files:**
- Create: `backend/internal/metricsbridge/handler.go`
- Modify: `backend/cmd/joblens/main.go`（构建 Sampler、启动后台循环、注册路由）
- Test: `backend/internal/metricsbridge/handler_test.go`

**Interfaces:**
- Consumes: Task 3 Sampler/WriteExposition；`config.Config` 新键 `JOBLENS_METRICS_TOKEN`、`JOBLENS_METRICS_CLUSTER`、`JOBLENS_METRICS_INTERVAL`（默认 30s，`config` 包对齐现有环境变量解析模式）
- Produces: `GET /api/v2/joblens/metrics` — bearer token 校验（`Authorization: Bearer <token>`，`crypto/subtle.ConstantTimeCompare`）；token 未配置 → 路由不注册；校验失败 → 401 平铺 `{"error":"unauthorized"}`；成功 → 200 `Content-Type: text/plain; version=0.0.4; charset=utf-8`，body 为 exposition。路由挂载点与鉴权中间件的豁免对齐：该端点自带 token 校验，不走 session 中间件（挂载顺序在 main.go 中 session 中间件作用域之外，或按现有路由分组方式实现豁免）

- [ ] **Step 1: 写失败测试**（无 token 配置 → 路由不存在 404；token 不匹配 → 401；匹配 → 200 + Content-Type + body 含 `joblens_job_status`）
- [ ] **Step 2: 确认失败** — `go test ./internal/metricsbridge/ -run TestHandler -v` → FAIL
- [ ] **Step 3: 最小实现**（handler.go：`func Register(rg *gin.RouterGroup, snap SnapshotReader, token string)`；main.go：token 非空时构建 `Sampler`，`go` 后台 `ticker.Refresh` 循环（panic recover + 日志，对齐仓库日志中文风格），注册路由）
- [ ] **Step 4: 确认通过** + `go vet ./...`
- [ ] **Step 5: 提交** — `feat(metricsbridge): /metrics 供数端点与后台采样`

---

### Task 5: 契约文档与部署/联调清单

**Files:**
- Modify: `docs/contracts/http-api.md`（路由总表追加一行 + v2 注记一句）

- [ ] **Step 1: 契约增补**

```markdown
| 49 | GET /joblens/metrics | bearer | H: `Authorization: Bearer <JOBLENS_METRICS_TOKEN>`；token 未配置则端点不存在 | Prometheus 文本 exposition（`joblens_job_*` 9 序列）；非 envelope 平铺 401 |
```

- [ ] **Step 2: 部署与联调清单**（写入规划尾注，执行人按序核对）
  1. 生产栈注入 `JOBLENS_METRICS_TOKEN`（随机 32+ 字节）与 `JOBLENS_METRICS_CLUSTER=<INK 集群名>`。
  2. DCI Prometheus 追加 scrape job（`metrics_path: /api/v2/joblens/metrics`，`authorization.credentials` 同 token，`scrape_interval: 30s`）——运维操作，需 DCI Grafana/Prometheus 管理员（hanx_test 目录属主或 admin）配合。
  3. Grafana 面板 metric 名替换：两个仪表盘 JSON 中 `job_status`/`job_cpu_percent`/`job_cpu_avg`/`job_mem_mb`/`job_connection`/`job_runtime_seconds`/`job_npu_aicore_percent`/`job_npu_hbm_used_mb`/`job_npu_hbm_total_mb` → 加 `joblens_` 前缀；label 名不变。INK 总览面板另改两处：Job Table 的 Connection 列 value mapping 改为计数着色（0=红「无连接」，>0=绿）、删除 Port 列；变量 `total` 的正则同步核对。**Status Detail 状态时间线面板无需额外后端工作**：Prometheus 抓取历史即状态快照存储，`joblens_job_status` 的 range 数据直接驱动该面板（作业结束、序列消失后时间线自然收尾）。
  4. **真机确认项 A（NPU）**：INK 的 NPU 节点上 gpu.py 是否支持 Ascend（npu-smi）且 NPU 作业有 gpu 索引文档——决定 GPU Jobs 区两个面板是否有数据；若不支持，GPU 区面板保留但为空，或后续由节点侧采集器补 NPU 能力（节点采集器不在本仓）。
  5. **真机确认项 B（pid）**：抽查生产 cpumem 文档 `data.process_data[].pid` 稳定存在（admin 采样接口即可验证）；缺失则 pid label 输出空串。
  6. 迁移收尾（另行协调，不在本计划）：确认新管线稳定后下线旧 job exporter，可选回收 `job_*` 原名。

- [ ] **Step 3: 提交** — `docs(contracts): joblens metrics 供数端点契约`

---

### Task 6: 全量验证

- [ ] **Step 1:** `cd backend && go vet ./... && go test -race -short ./...` → 全绿
- [ ] **Step 2:** 本地起栈（`docker compose up -d --build`）或 82.26 dev 栈，配 token 后 `curl -H "Authorization: Bearer $T" localhost:8092/api/v2/joblens/metrics | head`，核对序列行与真实作业数一致（对照 `query_job` admin 结果）
- [ ] **Step 3:** 用 `promtool check metrics`（或本地临时 Prometheus）验证 exposition 格式合法
- [ ] **Step 4:** 提交验证记录到状态文档（如需）并汇总真机确认项 A/B 结果

## Self-Review 记录

- Spec 覆盖：缺口表 10 行中 8 行由 Task 3 Series 直接产出，port（空串）与 NPU（外部确认项 A）显式声明，无静默缺口。
- 类型一致性：`Series`/`JobLive`/`AllJobsFunc`/`LiveFunc` 在 Task 1/2/3 间签名对齐；`joblens_` 前缀在 exposition 与面板替换清单一致。
- 已知取舍：`job_cpu_avg` 同值近似、`job_connection` 计数近似（两处面板口径变化已列入 Task 5 替换清单）；旧 exporter 并存期用 `joblens_` 前缀隔离。
