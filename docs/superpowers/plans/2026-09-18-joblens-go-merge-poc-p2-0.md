# P2-0 POC 执行计划：StreamRawInProc + 共享 PIT（2 张图验证）

> **For agentic workers:** REQUIRED SUB-SKILL: 使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐任务执行。步骤用 `- [ ]` 语法跟踪。
> 上游方案：`docs/superpowers/plans/2026-09-18-joblens-go-merge.md`（v3）第 7 节 P2-0。
> 代码仓库（执行时历史）：`/home/nowzycc/code/JobLens-TAP`（下称 `$TAP`）；结论文档：`docs/performance/`（本仓）。
> **v3.2 注**：POC 已完成；POC 代码现位于 `/home/nowzycc/code/JobLensSpectra/backend/`（`internal/service`、`cmd/poc-stream`、`scripts/poc/`）。

**Goal:** 用 2 张图（job_cpu=cpumem raw、job_io=new_io_usage 直方图）验证合并后数据获取层的两个核心假设：① 进程内 `StreamRawInProc` 能产出与 TAP HTTP 流逐条一致的记录；② 同一 cluster 的所有分支可共享 1 个 PIT（跨索引 + `_index` 过滤），并把 PIT 建立次数从 N 降到 1。用三项指标给出「继续 / 调整 / 放弃」的决策。

**Architecture:** 不改动 TAP 现有对外行为；新增 POC 专用文件（`stream_inproc.go`、`stream_shared_pit.go`、`cmd/poc-stream`）。POC 只验证**记录获取层**，不实现 detail 分桶/包络（那是 Phase 2 正式实现）。风险前置：先用真实 ES 验证 PIT 跨索引 + `_index` 过滤是否可行（Task 1），失败则自动降级 fallback 方案（per-collector PIT），POC 继续但预期收益重新标定。

**Tech Stack:** Go 1.25 / go-elasticsearch v8 / `httptest` fake ES（沿用 `internal/service/stream_integration_test.go` 模式）/ shell + curl（真实环境）/ jq。

**POC 成功判定（Task 7 必须逐项回答）：**
1. 记录一致性：POC 记录 vs TAP HTTP 基线，归一化后 deep-equal（白名单：无 / 顺序必须一致）
2. PIT 次数：2 分支同 cluster → `pit_opens == 1`（方案 A）或 `== 2`（方案 B）；基线为 2
3. 端到端耗时：POC 中位数 ≤ 基线中位数（同环境 3 轮），且 `marshal/parse` 开销消失可被量化
4. ES search 调用数：不劣于基线（允许 ±1 页）

---

## Task 0: 冻结 POC 用例与环境约定

**Files:**
- Create: `$TAP/tools/poc/cases.json`
- Create: `$TAP/tools/poc/README.md`

- [ ] **Step 0.1: 写用例文件**

```json
{
  "version": 1,
  "cases": [
    {
      "name": "cpu-raw-1h",
      "charts": [
        {"chart_id": "job_cpu", "branch_id": "job_cpu", "collector": "cpumem",
         "fields": ["data.summary.cpuPercent"], "from": "now-1h", "to": "now"}
      ]
    },
    {
      "name": "io-bucket-1h",
      "charts": [
        {"chart_id": "job_io", "branch_id": "job_io", "collector": "new_io_usage",
         "fields": ["data.job_total.rchar", "data.job_total.wchar"], "from": "now-1h", "to": "now"}
      ]
    },
    {
      "name": "two-charts-1h",
      "charts": [
        {"chart_id": "job_cpu", "branch_id": "job_cpu", "collector": "cpumem",
         "fields": ["data.summary.cpuPercent"], "from": "now-1h", "to": "now"},
        {"chart_id": "job_io", "branch_id": "job_io", "collector": "new_io_usage",
         "fields": ["data.job_total.rchar", "data.job_total.wchar"], "from": "now-1h", "to": "now"}
      ]
    }
  ]
}
```

- [ ] **Step 0.2: 写 README（环境变量与运行方式）**

```markdown
# POC: StreamRawInProc + 共享 PIT

环境变量（沿用 TAP 集成测试约定，禁止写入仓库）：
- TEST_ES_URL / TEST_ES_USERNAME / TEST_ES_PASSWORD
- TEST_CLUSTER_ID（如 IHEPCondor:scheduler@schedd10.ihep.ac.cn）
- TEST_JOB_ID（如 73992885.0）
- TEST_MANAGEMENT_API_URL（或使用 setup/local-static 方案，见脚本）

运行：
1. go test ./internal/service -run TestPOC -v          # fake ES 单测
2. go run ./cmd/poc-stream -cases tools/poc/cases.json -out /tmp/poc
3. scripts/poc/baseline.sh   # 基线（TAP HTTP）
4. scripts/poc/run-poc.sh    # 对拍
```

- [ ] **Step 0.3: 提交**

```bash
cd $TAP && git add tools/poc && git commit -m "test(poc): 冻结 P2-0 POC 用例与环境约定"
```

---

## Task 1: 风险前置——真实 ES 验证 PIT 跨索引 + `_index` 过滤

**Files:**
- Create: `$TAP/scripts/poc/check-pit-index-filter.sh`
- Create: `/home/nowzycc/code/joblens_front/docs/performance/poc-pit-index-filter.md`

- [ ] **Step 1.1: 写验证脚本**

```bash
#!/usr/bin/env bash
# 验证: 一个 PIT 打开在多个 collector 索引上，search body 用 _index terms 过滤是否精确命中
# 只读操作；依赖 TEST_ES_URL / TEST_ES_USERNAME / TEST_ES_PASSWORD / TEST_CLUSTER_ID
set -euo pipefail
: "${TEST_ES_URL:?}"; : "${TEST_ES_USERNAME:?}"; : "${TEST_ES_PASSWORD:?}"

AUTH=(-u "$TEST_ES_USERNAME:$TEST_ES_PASSWORD")
# 索引名按实际日期替换；示例用通配以兼容日期索引
IDX_A="${IDX_A:-cpumem_collector_*}"
IDX_B="${IDX_B:-new_io_usage_collector_*}"

# 1) 打开跨两个采集器索引的 PIT
PIT=$(curl -sS "${AUTH[@]}" -H 'Content-Type: application/json' \
  -X POST "$TEST_ES_URL/_pit?keep_alive=1m" \
  -d "{\"index\":[\"$IDX_A\",\"$IDX_B\"]}" | jq -r '.id')
[ -n "$PIT" ] && [ "$PIT" != "null" ] || { echo "FAIL: open pit"; exit 1; }
echo "pit=$PIT"

# 2) 共享 PIT 内用 _index 精确过滤，只取 A
RESP=$(curl -sS "${AUTH[@]}" -H 'Content-Type: application/json' \
  -X POST "$TEST_ES_URL/_search" \
  -d "{\"size\":2,\"pit\":{\"id\":\"$PIT\",\"keep_alive\":\"1m\"},
       \"query\":{\"terms\":{\"_index\":[\"$IDX_A\"]}},
       \"sort\":[{\"@timestamp\":{\"order\":\"desc\"}},{\"_shard_doc\":\"asc\"}]}")

COUNT_A=$(echo "$RESP" | jq '.hits.hits | length')
INDICES=$(echo "$RESP" | jq -r '[.hits.hits[]._index] | unique | join(",")')
echo "hits=$COUNT_A indices=$INDICES"

# 3) 判定：返回的索引必须全部属于 A 集合
if echo "$INDICES" | grep -qv "cpumem_collector"; then
  echo "FAIL: _index filter leaked other collectors: $INDICES"
  exit 2
fi
echo "OK: shared PIT + _index filter works"
```

- [ ] **Step 1.2: 运行并记录**

Run: `cd $TAP && chmod +x scripts/poc/check-pit-index-filter.sh && ./scripts/poc/check-pit-index-filter.sh 2>&1 | tee /tmp/pit-check.log`
Expected: 输出 `OK: shared PIT + _index filter works`（退出码 0）

- [ ] **Step 1.3: 把结论写入决策文档**

```markdown
# POC 前置：PIT 跨索引 + _index 过滤验证

- 日期：<执行日>；ES 版本：<curl / 获取>；测试集群：<TEST_CLUSTER_ID>
- 结果：<OK / FAIL + 错误输出>
- 判定：
  - OK → 方案 A（单 PIT + `_index` terms 过滤），Task 4 采用 `mode=single-pit`
  - FAIL → 方案 B（每 collector 一个 PIT，共享页调度），Task 4 采用 `mode=per-collector-pit`
- 附：命中数 / 延迟（可选：对比 `_index` 过滤前后 took）
```

- [ ] **Step 1.4: 提交**

```bash
cd $TAP && git add scripts/poc/check-pit-index-filter.sh
git commit -m "test(poc): 验证共享 PIT + _index 过滤可行性"
# 结论文档在 joblens_front 仓库提交
cd /home/nowzycc/code/joblens_front && git add docs/performance/poc-pit-index-filter.md
git commit -m "docs(perf): P2-0 POC 前置验证结论"
```

---

## Task 2: fake ES 扩展（多数据集 + `_index` 路由 + 计数）

**Files:**
- Create: `$TAP/internal/service/poc_fake_es_test.go`
- Test: “自身即测试文件”，另加 `TestPOCFakeESRoutesByIndexFilter`

- [ ] **Step 2.1: 写失败测试（先定义期望行为）**

```go
package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/joblens/tap/internal/model"
)

type pocHit struct {
	Index string
	Time  string
	Doc   map[string]any
}

type pocFakeES struct {
	mu       sync.Mutex
	datasets map[string][]pocHit // key: collector
	pitOpens int
	pitClose int
	searches int
	openIdx  []string
}

func newPocFakeES() *pocFakeES {
	return &pocFakeES{datasets: map[string][]pocHit{}}
}

func (f *pocFakeES) add(collector, index string, hits []pocHit) {
	for i := range hits {
		hits[i].Index = index
	}
	f.datasets[collector] = append(f.datasets[collector], hits...)
}

func (f *pocFakeES) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("X-Elastic-Product", "Elasticsearch")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": map[string]any{"number": "8.0.0"}})
		case strings.HasSuffix(r.URL.Path, "_pit") && r.Method == http.MethodPost:
			f.mu.Lock()
			f.pitOpens++
			var body struct{ Index []string `json:"index"` }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.openIdx = body.Index
			total := 0
			for _, hs := range f.datasets {
				total += len(hs)
			}
			f.mu.Unlock()
			w.Header().Set("X-Elastic-Product", "Elasticsearch")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "pit-1", "succeeded": true, "_shards": map[string]any{"total": total}})
		case strings.HasSuffix(r.URL.Path, "_pit") && r.Method == http.MethodDelete:
			f.mu.Lock()
			f.pitClose++
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"succeeded": true})
		case strings.HasSuffix(r.URL.Path, "_search"):
			f.mu.Lock()
			f.searches++
			f.mu.Unlock()
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			// 从 query.terms._index 提取目标索引
			var parsed map[string]any
			_ = json.Unmarshal(raw, &parsed)
			wanted := extractIndexTerms(parsed)
			var hits []map[string]any
			for _, hs := range f.datasets {
				for _, h := range hs {
					if len(wanted) > 0 && !containsStr(wanted, h.Index) {
						continue
					}
					hits = append(hits, map[string]any{
						"_id": h.Time, "_index": h.Index, "_score": 1.0,
						"sort":    []any{h.Time, h.Time},
						"_source": h.Doc,
					})
				}
			}
			_ = body
			_ = json.NewEncoder(w).Encode(map[string]any{
				"took": 1, "timed_out": false,
				"hits": map[string]any{"total": map[string]any{"value": len(hits), "relation": "eq"}, "hits": hits},
			})
		default:
			http.NotFound(w, r)
		}
	}))
}

func extractIndexTerms(parsed map[string]any) []string {
	q, _ := parsed["query"].(map[string]any)
	terms, _ := q["terms"].(map[string]any)
	idx, _ := terms["_index"].([]any)
	out := make([]string, 0, len(idx))
	for _, v := range idx {
		out = append(out, v.(string))
	}
	return out
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestPOCFakeESRoutesByIndexFilter(t *testing.T) {
	f := newPocFakeES()
	f.add("cpumem", "cpumem_collector_a", []pocHit{{Time: "t1", Doc: map[string]any{"x": 1}}})
	f.add("new_io_usage", "new_io_usage_collector_a", []pocHit{{Time: "t2", Doc: map[string]any{"y": 2}}})
	srv := f.server(t)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/_search",
		strings.NewReader(`{"query":{"terms":{"_index":["cpumem_collector_a"]}},"size":10}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Hits struct {
			Hits []map[string]any `json:"hits"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Hits.Hits) != 1 || out.Hits.Hits[0]["_index"] != "cpumem_collector_a" {
		t.Fatalf("index filter failed: %+v", out.Hits.Hits)
	}
	_ = context.Background()
	_ = model.Record{}
}
```

- [ ] **Step 2.2: 运行确认失败（文件刚建，断言应通过；失败点=编译无关断言）**

Run: `cd $TAP && go test ./internal/service -run TestPOCFakeESRoutesByIndexFilter -v`
Expected: PASS（若 FAIL，先修 fake 再继续）

- [ ] **Step 2.3: 提交**

```bash
cd $TAP && git add internal/service/poc_fake_es_test.go
git commit -m "test(poc): fake ES 支持多数据集/_index 路由与计数"
```

---

## Task 3: `StreamRawInProc`（单分支薄封装，语义对齐）

**Files:**
- Create: `$TAP/internal/service/stream_inproc.go`
- Create: `$TAP/internal/service/stream_inproc_test.go`

- [ ] **Step 3.1: 写失败测试**

```go
package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/joblens/tap/internal/model"
)

func TestPOCStreamRawInProcMatchesStreamRaw(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 4; i++ {
		f.add("cpumem", "cpumem_collector_2026.01.01", []pocHit{{
			Time: fmt.Sprintf("2026-01-01T00:00:0%dZ", i),
			Doc: map[string]any{
				"hostname": "h1", "@timestamp": fmt.Sprintf("2026-01-01T00:00:0%dZ", i),
				"job_info": map[string]any{"NativeJobID": "1"},
				"data":     map[string]any{"summary": map[string]any{"cpuPercent": float64(i)}},
			},
		}})
	}
	srv := f.server(t)
	defer srv.Close()

	_, ssvc := newQueryServiceForTest(t, srv.URL)
	req := &model.RawStreamRequest{
		Cluster: "c1", Job: "1", From: "now-1h", To: "now", Collector: "cpumem",
		PageSize: "2", Flatten: true,
	}

	var viaHTTP []model.Record
	emit := func(msg model.StreamMessage) error {
		if msg.Type == model.StreamTypeRecords {
			sr := msg.Data.(model.StreamRecords)
			viaHTTP = append(viaHTTP, sr.Records.([]model.Record)...)
		}
		return nil
	}
	if _, err := ssvc.StreamRaw(context.Background(), req, []string{"c1"}, emit); err != nil {
		t.Fatalf("StreamRaw: %v", err)
	}

	var inProc []model.Record
	sink := func(branchID string, recs []model.Record) error {
		if branchID != "cpumem" {
			t.Fatalf("unexpected branch %q", branchID)
		}
		inProc = append(inProc, recs...)
		return nil
	}
	if _, err := ssvc.StreamRawInProc(context.Background(), req, []string{"c1"}, sink); err != nil {
		t.Fatalf("StreamRawInProc: %v", err)
	}

	if len(viaHTTP) != len(inProc) {
		t.Fatalf("len viaHTTP=%d inProc=%d", len(viaHTTP), len(inProc))
	}
	for i := range viaHTTP {
		if viaHTTP[i].Time != inProc[i].Time || viaHTTP[i].Collector != inProc[i].Collector {
			t.Fatalf("record[%d] mismatch: %+v vs %+v", i, viaHTTP[i], inProc[i])
		}
	}
}
```

- [ ] **Step 3.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/service -run TestPOCStreamRawInProcMatchesStreamRaw -v`
Expected: FAIL — `ssvc.StreamRawInProc undefined`

- [ ] **Step 3.3: 最小实现**

```go
package service

import (
	"context"

	"github.com/joblens/tap/internal/model"
)

// RecordSink 进程内记录消费者：branchID 为该批记录所属分支（POC 以 collector 标识）。
type RecordSink func(branchID string, records []model.Record) error

// StreamRawInProc 与 StreamRaw 同语义，但不经过 HTTP/消息 marshal 层，
// 直接把结构化记录交给 sink。POC 阶段以单 collector 请求为输入。
func (s *StreamService) StreamRawInProc(
	ctx context.Context,
	req *model.RawStreamRequest,
	clusterIDs []string,
	sink RecordSink,
) (*model.StreamDone, error) {
	branch := ""
	if req.Collector != "" {
		branch = req.Collector
	}
	emit := func(msg model.StreamMessage) error {
		if msg.Type != model.StreamTypeRecords {
			return nil
		}
		sr, ok := msg.Data.(model.StreamRecords)
		if !ok {
			return nil
		}
		recs, ok := sr.Records.([]model.Record)
		if !ok {
			return nil
		}
		if len(recs) == 0 {
			return nil
		}
		return sink(branch, recs)
	}
	return s.StreamRaw(ctx, req, clusterIDs, emit)
}
```

- [ ] **Step 3.4: 运行测试**

Run: `cd $TAP && go test ./internal/service -run TestPOCStreamRawInProcMatchesStreamRaw -v`
Expected: PASS

- [ ] **Step 3.5: 提交**

```bash
cd $TAP && git add internal/service/stream_inproc.go internal/service/stream_inproc_test.go
git commit -m "feat(poc): StreamRawInProc 进程内记录消费（单分支薄封装）"
```

---

## Task 4: 共享 PIT 多分支分页器（POC 核心）

**Files:**
- Create: `$TAP/internal/service/stream_shared_pit.go`
- Create: `$TAP/internal/service/stream_shared_pit_test.go`

- [ ] **Step 4.1: 写失败测试（两分支、单 PIT、无串数据、取消释放）**

```go
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
)

func TestPOCSharedPITTwoBranches(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		f.add("cpumem", "cpumem_collector_2026.01.01", []pocHit{{
			Time: fmt.Sprintf("2026-01-01T00:00:0%dZ", i),
			Doc:  map[string]any{"@timestamp": fmt.Sprintf("2026-01-01T00:00:0%dZ", i), "hostname": "h1", "job_info": map[string]any{"NativeJobID": "1"}, "data": map[string]any{"summary": map[string]any{"cpuPercent": float64(i)}}},
		}})
		f.add("new_io_usage", "new_io_usage_collector_2026.01.01", []pocHit{{
			Time: fmt.Sprintf("2026-01-01T00:00:0%dZ", i+10),
			Doc:  map[string]any{"@timestamp": fmt.Sprintf("2026-01-01T00:00:0%dZ", i+10), "hostname": "h1", "job_info": map[string]any{"NativeJobID": "1"}, "data": map[string]any{"job_total": map[string]any{"rchar": float64(i)}}},
		}})
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	pager, err := qsvc.OpenSharedPIT(context.Background(), "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Fields: []string{"data.summary.cpuPercent"}, From: "now-1h", To: "now"},
		{BranchID: "job_io", Collector: "new_io_usage", Fields: []string{"data.job_total.rchar"}, From: "now-1h", To: "now"},
	})
	if err != nil {
		t.Fatalf("OpenSharedPIT: %v", err)
	}
	got := map[string][]string{}
	for {
		branch, recs, err := pager.Next(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		for _, r := range recs {
			if r.Collector == "" {
				t.Fatalf("record missing collector: %+v", r)
			}
			got[branch] = append(got[branch], r.Time)
		}
	}
	pager.Close()

	if len(got["job_cpu"]) != 3 || len(got["job_io"]) != 3 {
		t.Fatalf("branch record counts: %+v", got)
	}
	// 同一分支必须时间降序
	for b, times := range got {
		for i := 1; i < len(times); i++ {
			if times[i-1] < times[i] {
				t.Fatalf("branch %s not desc: %v", b, times)
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pitOpens != 1 {
		t.Fatalf("pitOpens=%d, want 1", f.pitOpens)
	}
	if f.pitClose != 1 {
		t.Fatalf("pitClose=%d, want 1", f.pitClose)
	}
}
```

- [ ] **Step 4.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/service -run TestPOCSharedPITTwoBranches -v`
Expected: FAIL — `qsvc.OpenSharedPIT undefined`

- [ ] **Step 4.3: 实现共享 PIT 分页器**

```go
package service

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
)

// BranchSpec POC 分支描述（正式版将由 detail.BranchPlan 供数）。
type BranchSpec struct {
	BranchID  string
	Collector string
	Fields    []string
	From, To  string
}

type sharedPITBranch struct {
	spec        BranchSpec
	plan        *rawQueryPlan
	searchAfter []any
	done        bool
}

// SharedPITPager 同一 cluster 多分支共享一个 PIT 的顺序分页器。
// mode: "single-pit"（Task 1 OK）| "per-collector-pit"（fallback）。
type SharedPITPager struct {
	q        *QueryService
	client   *repository.ESClient
	mode     string
	pitID    string
	branches []*sharedPITBranch
	closed   bool
	mu       sync.Mutex
}

func (s *QueryService) OpenSharedPIT(ctx context.Context, clusterRef string, specs []BranchSpec) (*SharedPITPager, error) {
	if len(specs) == 0 {
		return nil, fmt.Errorf("no branches")
	}
	p := &SharedPITPager{q: s, mode: "single-pit"}
	var allIndices []string
	for _, spec := range specs {
		req := &model.RawQueryRequest{
			Cluster: clusterRef, Job: "", Collector: spec.Collector,
			Fields: joinFields(spec.Fields), From: spec.From, To: spec.To,
		}
		// job 由调用方在 RawStreamRequest 级提供；POC 约定 spec 内含 job 时替换
		plan, client, err := s.buildRawPlan(ctx, clusterRef, req)
		if err != nil {
			return nil, err
		}
		p.client = client
		allIndices = append(allIndices, plan.indices...)
		p.branches = append(p.branches, &sharedPITBranch{spec: spec, plan: plan})
	}
	qctx, cancel := s.queryCtx(ctx)
	defer cancel()
	pitID, err := p.client.OpenPIT(qctx, dedupe(allIndices), "", s.cfg.StreamPITKeepAlive)
	if err != nil {
		return nil, err
	}
	p.pitID = pitID
	return p, nil
}

// Next 顺序轮询各分支拉取下一页；全部分支结束后返回 io.EOF。
func (p *SharedPITPager) Next(ctx context.Context) (string, []model.Record, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", nil, io.EOF
	}
	for _, b := range p.branches {
		if b.done {
			continue
		}
		recs, err := p.fetchBranchPage(ctx, b)
		if err != nil {
			return "", nil, err
		}
		if len(recs) == 0 {
			b.done = true
			continue
		}
		if len(recs) < pageSizeOf(b) {
			b.done = true
		}
		return b.spec.BranchID, recs, nil
	}
	return "", nil, io.EOF
}

func (p *SharedPITPager) fetchBranchPage(ctx context.Context, b *sharedPITBranch) ([]model.Record, error) {
	query := p.q.BuildRawQuery(&model.RawQueryRequest{
		Cluster: p.branches[0].plan.clusterName, Collector: b.spec.Collector,
		Fields: joinFields(b.spec.Fields), Size: pageSizeOf(b),
	}, b.plan.from, b.plan.to, b.searchAfter, b.spec.Fields, b.plan.clusterName, b.plan.clusterTag, b.plan.jobFilters)
	query["sort"] = []map[string]any{
		{"@timestamp": map[string]any{"order": "desc", "format": "strict_date_optional_time_nanos"}},
		{"_shard_doc": "asc"},
	}
	query["pit"] = map[string]any{"id": p.pitID, "keep_alive": intervalToES(p.q.cfg.StreamPITKeepAlive)}
	query["track_total_hits"] = false
	// 方案 A：共享 PIT 内用 _index 限域（Task 1 结论为 OK 时启用）
	if p.mode == "single-pit" {
		query["query"].(map[string]any)["bool"].(map[string]any)["filter"] =
			append(query["query"].(map[string]any)["bool"].(map[string]any)["filter"].([]map[string]any),
				map[string]any{"terms": map[string]any{"_index": b.plan.indices}})
	}
	qctx, cancel := p.q.queryCtx(ctx)
	defer cancel()
	result, err := p.client.SearchPIT(qctx, query, p.q.cfg.StreamPageMaxBytes)
	if err != nil {
		return nil, err
	}
	if len(result.Hits) > 0 {
		b.searchAfter = result.Hits[len(result.Hits)-1].Sort
	}
	return FlattenHits(result.Hits, b.plan.clusterName, true, p.q.cfg.Registry, p.q.cfg.MaxFlattenFields), nil
}

func (p *SharedPITPager) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.client.ClosePIT(ctx, p.pitID); err != nil {
		// POC 阶段仅记录；ES 到期自动清理
		_ = err
	}
}

func joinFields(fields []string) string {
	out := ""
	for i, f := range fields {
		if i > 0 {
			out += ","
		}
		out += f
	}
	return out
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

var _ = time.Second
```

> 执行注意：`pageSizeOf(b)` 用 `b.plan` 或固定 500，实现时以 `RawStreamRequest.PageSize` 解析结果为准；`job` 参数从 `BranchSpec` 补一个 `Job` 字段（执行时给 spec 增加 `Job string` 并透传）。这两个点以现有 `resolveStreamPageSize`/`BuildJobFilter` 的用法为准。

- [ ] **Step 4.4: 运行测试**

Run: `cd $TAP && go test ./internal/service -run TestPOCSharedPITTwoBranches -v`
Expected: PASS（`pitOpens=1`, `pitClose=1`, 两分支各 3 条）

- [ ] **Step 4.5: fallback 分支测试（Task 1 FAIL 时执行）**

- 若 Task 1 判定 FAIL：把 `mode` 设为 `per-collector-pit`，给 `sharedPITBranch` 增加独立 `pitID`，断言 `pitOpens=2`；`_index` filter 不启用
- Run: `cd $TAP && go test ./internal/service -run TestPOCSharedPIT -v`
- Expected: PASS，且 `pitOpens` 符合所选模式

- [ ] **Step 4.6: 提交**

```bash
cd $TAP && git add internal/service/stream_shared_pit.go internal/service/stream_shared_pit_test.go
git commit -m "feat(poc): 共享 PIT 多分支分页器"
```

---

## Task 5: POC CLI `cmd/poc-stream`

**Files:**
- Create: `$TAP/cmd/poc-stream/main.go`
- Create: `$TAP/internal/service/poc_report.go`（报告结构，便于测试）
- Test: `$TAP/internal/service/poc_report_test.go`

- [ ] **Step 5.1: 定义报告结构与测试**

```go
package service

// POCReport 单 case 测量结果
type POCReport struct {
	Case          string `json:"case"`
	Branches      int    `json:"branches"`
	Records       int    `json:"records"`
	PITOpens      int    `json:"pit_opens"`
	SearchCalls   int    `json:"search_calls"`
	ElapsedMs     int64  `json:"elapsed_ms"`
	MarshalBytes  int64  `json:"marshal_bytes"` // POC 恒为 0：进程内不 marshal
	ProtocolParse int    `json:"protocol_parse"` // POC 恒为 0：无 NDJSON 解析
}
```

测试（用 fake ES 跑 `RunPOCCase` 的可注入版本）断言：`Records > 0`、`PITOpens == 1`、`MarshalBytes == 0`、`ProtocolParse == 0`。

- [ ] **Step 5.2: 实现 CLI（真实 ES 装配）**

要点（执行时按 `cmd/tap/main.go` 的装配顺序实现）：
- flag：`-cases tools/poc/cases.json`、`-out /tmp/poc`、`-cluster $TEST_CLUSTER_ID`、`-job $TEST_JOB_ID`
- 构造 `cluster.Manager` → `repository.ClientManager` → `QueryService`（registry 用 `TAP_COLLECTOR_REGISTRY_PATH`，缺省 `collector-registry.json`）
- 对每个 case：把 charts 归并为 `[]BranchSpec` → `OpenSharedPIT` → 循环 `Next` 累计记录与计数 → `Close`
- 输出：`$out/<case>.ndjson`（每行一条 `model.Record` JSON）与 `$out/report.json`（`[]POCReport`）
- 计时：`time.Since` 包住 Open→Close；`SearchCalls`/`PITOpens` 从 fake/instrumentation 获取；真实 ES 用 `repository.ESClient` 上的计数钩子（若无钩子，POC 用 HTTP debug 代理或统计 `Next` 调用次数近似，需在报告中注明口径）

- [ ] **Step 5.3: 运行 fake ES 单测**

Run: `cd $TAP && go test ./internal/service -run TestPOCReport -v`
Expected: PASS

- [ ] **Step 5.4: 提交**

```bash
cd $TAP && git add cmd/poc-stream internal/service/poc_report.go internal/service/poc_report_test.go
git commit -m "feat(poc): poc-stream CLI 与报告结构"
```

---

## Task 6: 基线采集脚本（TAP HTTP）

**Files:**
- Create: `$TAP/scripts/poc/baseline.sh`

- [ ] **Step 6.1: 写脚本（每分支一次 TAP raw stream，模拟现状）**

```bash
#!/usr/bin/env bash
# 基线：现状 Python viz 的下游形态——每分支一次 TAP /data/raw/stream，NDJSON 逐行输出
set -euo pipefail
: "${TAP_BASE_URL:?}"; : "${TEST_CLUSTER_ID:?}"; : "${TEST_JOB_ID:?}"
OUT="${1:-/tmp/poc}"
mkdir -p "$OUT"

for case in cpu-raw-1h:cpumem io-bucket-1h:new_io_usage; do
  name="${case%%:*}"; collector="${case##*:}"
  start=$(date +%s%3N)
  curl -sS -N "$TAP_BASE_URL/data/raw/stream?cluster=$TEST_CLUSTER_ID&job=$TEST_JOB_ID&collector=$collector&from=now-1h&to=now&page_size=500&format=ndjson" \
    -o "$OUT/baseline-$name.ndjson"
  end=$(date +%s%3N)
  echo "{\"case\":\"$name\",\"elapsed_ms\":$((end-start)),\"bytes\":$(wc -c <"$OUT/baseline-$name.ndjson")}" \
    >> "$OUT/baseline-report.jsonl"
done
# 两图合并 case 的基线 = 两个单分支请求之和（串行）
echo "baseline done: $OUT/baseline-report.jsonl"
```

- [ ] **Step 6.2: 运行（真实环境）**

Run: `cd $TAP && TAP_BASE_URL=... TEST_CLUSTER_ID=... TEST_JOB_ID=... ./scripts/poc/baseline.sh /tmp/poc`
Expected: 生成 `baseline-*.ndjson` 与 `baseline-report.jsonl`；NDJSON 含 `meta/records/done` 帧

- [ ] **Step 6.3: 提交**

```bash
cd $TAP && git add scripts/poc/baseline.sh
git commit -m "test(poc): TAP HTTP 基线采集脚本"
```

---

## Task 7: 真实环境对拍与三项指标

**Files:**
- Create: `$TAP/scripts/poc/run-poc.sh`
- Create: `/home/nowzycc/code/joblens_front/docs/performance/go-merge-poc.md`

- [ ] **Step 7.1: 跑 POC（真实 ES）**

Run: `cd $TAP && go run ./cmd/poc-stream -cases tools/poc/cases.json -out /tmp/poc -cluster "$TEST_CLUSTER_ID" -job "$TEST_JOB_ID"`
Expected: `/tmp/poc/report.json` 三项计数齐全；`/tmp/poc/two-charts-1h.ndjson` 记录数 = 两分支之和

- [ ] **Step 7.2: 对拍记录（归一化 deep-equal）**

```bash
# 从基线 NDJSON 提取 records 帧记录，与 POC dump 按 (time, collector) 归一化排序比较
# 3 轮取中位数；脚本用 jq + sort 实现，输出 diff 数量
cd $TAP && ./scripts/poc/run-poc.sh /tmp/poc
```
Expected: 输出 `records_match=OK`（diff=0）或列出差异样本（差异存在时不得继续，先查因）

- [ ] **Step 7.3: 写结论文档（逐项回答成功判定 1–4）**

```markdown
# Go 合并 POC：StreamRawInProc + 共享 PIT（P2-0）

- 日期 / 环境 / ES 版本 / 测试作业与时间窗（绝对时间）
- 前置结论：PIT + _index 过滤 <OK|FAIL> → 采用 <方案 A|B>

## 结果
| 指标 | 基线（TAP HTTP） | POC（进程内） | 判定 |
|---|---|---|---|
| 记录一致性 | — | diff=0 | ✅/❌ |
| PIT open 次数（2 分支） | 2 | 1（或 2） | ✅/❌ |
| 端到端中位耗时 3 轮 | X ms | Y ms | ✅/❌ |
| marshal/parse 开销 | 存在（NDJSON） | 0 | ✅ |
| ES search 调用数 | N | M | ✅/❌ |

## 结论与后续
- 决策：<继续 Phase 2 / 调整方案 / 放弃该优化>
- 遗留风险与 Phase 2 必做项（帧序验证、页预算调度、取消路径）
- 原始数据路径：/tmp/poc/report.json、baseline-report.jsonl（不入库）
```

- [ ] **Step 7.4: 提交**

```bash
cd $TAP && git add scripts/poc/run-poc.sh && git commit -m "test(poc): 对拍脚本"
cd /home/nowzycc/code/joblens_front && git add docs/performance/go-merge-poc.md
git commit -m "docs(perf): P2-0 POC 结论（记录/耗时/PIT 次数）"
```

---

## Task 8: 结论回填

**Files:**
- Modify: `/home/nowzycc/code/joblens_front/docs/superpowers/plans/2026-09-18-joblens-go-merge.md`（第 7 节 P2-0/P2-1）

- [ ] **Step 8.1: 回填决策**

- 成功 → P2-1 标注采用 `StreamRawInProc` + 共享 PIT 方案，附实测数据指针；P2-3 保留聚合双查合一
- 部分成功（如 PIT 1 次但耗时无改善）→ 记录瓶颈（ES 主导），把优化重心移到「聚合下推 + 页调度」
- 失败 → 记录根因，fallback 到 per-collector PIT + 进程内化，并修订收益预期

- [ ] **Step 8.2: 提交**

```bash
cd /home/nowzycc/code/joblens_front
git add docs/superpowers/plans/2026-09-18-joblens-go-merge.md
git commit -m "docs(plan): P2-0 POC 结论回填"
```

---

## 自检清单（执行完逐项打勾）

- [ ] `go test ./internal/service -run TestPOC -v` 全绿；`go test -race ./...` 无回归
- [ ] 没有修改 TAP 现有对外行为（`handler`/既有测试零改动）
- [ ] PIT 次数、Search 次数、耗时三项数据均来自实测（非估算）
- [ ] 对拍采用「相同作业 + 绝对时间窗 + 3 轮中位」，相对时间（now-1h）不作为最终证据
- [ ] 真实环境凭据只经环境变量传递，未写入仓库/日志
- [ ] POC 代码保留在 `cmd/poc-stream`、`stream_inproc.go`、`stream_shared_pit.go`，并在 Phase 2 正式实现时替换/吸收
