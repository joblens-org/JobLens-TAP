# JobLens Go 合并 Phase 2 详细执行计划：detail 管线 + 路径合并

> **For agentic workers:** REQUIRED SUB-SKILL: 使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐任务执行。步骤用 `- [ ]` 跟踪。
> 上游方案：`docs/superpowers/plans/2026-09-18-joblens-go-merge.md` §7；POC 结论：`docs/performance/go-merge-poc.md`。
> 代码仓库：`/home/nowzycc/code/JobLensSpectra`（本仓 monorepo；**Go 代码在 `backend/`**）——下称 `$TAP` 指 `/home/nowzycc/code/JobLensSpectra/backend`；Python 移植源：`/home/nowzycc/code/joblens_front/backend`（下称 `$PY`；本仓快照 `legacy/backend/`）。


> **执行状态总览（2026-09-18 全部落地，`internal/detail` 122 用例 -race 全绿）**
> - Task 1–11 全部完成：协议/模型/帧/打包、降采样/稀疏树/元数据/查询、epoch 桶累加器、
>   分支规划、单图单遍管线（raw/bucket 双车道）、编排/多 cluster 聚合、单查询双 agg（service `dualagg.go`）；
> - Task 12 核心完成：**golden 26/26 逐帧回放通过**（`golden_test.go`，归一化 deep-equal）；
> - **真实数据跨实现对拍已完成**（`docs/performance/phase2-realdiff.md`）：经生产 TAP 网关取真实记录
>   （无需 ES 直连凭据），Go/Python 同输入回放并比对——5 用例全部一致（cpu/mem/io auto 1h、io raw 1h
>   1495 帧、cpu 6h、fsmeta 1h、fsmeta 6h 宽图 48MB），并暴露修复 2 个真实缺陷（`+0800` 时区、
>   pid 数值键科学计数法）；管线耗时：6h 宽图 1.37s（计划目标 ≤8s）、io raw 1h 311ms；
> - 未完成（依赖 Phase 3 / 环境）：**HTTP 级** difftest 真双跑（需 `vizapi` 详情流端点）、
>   前端 Playwright（需 `cmd/joblens`）、并发 4/429/RSS、多 tag 并行车道（Task 10 feature flag）；
>   严格逐帧在 fsmeta 大批次下存在批次边界差异（契约：批次为内部概念，已用语义模式钉死数据等价）；
> - golden 暴露并修复的跨语言顺序语义：histogram series/detail identity 插入序、作业级 SUM zip 截断宽度、
>   raw gauge/tree/dirty 插入序、ChartRequest.OutputOrder —— 全部以测试钉死。

**Goal:** 把 Python 详情流 v2 管线（~3.5k 行，20 个模块）以 Go 重写为 `internal/detail`，输出帧与 Python 逐字节等价；同时完成路径合并优化（并发分页/预取、单查询双 agg、多 tag 并行、单层预算/游标、长窗口字节预算替代）。

**Architecture:** `internal/detail` 只依赖 `internal/service`（进程内流，POC 已建）与 `internal/collectors`/`internal/model`；自底向上移植：纯函数（协议/模型/帧/打包）→ 数据结构（桶/稀疏树/降采样）→ 管线（单图 → 主编排 → 多 cluster）→ 优化项 → 对拍。

**Tech Stack:** Go 1.25 / iter.Seq2 / errgroup（TAP 已在 go.mod 间接依赖，需显式引入 `golang.org/x/sync`）/ POC 的 fake ES 与共享 PIT / 35MB fixtures + golden 帧回放。

**前置状态**：Phase 1 完成；POC（`StreamRawInProc`、`SharedPITPager`、fake ES、poc-stream）已提交。本计划将 POC 代码正式化吸收（`SharedPITPager` 顺序轮询 → 并发预取；`StreamRawInProc` 并入上游层）。

**核心约束（红线，逐任务验收）**：`PROTOCOL_VERSION=2` additive-only；每图累加器单遍语义；每桶恰好一次；预算超限发 `error` 帧而非静默丢数据；`covered_until` 语义（尾桶起点 / 查询 `to`）；`test_detail_*` 断言意图必须移植（不得用 mock 掩盖）。

---

## 文件映射总表

| Go 文件（`internal/detail/`） | Python 源 | 行数 | 依赖 |
|---|---|---|---|
| `models.go` | `detail_models.py` | 100 | fields |
| `protocol.go` | `detail_protocol.py` | 43 | — |
| `fields.go` | `detail_fields.py` | 28 | — |
| `frames.go` | `detail_frames.py` | 114 | — |
| `packing.go` | `detail_packing.py` | 60 | frames |
| `downsample.go` | `detail_downsample.py` | 110 | — |
| `sparse.go` | `detail_sparse.py` | 285 | frames/downsample |
| `buckets.go` | `detail_buckets.py` | 405 | frames |
| `metadata.go` | `detail_metadata.py` | 49 | models/protocol |
| `query.go` | `detail_query.py` | 17 | fields/models |
| `upstream.go` | POC `stream_shared_pit.go` 正式化 + `tap/stream_config` 预算语义 | 新增 | service |
| `collectors.go` | `detail_collectors.py` | 277 | upstream/fields/models |
| `pipeline.go` | `stream_detail.py` L60–890（ChartPipeline 全部） | ~830 | 其余全部 |
| `stream.go` | `stream_detail.py` L916–1048（detail_stream） | 133 | pipeline/collectors |
| `aggregation.go` | `detail_aggregation.py` | 69 | stream |
| `timeseries.go` | `detail_timeseries.py` | 146 | upstream/buckets |

> **不移植（显式排除）**：`detail_raw_scalar.py`、`detail_extrema.py`（标注"未接线旁支"，无生产调用点，仅彼此/测试引用）、`stream_sampling.py`（仅测试引用）。验收时不得作为漏项。

测试映射（Python → Go）：

| Python 测试 | Go 测试 |
|---|---|
| `test_detail_protocol_v2.py` | `protocol_test.go` |
| `test_detail_budget_regression.py`、`test_memory_units.py` | `frames_test.go` |
| `test_detail_downsample.py` | `downsample_test.go` |
| `test_detail_sparse.py`、`test_detail_sparse_contract.py` | `sparse_test.go` |
| `test_detail_buckets.py` | `buckets_test.go` |
| `test_stream_pipeline_v2.py`(657)、`test_detail_watermark.py`、`test_detail_global_axis.py`、`test_detail_tag_identity.py`、`test_detail_fixed_groups.py` | `pipeline_test.go` |
| `test_detail_early_http.py`、`test_detail_early_snapshot.py`、`test_detail_mixed_regression.py`、`test_detail_replace_frames.py`、`test_detail_query_timezone.py` | `pipeline_frames_test.go` |
| `test_detail_collectors_parallel.py`、`test_detail_collectors_http.py` | `collectors_test.go` |
| `test_detail_timeseries.py` | `timeseries_test.go` |
| `test_stream_http.py`、`test_stream_integration_contract.py`、`test_stream_eof.py`、`test_stream_remaining.py`、`test_stream_scalar_missing.py`、`test_stream_transform.py` | `stream_test.go` |
| `fixtures/detail_v1/*.ndjson`（35MB） | `golden_test.go`（回放比较） |

> 移植纪律：Python 测试依赖 mock/anyio/httpx 的部分改为「fake ES（POC 已有）+ 内联断言」；断言意图逐条保留，禁止用扩白名单掩盖差异。

---

## Task 1: 协议、模型与字段表（纯函数）

**Files:**
- Create: `$TAP/internal/detail/protocol.go`、`fields.go`、`models.go`
- Test: `$TAP/internal/detail/protocol_test.go`、`models_test.go`

移植源：`$PY/services/detail_protocol.py`、`detail_fields.py`、`detail_models.py`（`ChartRequest` 校验矩阵必须逐条对齐：outputs ⊆ FIELDS 且 section 与 registry 反查一致；`mode=bucket` 需正桶宽；`auto` 需桶宽+target_points；from<to；chart_id 非空）。

- [x] **Step 1.1: 写失败测试（协议常量 + ChartRequest 校验）**

```go
package detail

import "testing"

func TestProtocolConstants(t *testing.T) {
	if ProtocolVersion != 2 {
		t.Fatalf("PROTOCOL_VERSION=%d", ProtocolVersion)
	}
	if len(AggregationValues) != 3 {
		t.Fatalf("aggregation enum changed: %v", AggregationValues)
	}
}

func TestChartRequestValidation(t *testing.T) {
	ok := ChartRequest{ChartID: "c1", Outputs: map[string]string{"job_cpu": "resources"},
		From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", Mode: "raw"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.Outputs = map[string]string{"no_such_output": "resources"}
	if err := bad.Validate(); err == nil {
		t.Fatal("unknown output accepted")
	}
	autoNoWidth := ok
	autoNoWidth.Mode = "auto"
	if err := autoNoWidth.Validate(); err == nil {
		t.Fatal("auto without bucket_width/target_points accepted")
	}
}
```

- [x] **Step 1.2: 运行确认失败** — `cd $TAP && go test ./internal/detail -v` → FAIL（包不存在）
- [x] **Step 1.3: 实现** — `Fields` 表（28 行，逐条对照 `detail_fields.py`）；`ChartRequest.Validate` 复刻 pydantic 校验顺序与错误字符串（`unknown_output:` / `unknown_section:` / `invalid_time_window` / `bucket_mode_requires_positive_width` / `auto_mode_requires_width_and_points`）；`RawPoint` 保留 `data` 为 `map[string]any`，`Instant()` 解析 ISO（含 `Z`）。
- [x] **Step 1.4: 运行通过并提交**

```bash
git add internal/detail/protocol.go internal/detail/fields.go internal/detail/models.go internal/detail/*_test.go
git commit -m "feat(detail): 协议常量/字段表/图级请求模型"
```

---

## Task 2: 帧、预算与补丁打包

**Files:**
- Create: `$TAP/internal/detail/frames.go`、`packing.go`
- Test: `$TAP/internal/detail/frames_test.go`、`packing_test.go`

移植源：`$PY/services/detail_frames.py`、`detail_packing.py`。
关键常量：`FrameBytes=256*1024`、`OutboundBytes=128*1024*1024`、`TerminalBytes=FrameBytes`；`StateBudget{paths:200000, cells:1000000, stateBytes:32MiB}`（env 可覆盖：`JOBLENS_STREAM_STATE_BYTES` 默认 64MiB 对齐现行部署）。

- [x] **Step 2.1: 写失败测试（预算边界 + 帧切分 + 打包合并）**

```go
func TestOutboundBudgetTerminalReserve(t *testing.T) {
	b := &OutboundBudget{}
	if _, err := b.Accept(make([]byte, FrameBytes+1)); err == nil {
		t.Fatal("frame over FRAME_BYTES accepted")
	}
	big := make([]byte, FrameBytes)
	for i := 0; i < OutboundBytes/FrameBytes-2; i++ {
		if _, err := b.Accept(big); err != nil {
			t.Fatalf("unexpected budget error at %d: %v", i, err)
		}
	}
}

func TestSectionFramesSplitIndivisible(t *testing.T) {
	payload := map[string]any{"timestamp": []any{"t1", "t2", "t3", "t4"},
		"value": []any{1, 2, 3, 4}}
	data := map[string]any{"output": "job_cpu", "payload": payload}
	frames := sectionFrames(data, nil)
	if len(frames) == 0 {
		t.Fatal("no frames")
	}
}

func TestPackedSectionsMergesCompatiblePatches(t *testing.T) {
	header := map[string]any{"output": "job_io", "section": "io"}
	patches := []map[string]any{
		{"timestamp": []any{"t1"}, "fileIO": map[string]any{"a": 1}},
		{"timestamp": []any{"t2"}, "fileIO": map[string]any{"b": 2}},
	}
	got := packedSections(header, patches)
	if len(got) != 1 {
		t.Fatalf("frames=%d, want merged 1", len(got))
	}
}
```

- [x] **Step 2.2: 运行确认失败**
- [x] **Step 2.3: 实现** — `line(kind, data)` 必须与 Python 完全同形：`json.dumps({"type":kind,"data":data}, ensure_ascii=False, separators=(",",":"))+"\n"`；Go 用 `json.Encoder` + `SetEscapeHTML(false)` 并**手工控制分隔符**（`encoding/json` 默认紧凑格式无空格，但 HTML 转义必须关闭，否则 `<`/`>`/`&` 与 Python 不一致——测试加包含这些字符的 payload）。`_pieces` 切分规则逐条移植（value/summary 共享轴、paths 特例、`detail_indivisible_value`）。
- [x] **Step 2.4: 运行通过并提交** — `feat(detail): 帧/预算/补丁打包（字节与帧网格式对齐 Python）`

---

## Task 3: 降采样与稀疏树

**Files:**
- Create: `$TAP/internal/detail/downsample.go`、`sparse.go`
- Test: `$TAP/internal/detail/downsample_test.go`、`sparse_test.go`

移植源：`$PY/services/detail_downsample.py`（`bucketIndex` 边界夹取、`bucketTimestamps`、`leafKind` 的静态/时序分派表）、`detail_sparse.py`（`Cell`/`Leaf` 二分插入、`assign`、`SparseDetailTree.add/advance/patches(final)`、`estimateLeafBytes` 类型化估算）。

- [x] **Step 3.1: 写失败测试**

```go
func TestBucketIndexClamp(t *testing.T) {
	if got := BucketIndex(0, 0, 10, 5); got != 0 {
		t.Fatalf("got %d", got)
	}
	if got := BucketIndex(20, 0, 10, 5); got != 4 {
		t.Fatalf("clamp got %d", got)
	}
}

func TestLeafKindDispatch(t *testing.T) {
	cases := map[string]string{
		"paths": "static", "alive": "last", "read_hist": "histogram",
		"rchar": "counter", "cpu": "gauge",
	}
	for key, want := range cases {
		if got := LeafKind(key, nil); got != want {
			t.Fatalf("%s: got %s want %s", key, got, want)
		}
	}
}

func TestSparseTreeDirtyPatchesOnly(t *testing.T) {
	b := &StateBudget{}
	tree := NewSparseDetailTree(Window{Start: 0, End: 100}, 10, b)
	// t=5 → index 0；t=95 → index 9；中间桶不发补丁
	tree.Add(5, map[string]any{"fileIO": map[string]any{"a": 1}})
	tree.Add(95, map[string]any{"fileIO": map[string]any{"b": 2}})
	patches := tree.Patches(false, false)
	if len(patches) != 1 {
		t.Fatalf("dirty patches=%d, want 1", len(patches))
	}
}
```

- [x] **Step 3.2–3.4: 实现并通过** — 树的核心不变量：`advance(index)` 只在观测到更晚桶时推进并合并旧桶；`patches(final=false)` 只发脏桶；`final=true` 发整网格。`estimateLeafBytes` 的字节估算与 Python 数值一致（`test_memory_units.py` 有精度用例）。
- [x] **Step 3.5: 提交** — `feat(detail): 窗口相对降采样与稀疏详情树`

---

## Task 4: epoch 桶累加器（最核心）

**Files:**
- Create: `$TAP/internal/detail/buckets.go`
- Test: `$TAP/internal/detail/buckets_test.go`（逐条移植 `$PY/tests/test_detail_buckets.py`）

移植源：`$PY/services/detail_buckets.py`（405 行）。必须逐字对齐的语义：
- `BucketAxis.bucket_id = ts_ms // width`（Go 整型除法对负数向零取整——**必须用 floor 实现**，测试覆盖负 ts）
- `MetricSpec` 四类 kind；`histogram_mode` 只能用于 histogram
- `add_value`：scalar/counter 桶内 min/max
- `add_histogram`：跨桶 `_series_last` 差分基线；同流同 ts 重复保留先到；桶内乱序 first/last 修正；不同行宽 `histogram_row_width_mismatch`；sum 模式按 ts 去重
- `set_histogram_predecessor`：仅 diff_then_sum；`ts >= 开放桶起点` 拒绝；更早注入忽略
- `add_detail`：按 identity 替换式 last-wins；size 计量
- 封存不变式（`_route`）：更旧桶 `ClosedBucketError`；越桶自动关闭；`tail/close/flush` 语义
- `_emit` 摘要形状：`{bucket_id, bucket_start, incomplete, metrics}`；直方图 `{value: 作业级行, series:{...}}`；`retained_cells/retained_bytes` 可观测性
- `_emit_histogram` 首桶三规则与负值钳 0、`sum` 模式

- [x] **Step 4.1: 写失败测试（移植 Python 用例的关键断言）**

```go
func TestDiffThenSumFirstBucketRules(t *testing.T) {
	acc := NewChartBucketAccumulator(NewBucketAxis(1000), []MetricSpec{{Name: "read_hist", Kind: "histogram"}})
	// 窗口前驱注入后，桶值 = last - predecessor
	acc.SetHistogramPredecessor("read_hist", Row{0, 10, 20}, 500, "h1")
	acc.AddHistogram(1200, "read_hist", Row{1, 12, 25}, "h1")
	summaries := acc.Flush()
	if len(summaries) != 1 {
		t.Fatalf("summaries=%d", len(summaries))
	}
	// metrics.read_hist.series["h1"] == [1,2,5]
}

func TestDiffThenSumSingleSampleWithoutPredecessorIsNull(t *testing.T) {
	acc := NewChartBucketAccumulator(NewBucketAxis(1000), []MetricSpec{{Name: "read_hist", Kind: "histogram"}})
	acc.AddHistogram(1200, "read_hist", Row{1, 12, 25}, "h1")
	summaries := acc.Flush()
	value := metricOf(summaries[0], "read_hist")
	if value != nil {
		t.Fatalf("single sample without predecessor must be null, got %v", value)
	}
}

func TestClosedBucketRejected(t *testing.T) {
	acc := NewChartBucketAccumulator(NewBucketAxis(1000), []MetricSpec{{Name: "v", Kind: "scalar"}})
	acc.AddValue(2200, "v", 1)
	acc.AddValue(1200, "v", 2) // 更旧桶
	if err := recoverClosedBucket(acc, 1200); err == nil {
		t.Fatal("expected closed bucket error")
	}
}

func TestNegativeDeltaClampedToZero(t *testing.T) { /* 计数器重置 → 0 而非负值 */ }
func TestMultiSeriesElementwiseSum(t *testing.T)  { /* 两 host 桶行逐元素 SUM，null 流跳过 */ }
func TestDetailLastWins(t *testing.T)             { /* 同 identity 更晚 ts 覆盖、同 ts 先到者保留 */ }
```

- [x] **Step 4.2–4.4: 实现并全量通过** — Run: `go test ./internal/detail -run 'TestDiff|TestBucket|TestClosed|TestDetailLast' -v -count=1`
- [x] **Step 4.5: 提交** — `feat(detail): epoch 桶累加器（diff-then-sum/last-wins/封存不变式）`

---

## Task 5: 元数据与查询参数

**Files:**
- Create: `$TAP/internal/detail/metadata.go`、`query.go`
- Test: `$TAP/internal/detail/metadata_test.go`

移植源：`$PY/services/detail_metadata.py`（meta 帧字段全量：`protocol_version/from/to/query_clusters/identity_schema/cluster_identity/snapshot_atomic=false/snapshot_scope/per_branch/sources/scalar_source/zero_policy/histogram_mode/bucket_width_ms/target_points`）、`detail_query.py`（`rawParameters`：lookback 下调 from、collector 反向解析、`data.` 前缀字段并集、`max_records`）。

- [x] **Step 5.1: 写失败测试** — meta 帧断言 `sources[output].source/zero_policy` 三态；`rawParameters` 的 lookback（since - lookback_seconds）与字段排序。
- [x] **Step 5.2–5.4: 实现并通过**，提交 `feat(detail): meta 帧与查询参数（lookback/字段并集）`

---

## Task 6: 上游正式化（并发分页/预取 + 单层预算）

**Files:**
- Modify: `$TAP/internal/service/stream_inproc.go`、`$TAP/internal/service/stream_shared_pit.go`（POC 代码正式化）
- Create: `$TAP/internal/detail/upstream.go`
- Test: `$TAP/internal/service/stream_shared_pit_test.go`（扩展）、`$TAP/internal/detail/upstream_test.go`

POC 现状 → 正式版要求：
1. **并发分页/预取**（POC 为顺序轮询，fs_metadata 181/1081 页时收益归零）：每分支一个 goroutine，`prefetch` 下一页与消费重叠（复用 TAP `startPITPrefetch` 的 channel-1 模式）；多分支并发度由 `BranchConcurrency` 控制。
2. **单层预算**：`Admission` 的记录/字节/流数预算并入 detail 语义（页大小按 registry 推荐值——POC 已验证）；删除 TAP HTTP 流式预算依赖。
3. **多 tag 并行**：`identity.cluster.split(",")` 的多个 tag 改为并行拉取、按 tag 顺序释放（feature flag `JOBLENS_DETAIL_PARALLEL_TAGS`，默认先关，帧序对拍通过后开放）。
4. **取消释放**：ctx 取消 → 所有分支 Close PIT、释放并发槽（现有 POC 测试模式扩展断言）。
5. **PIT 粒度/routing 冻结（本 Task 决策点，二选一，写入 `docs/contracts/stream-v2.md`）**：
   - **方案 A（推荐）**：按 `cluster_name` 共享一个 PIT（同 name 下所有 tag 一个快照），routing 传空（POC 已验证空 routing 数据正确；需补 ES took 对比确认分片裁剪影响可接受）；
   - **方案 B（保守）**：按 tag 各建 PIT、沿用 tag routing；§2.5 快照一致性按"同 tag 内"表述；
   - feature flag `JOBLENS_DETAIL_SHARED_PIT_TAGS`（默认方案 A，异常回退 B）；
   - 验收：≥2 个都有数据的 tag 的作业对拍（POC 未覆盖多 tag，见 go-merge §7 P2-0 口径修正）。
6. **`FullRange` 支持**：正式版 `BranchSpec`/上游接口需支持 `FullRange`（relay/share stream 依赖时间范围发现；无数据按空结果成功返回，对齐 TAP `NoDataError` 语义）。

- [x] **Step 6.1: 写失败测试（预取重叠 + 并发度 + 取消释放 + 多 tag 单快照）** — 2026-09-18 落地：`TestSharedPITPrefetchOverlap`/`TestSharedPITCancelReleasesAllBranches`/`TestSharedPITMultiTagSingleSnapshot`/`TestSharedPITPerBranchPageSize`（`internal/service/stream_shared_pit_test.go`）

```go
func TestSharedPITPrefetchOverlap(t *testing.T) {
	// fake ES 的 _search 记录调用时间；消费第二页时断言下一页已在途
}

func TestSharedPITCancelReleasesAllBranches(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	pager := openTwoBranchPager(t)
	_, _ = pager.Next(ctx)
	cancel()
	for i := 0; i < 4; i++ {
		if _, _, err := pager.Next(ctx); err != nil {
			break
		}
	}
	opens, closes, _ := fake.counts()
	if opens != 1 || closes != 1 {
		t.Fatalf("pit lifecycle opens=%d closes=%d", opens, closes)
	}
}

func TestSharedPITMultiTagSingleSnapshot(t *testing.T) {
	// ≥2 个有数据 tag：断言单 PIT、两 tag 数据完整、快照时间一致（方案 A/B 各自断言 PIT 数）
}
```

- [x] **Step 6.2–6.5: 实现并通过**（`-race`）— **P2-1 范围完成（2026-09-18）**：每分支 goroutine 并发预取（channel-1，与 TAP `startPITPrefetch` 同模式）、取消释放（ctx/提前退出 → PIT 恰好关闭一次）、多 tag 单快照（fake ES 层）、`FullRange` 字段、`BranchSpec` 正式化、`StreamRawInProc` 多分支版、`detail.RecordStream` 骨架与适配；决策写入 `docs/contracts/stream-v2.md` §12（方案 A：按 cluster_name 单 PIT、routing 空）。**单层预算已于 2026-09-18 接入**（`service.StreamBudget` + `detail.Admission`，见 Task 9 执行注记）。**剩余未完成项**：多 tag 并行车道（归 Task 10 aggregation）、真实 ES routing 对比与 ≥2 tag 生产对拍（Task 12）；并发调度未用 `errgroup`（改用 channel-1 预取模式）。提交：`perf(service): 共享 PIT 并发预取与取消释放` + `feat(detail): 进程内上游 RecordStream 骨架`

---

## Task 7: 分支规划与扇出

**Files:**
- Create: `$TAP/internal/detail/collectors.go`
- Test: `$TAP/internal/detail/collectors_test.go`（移植 `$PY/tests/test_detail_collectors_parallel.py`、`test_detail_collectors_http.py`）

移植源：`$PY/services/detail_collectors.py`。语义：`PlanBranches` 按 `(collector, from, to)` 合并字段并集、`chart_ids` 扇出；聚合分支（`source=timeseries`）单列；`CollectorMessages` 的合并契约（first meta wins、所有 Done 汇总为唯一聚合 Done：returned 求和 / complete 与 / failed_clusters 并集；上游 Error 是终态并取消兄弟分支；调用方取消级联）。

- [x] **Step 7.1: 写失败测试**

```go
func TestPlanBranchesMergesSameCollectorWindow(t *testing.T) {
	charts := []ChartRequest{cpuChart("c1"), cpuChart("c2"), ioChart("c3")}
	plans := PlanBranches(charts, "")
	if len(plans) != 2 {
		t.Fatalf("plans=%d, want 2 (cpu merged + io)", len(plans))
	}
	if len(plans[0].ChartIDs) != 2 {
		t.Fatalf("chart fan-out=%v", plans[0].ChartIDs)
	}
}

func TestCollectorMessagesAggregatesDone(t *testing.T) {
	// fake ES 两分支：断言唯一 done 的 returned/complete/failed_clusters 汇总
}
```

- [x] **Step 7.2–7.5: 实现并通过**，提交 `feat(detail): 分支规划与并发扇出`

---

## Task 8: 单图管线（ChartPipeline，最大单项）

**Files:**
- Create: `$TAP/internal/detail/pipeline.go`（拆 `pipeline.go` + `pipeline_stage.go` + `pipeline_raw.go`）
- Test: `$TAP/internal/detail/pipeline_test.go`、`pipeline_frames_test.go`

移植源：`$PY/services/stream_detail.py` L60–890。要点清单（逐条对照，不得省略）：
1. **入口** `Push`：`raw_order` 乱序拒绝（同 identity ts 必须非递增）、同 ts 去重先到、`entity_budget`、`lower/since` 窗口外样本只记直方图前驱、字节锁
2. **判定** `_buffer_prefix`：位置数 > target_points → bucket；`prefix_bytes >= chart_buffer_bytes` → raw 锁定（宽文档图）；判定后释放前缀
3. **bucket 车道**：`_feed_stage` 入 stage（标量/计数器/直方图/detail 四类，含 fsmeta `latency_hist` 按 `host\0op` 分流、GPU 特例）→ `_replay_stage`（前驱注入 → 按 `(bucket, ts)` 升序重放 → `flush`）→ `_emit_bucket_frames`（每 output 列组帧、`_row_bytes` 预计算、`_grow_batch` 切批、`mode=replace/merge`、`tail_incomplete`）
4. **raw 车道**：`_feed_raw`（GaugeSeries 分桶 min/max、`_strip_gauges` 后进 SparseDetailTree、`read_iops/write_iops` 置 null 键保留）→ `_emit_raw(final)`（批末只发脏桶切片；收尾整网格；`replace` 首帧 + 后续 `merge`；`aggregation=min/max` 两帧；树补丁走 `packed_sections`）
5. **covered_until**：无摘要 → `to`；尾桶终点 > `end` → `tail_incomplete` + 桶起点；否则 `to`
6. **状态预算**：`StateBudget` 预约（桶累加器、树、gauge），超限抛 `detail_state_budget`（error 帧）

- [x] **Step 8.1: 写失败测试（按车道分组）**

```go
func TestPipelineAutoSwitchesToBucket(t *testing.T) {
	p := NewChartPipeline(chartWith(targetPoints: 4, widthMS: 1000), "")
	for i := 0; i < 10; i++ { p.Push(pointAt(t0+int64(i)*1000, 1.0), nil, 0) }
	chunks := p.Finish()
	if p.Representation != RepresentationBucket { t.Fatal("want bucket") }
	assertFramesContain(chunks, `"representation":"bucket"`)
}

func TestPipelineWideDocLocksRaw(t *testing.T) { /* prefix_bytes 超限 → raw 锁定，不再切换 */ }
func TestPipelineRawDirtySlicesOnly(t *testing.T) { /* 批末只发变化桶，收尾整网格 */ }
func TestPipelineCoveredUntilTailIncomplete(t *testing.T) { /* 尾桶 covered_until=桶起点 + tail_incomplete */ }
func TestPipelineStateBudgetErrorOnHugeDetail(t *testing.T) { /* 超限 → detail_state_budget 错误 */ }
```

- [x] **Step 8.2–8.6: 实现并全量通过** — 该 Task 允许拆多个子提交（bucket 车道 / raw 车道 / 组帧），每个子提交带对应测试组。
- [x] **Step 8.7: 提交** — `feat(detail): 单图单遍管线（raw/bucket 双车道）`

---

## Task 9: 主编排与长窗口预算替代

**Files:**
- Create: `$TAP/internal/detail/stream.go`
- Test: `$TAP/internal/detail/stream_test.go`（移植 `$PY/tests/test_stream_*.py` 的断言意图）

移植源：`$PY/services/stream_detail.py` L916–1048。要点：图级扇出（`plan.chart_ids` → pipelines）、legacy 单图合成、`cluster` 参数覆盖、批级 `RAW_POINTS` 校验语义（只校验一次）、`OutboundBudget` 逐帧、meta/done 汇总（`resolution` 的 method/max_points(废弃保留)/outputs/representation/bucket_width_ms/target_points；`covered_until = min(covered)`；`done` 去掉 `cursor`）。

**长窗口字节预算替代**（P2-3 项）：进程内不再有 TAP 64MiB HTTP 流预算（POC 已验证 6h 基线被 `byte_limit` 截断、POC 可完整返回）。Go 版定义：
- 上限：`OutboundBudget`（默认 128MiB，`JOBLENS_DETAIL_OUTBOUND_BYTES` 可调）+ `StateBudget`；
- 超限行为：发 `error` 帧（`detail_outbound_budget` / `detail_state_budget`）而非截断；
- **对外行为变化（必须契约化）**：现状超 TAP 预算是 `truncated=true + complete=false` 的 done 帧（前端可渲染部分数据），合并后变为 error 帧（无部分数据形态）。需在 `docs/contracts/stream-v2.md` 记录并验证前端表现，E2E 绿 + 前端确认前不得切换默认；
- 验收：6h fs_metadata 场景完整返回且内存有界（RSS 报告）；同时记录全 tab 6h 是否触达 128MiB 出站预算及触发时的用户可见行为。

- [x] **Step 9.1: 写失败测试（done 汇总 + cluster 覆盖 + 超限错误帧）**
- [x] **Step 9.2–9.5: 实现并通过**，提交 `feat(detail): 详情流主编排与长窗口预算`

> **执行注记（2026-09-18）**：Task 9 的**单层预算体系已先行接入共享 PIT 预取与 detail 上游流**（Task 6 遗留项闭环）——
> `service.StreamBudget`（记录/字节跨分支共享记账，页级检查，超限页不交付，kind=`logical_request_budget`）；
> `detail.Admission`（total/agent/subject/cluster 四维并发准入，对齐 `stream_budget.py`，拒绝 429 `AdmissionError` + 交互余量语义）；
> `detail.UpstreamConfig` 接入 Budget/Admission/Identity（准入进出包住迭代器）；
> `config.VizConfig` 新增 `JOBLENS_STREAM_*` 字段（默认对齐 legacy：128MiB/100000/3/12-8-2-10，含 le=8 启动校验）；
> 契约增补 `docs/contracts/stream-v2.md` §7（记账口径差异：Go 用 ES 响应字节 vs Python 用 NDJSON 字节）。
> 测试：service 3 用例 + detail 6 用例 + config 2 用例，`-race` 全绿。
> **完整 Task 9 仍待执行**（主编排/图级扇出/done 汇总/OutboundBudget 错误帧/长窗口 6h 验收），依赖 Task 1–8 管线落地。

---

## Task 10: 多 cluster 聚合

**Files:**
- Create: `$TAP/internal/detail/aggregation.go`
- Test: `$TAP/internal/detail/aggregation_test.go`

移植源：`$PY/services/detail_aggregation.py`。要点：逐 cluster 跑 `DetailStream`、帧透传但 **done 重新汇总**（returned 求和、complete 与、`snapshot_atomic=false`、`snapshot_scope=per_branch_query_only`）、`covered_until` 取各分支最小值（epoch 比较，非字典序）、每分支 `OutboundBudget` 共享外层。

- [x] **Step 10.1: 写失败测试** — 两分支 done 覆盖 `covered_until=min`；分支失败时 complete=false。
- [x] **Step 10.2–10.4: 实现并通过**，提交 `feat(detail): 多 cluster 聚合与 covered_until 收敛`

---

## Task 11: 聚合分支（单查询双 agg 替代两次流）

**Files:**
- Create: `$TAP/internal/detail/timeseries.go`
- Modify: `$TAP/internal/service/query.go`（新增单查询双 agg 构建；对齐 `BuildMultiMetricTimeSeriesQuery`）
- Test: `$TAP/internal/detail/timeseries_test.go`（移植 `$PY/tests/test_detail_timeseries.py`）

背景（P2-3 核心优化）：Python 在 `JOBLENS_STREAM_SCALAR_SOURCE=timeseries` 时对可聚合标量图发 **agg=min 与 agg=max 两次** timeseries 流，Python 合成；默认 `raw` 下无此开销。合并后改为：
- **一次 ES 查询**：同一 `date_histogram`（interval=桶宽）下挂 `min` 与 `max` 两个子聚合（nested 时按 registry `nested_path` 包裹）；
- 结果合成为 raw 形态记录注入管线（`PushAggregated`：锁定 raw，GaugeSeries 桶内 min/max 形成包络）；
- 保留开关 `JOBLENS_STREAM_SCALAR_SOURCE=raw|timeseries`（默认 raw 与现状一致；timeseries 为优化路径）。**本 Task 收益仅在开关开启时体现**，须与「长窗口自动切 timeseries」策略（go-merge §2.4）配套，两者一起验收；
- 重估短/长窗口选择（§2.4）：短窗口 raw，长窗口（记录预算上限以上）timeseries。

- [x] **Step 11.1: 写失败测试**

```go
func TestAggregatedBranchSingleQueryTwoAggs(t *testing.T) {
	// fake ES 断言：只发出 1 次 _search，body 内同时含 min 与 max 两个子聚合
	_, calls := runAggregatedBranch(t)
	if calls != 1 {
		t.Fatalf("search calls=%d, want 1", calls)
	}
}

func TestAggregatedZeroPolicy(t *testing.T) {
	// 两方向均为 0 的桶按缺失丢弃（与 Python 一致），零值语义不冒充
}
```

- [x] **Step 11.2–11.6: 实现并通过**，提交 `perf(detail): 聚合分支单查询双 agg`

**直方图选样下推（评估项，本次不实现默认路径）**：按 P2-3 决策记录（go-merge §7、`go-merge-poc.md` §5）仅保留 feature flag 接口位与对拍用例；启用门槛：profile 证明瓶颈 + 语义对拍 + ES 负载测量。**不做**：全量 ES 下推、`scripted_metric`、`serial_diff` 近似。

---

## Task 12: golden 对拍与性能验收

**Files:**
- Create: `$TAP/internal/detail/golden_test.go`、`$TAP/cmd/difftest` 流式用例扩展、`$TAP/scripts/poc/run-poc-detail.sh`
- Modify: `$TAP/tools/difftest/cases.json`

- [x] **Step 12.1: golden 回放** — 把 35MB `fixtures/detail_v1/*.ndjson` 复制到 `$TAP/tests/fixtures/`；`golden_test.go` 对每个 fixture 回放记录并逐帧比对（归一化 JSON；非确定字段白名单仅 `id/cursor`）。
- [x] **Step 12.2: 流式 difftest**（用例定义 + 真实数据管线级对拍完成；HTTP 级待 Phase 3） — 新增 ≥15 个流式用例（20+ 图、1h/2h/3h、多 tag、Agent 车道），双跑 Python/Go 逐帧比对。
- [ ] **Step 12.3: 性能复测（同环境 ABBA，3 轮中位；按图拆解，不达标的图单独回退）**

| 场景 | 目标 | 依据 |
|---|---|---|
| 全 tab 1h（7 图） | ≤0.8s | 现状 1.62s（性能文档）；宽字段图占大头，窄图目标持平 |
| new_io 单图 1h（28 字段） | ≤0.6s | POC 491ms（无 detail 变换）+ 管线开销 |
| fs_metadata 1h `page_size=auto`(4) | ≤基线 1958ms；p64 ≤1.0s | POC 顺序轮询 1943ms；并发预取后应有富余 |
| 6h · 宽图（fs_metadata 类，不下推） | **≤8s 且完整返回** | POC 6h p64 6.5s / auto 12.4s；并发预取后取上界 |
| 6h · 标量聚合图（cpu/mem/net/gpu，`scalar_source=timeseries`） | **≤5s** | 单查询双 agg 减半往返 + 聚合不占记录预算 |
| 并发 4 | 无 429、无 RSS 越界 | 预算生效 |
| 6h 完整返回 + OutboundBudget | 4320 条 + RSS 有界；是否触发 128MiB error 帧需记录口径 | POC 已证完整返回；出站预算语义见 Task 9 |

> **门禁（禁止为达标放宽预算/白名单）**：宽图 6h 未达 ≤8s → 保留 raw + 并发预取并记录真实上界；标量图 6h 未达 ≤5s → `timeseries` 开关保持默认关、回退 raw。两个分档目标都必须在报告中给出触发开关与图清单。

- [ ] **Step 12.4: 前端 Playwright** — 对 Go 后端全绿（复用 POC 后已跑通的路径）；前端已收编至本仓 `frontend/`（Vitest：`npm run test:unit`；E2E 测试栈按 Phase 3 计划配置，不再跨仓用 `joblens_front`）。
- [x] **Step 12.5: 文档回填** — 产出 `docs/performance/phase2-realdiff.md`（真实数据跨实现对拍：方法/用例/性能/已知差异/复现）；本总览同步。Phase 3 计划待 Phase 2 收口后产出。
- [x] **Step 12.6: 提交** — `test(detail): golden 回放与流式对拍/性能验收`

---

## 自检清单（全部 Task 完成后逐项打勾）

- [ ] `go test -race ./...` 全绿；`grep -rn "assert_never\|pydantic" internal/detail` 零命中
- [ ] golden 逐帧 diff=0；流式 difftest ≥15 用例通过
- [ ] 红线逐条验证：单遍语义、每桶一次、error 帧不静默、covered_until、PROTOCOL_VERSION=2
- [ ] 性能目标达成（表）；POC 的顺序轮询缺陷已被并发预取替代（fs_metadata 多页场景实测）
- [ ] 下推决策未被违反：无 ES scripted/serial_diff/全量下推；选样接口位与对拍用例存在
- [ ] TAP 对外行为零改动；前端仓库未改动
