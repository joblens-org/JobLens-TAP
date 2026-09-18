package monitor

// service_test.go 移植并扩展 legacy/backend/tests 中与 job_monitor_data 相关的断言：
//   - 三路径分派（sections+interval / sections / 默认 raw）
//   - collector 并行（fake ES 计数 + 注册顺序归并）
//   - timeseries 多 tag 一次编排 + 与逐 tag 合并等价
//   - since 下推（断言 ES 查询体）
//   - 单层 cursor 往返 / 过期 / scope 不匹配
//
// 对应 Python 源：test_current_raw_paging.py（cursor/分页语义）、
// test_monitoring_duration.py（时序聚合路径思路）、monitor_service.get_monitor_data。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
)

// testConfig 构造带内置注册中心的配置（与 cmd/server 的 Load 默认路径一致）。
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := &config.Config{}
	cfg.Registry = model.BuildDefaultRegistry()
	cfg.Normalize()
	cfg.DefaultCollectors = cfg.Registry.GetCollectorNames()
	return cfg
}

// fakeSearcher 记录查询次数与查询体，返回可控命中。
type fakeSearcher struct {
	mu      sync.Mutex
	calls   int
	queries []map[string]any
	indices [][]string
	respond func(indices []string, query map[string]any) *repository.SearchResult
	err     error
}

func (f *fakeSearcher) Search(_ context.Context, indices []string, query map[string]any, _ string, _ ...int64) (*repository.SearchResult, error) {
	f.mu.Lock()
	f.calls++
	f.queries = append(f.queries, query)
	f.indices = append(f.indices, indices)
	respond := f.respond
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if respond != nil {
		return respond(indices, query), nil
	}
	return &repository.SearchResult{}, nil
}

func (f *fakeSearcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeSearcher) capturedQueries() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.queries...)
}

// collectorFromIndex 从索引名提取采集器（与 FlattenHit 的解析规则一致）。
func collectorFromIndex(index string) string {
	if at := strings.Index(index, "_collector_"); at >= 0 {
		return index[:at]
	}
	return index
}

// cpumemHit 构造一条 cpumem 命中（可提供任意采集器索引，data 为 cpumem summary）。
func cpumemHit(index string) repository.SearchHit {
	return repository.SearchHit{
		Index: index,
		Sort:  []any{float64(1)},
		Source: map[string]any{
			"@timestamp": "2026-09-01T10:00:00+08:00",
			"hostname":   "node1",
			"job_info":   map[string]any{"NativeJobID": "j"},
			"data": map[string]any{
				"summary": map[string]any{"cpuPercent": float64(10), "mem_rss_kb": float64(100)},
			},
		},
	}
}

// respondByCollector 每个采集器各返回 1 条命中，其余采集器返回空。
func respondByCollector(only string) func([]string, map[string]any) *repository.SearchResult {
	return func(indices []string, _ map[string]any) *repository.SearchResult {
		if len(indices) == 0 {
			return &repository.SearchResult{}
		}
		collector := collectorFromIndex(indices[0])
		if collector != only {
			return &repository.SearchResult{Total: 0}
		}
		hits := []repository.SearchHit{cpumemHit(indices[0])}
		return &repository.SearchResult{Total: 1, Hits: hits}
	}
}

func condorCluster(name string, tags ...string) *jobs.ResolvedCluster {
	return &jobs.ResolvedCluster{
		Name: name,
		Type: "condor",
		Tags: append([]string(nil), tags...),
		Meta: &model.ClusterMeta{Name: name, Type: "condor", Tags: append([]string(nil), tags...)},
	}
}

func slurmCluster(name string, tags ...string) *jobs.ResolvedCluster {
	return &jobs.ResolvedCluster{
		Name: name,
		Type: "slurm",
		Tags: append([]string(nil), tags...),
		Meta: &model.ClusterMeta{Name: name, Type: "slurm", Tags: append([]string(nil), tags...)},
	}
}

func baseParams() Params {
	return Params{
		JobID:       "j",
		ClusterName: "c",
		StartTime:   "2026-09-01T10:00:00+08:00",
		EndTime:     "2026-09-01T11:00:00+08:00",
	}
}

// ---- 1. 三路径分派 ----

func TestMonitorThreePathDispatch(t *testing.T) {
	cfg := testConfig(t)

	t.Run("默认 raw 路径", func(t *testing.T) {
		svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
		fake := &fakeSearcher{respond: respondByCollector("cpumem")}
		svc.searcherFor = func(string) (Searcher, error) { return fake, nil }

		result := svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), baseParams())
		if result.Status != "200" {
			t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
		}
		data := result.Data.(map[string]any)
		if _, ok := data["job_cpu"]; !ok {
			t.Fatalf("默认 raw 路径缺少 job_cpu：%#v", data)
		}
		if _, ok := data["sections"]; ok {
			t.Fatalf("默认 raw 路径不应含 sections：%#v", data)
		}
	})

	t.Run("sections 路径 raw+过滤", func(t *testing.T) {
		svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
		fake := &fakeSearcher{respond: respondByCollector("cpumem")}
		svc.searcherFor = func(string) (Searcher, error) { return fake, nil }

		params := baseParams()
		params.Sections = []string{"resources"}
		result := svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), params)
		if result.Status != "200" {
			t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
		}
		data := result.Data.(map[string]any)
		sections, ok := data["sections"].(map[string]any)
		if !ok {
			t.Fatalf("sections 路径缺少 sections：%#v", data)
		}
		if _, ok := sections["resources"]; !ok {
			t.Fatalf("sections 缺少 resources：%#v", sections)
		}
	})

	t.Run("timeseries 路径", func(t *testing.T) {
		svc := NewService(cfg, nil, nil)
		var calls int
		svc.timeseriesFunc = func(_ context.Context, _ string, _ *model.TimeSeriesRequest, _ []string) (*model.TimeSeriesResponse, error) {
			calls++
			return &model.TimeSeriesResponse{
				Records: []model.TimeSeriesRecord{
					{Metric: "cpu", Label: "h1", Timestamp: "2026-09-01T10:00:00+08:00", Value: 1},
					{Metric: "mem", Label: "h1", Timestamp: "2026-09-01T10:00:00+08:00", Value: 2},
				},
			}, nil
		}
		params := baseParams()
		params.Sections = []string{"resources"}
		params.Interval = "1m"
		result := svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), params)
		if result.Status != "200" {
			t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
		}
		data := result.Data.(map[string]any)
		if _, ok := data["sections"]; !ok {
			t.Fatalf("timeseries 路径缺少 sections：%#v", data)
		}
		if calls != 1 {
			t.Fatalf("单 tag 应只编排 1 次：%d", calls)
		}
	})
}

// ---- 2. collector 并行 + 注册顺序归并 ----

func TestMonitorRawCollectorParallel(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	fake := &fakeSearcher{respond: func(indices []string, _ map[string]any) *repository.SearchResult {
		// 每个采集器只返回本采集器的一条命中。
		hits := []repository.SearchHit{cpumemHit(indices[0])}
		return &repository.SearchResult{Total: 1, Hits: hits}
	}}
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }

	wantCollectors := registryCollectors()
	pages := svc.fetchCollectorPages(context.Background(), condorCluster("c", "t1"), "j", "c",
		[]string{"t1"}, "2026-09-01T10:00:00+08:00", "2026-09-01T11:00:00+08:00", 100, wantCollectors, nil)

	if got := fake.callCount(); got != len(wantCollectors) {
		t.Fatalf("搜索次数=%d，期望 %d（并发不改变总查询数）", got, len(wantCollectors))
	}
	if len(pages) != len(wantCollectors) {
		t.Fatalf("pages=%d", len(pages))
	}
	for i, page := range pages {
		if page.collector != wantCollectors[i] {
			t.Fatalf("pages[%d].collector=%s，期望注册顺序 %s", i, page.collector, wantCollectors[i])
		}
		if len(page.records) != 1 {
			t.Fatalf("pages[%d] 记录数=%d", i, len(page.records))
		}
	}
	records, _, _, _, err := mergeRawPages(pages, 100)
	if err != nil {
		t.Fatal(err)
	}
	observed := make([]string, 0, len(records))
	for _, record := range records {
		observed = append(observed, record["collector"].(string))
	}
	for i, collector := range observed {
		if collector != wantCollectors[i] {
			t.Fatalf("归并顺序[%d]=%s，期望 %s", i, collector, wantCollectors[i])
		}
	}
}

func TestMergeRawPagesCursorPosition(t *testing.T) {
	pages := []collectorPage{
		{collector: "cpumem", records: []map[string]any{{"id": 1}, {"id": 2}}, sorts: [][]any{{"s1"}, {"s2"}}},
		{collector: "net", records: []map[string]any{{"id": 3}}, sorts: [][]any{{"s3"}}},
	}
	// budget=1：在 cpumem 页内截断，cursor 停在 cpumem 并携带最后一条的 search_after。
	records, nextCollector, searchAfter, hasMore, err := mergeRawPages(pages, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || !hasMore || nextCollector != "cpumem" {
		t.Fatalf("records=%v next=%s hasMore=%v", records, nextCollector, hasMore)
	}
	if len(searchAfter) != 1 || searchAfter[0] != "s1" {
		t.Fatalf("searchAfter=%v，期望 [s1]", searchAfter)
	}
	// budget=2：恰好跨 collector 边界，cursor 指向下一个有数据的 collector。
	records, nextCollector, searchAfter, hasMore, err = mergeRawPages(pages, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || !hasMore || nextCollector != "net" || searchAfter != nil {
		t.Fatalf("records=%v next=%s sa=%v hasMore=%v", records, nextCollector, searchAfter, hasMore)
	}
}

// ---- 3. timeseries 多 tag 编排 + 合并等价 ----

func TestMonitorTimeseriesMergesTags(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, nil, nil)
	var (
		mu    sync.Mutex
		refs  []string
		tagA  = []model.TimeSeriesRecord{{Metric: "cpu", Label: "h1", Timestamp: "t1", Value: 1}, {Metric: "mem", Label: "h1", Timestamp: "t1", Value: 2}}
		tagB  = []model.TimeSeriesRecord{{Metric: "cpu", Label: "h2", Timestamp: "t1", Value: 5}}
		stats = map[string]*model.TimeSeriesStats{"cpu": {GlobalMax: 1, GlobalAvg: 1}}
	)
	svc.timeseriesFunc = func(_ context.Context, clusterRef string, _ *model.TimeSeriesRequest, _ []string) (*model.TimeSeriesResponse, error) {
		mu.Lock()
		refs = append(refs, clusterRef)
		mu.Unlock()
		if strings.HasSuffix(clusterRef, ":b") {
			return &model.TimeSeriesResponse{Records: tagB, Stats: map[string]*model.TimeSeriesStats{"cpu": {GlobalMax: 5, GlobalAvg: 5}}}, nil
		}
		return &model.TimeSeriesResponse{Records: tagA, Stats: stats}, nil
	}

	params := baseParams()
	params.Sections = []string{"resources"}
	params.Interval = "1m"
	result := svc.GetMonitorData(context.Background(), condorCluster("c", "a", "b"), params)
	if result.Status != "200" {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if len(refs) != 2 {
		t.Fatalf("多 tag 编排次数=%v，期望 2（a/b）", refs)
	}
	data := result.Data.(map[string]any)
	jobCPU := data["job_cpu"].(map[string]any)
	if got := len(jobCPU["timestamp"].([]any)); got != 2 {
		t.Fatalf("job_cpu 时间点数=%d，期望 2（两 tag 归并）", got)
	}
}

func TestMergeTimeseriesResultsEquivalence(t *testing.T) {
	r1 := timeseriesResult{
		Records: []map[string]any{{"metric": "cpu", "value": 1}},
		Stats:   map[string]map[string]any{"cpu": {"global_max": 1.0, "global_avg": 1.0}},
	}
	r2 := timeseriesResult{
		Records: []map[string]any{{"metric": "cpu", "value": 5}},
		Stats:   map[string]map[string]any{"cpu": {"global_max": 5.0, "global_avg": 5.0}},
	}
	merged := mergeTimeseriesResults([]timeseriesResult{r1, r2})
	if len(merged.Records) != 2 {
		t.Fatalf("records=%v", merged.Records)
	}
	if merged.Stats["cpu"]["global_max"] != 5.0 {
		t.Fatalf("global_max=%v，期望 5（取最大）", merged.Stats["cpu"]["global_max"])
	}
	// global_avg 非 *_max/global_max 键，保持首值（对齐 Python 合并语义）。
	if merged.Stats["cpu"]["global_avg"] != 1.0 {
		t.Fatalf("global_avg=%v，期望首值 1", merged.Stats["cpu"]["global_avg"])
	}
}

// ---- 4. since 下推 ----

func TestMonitorSincePushedDownToES(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	fake := &fakeSearcher{respond: respondByCollector("cpumem")}
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }

	params := baseParams()
	params.Since = "2026-09-01T10:30:00+08:00"
	result := svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), params)
	if result.Status != "200" {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}

	queries := fake.capturedQueries()
	if len(queries) == 0 {
		t.Fatal("未捕获任何 ES 查询")
	}
	want := "2026-09-01T10:30:00+08:00"
	for i, query := range queries {
		if got := rangeTimestampGTE(query); got != want {
			t.Fatalf("查询[%d] @timestamp.gte=%q，期望 %q（since 下推）", i, got, want)
		}
	}
}

// rangeTimestampGTE 从 ES bool.filter 中提取 @timestamp range 的 gte。
func rangeTimestampGTE(query map[string]any) string {
	body, ok := query["query"].(map[string]any)
	if !ok {
		return ""
	}
	boolQuery, ok := body["bool"].(map[string]any)
	if !ok {
		return ""
	}
	filters, ok := boolQuery["filter"].([]map[string]any)
	if !ok {
		return ""
	}
	for _, filter := range filters {
		rangeClause, ok := filter["range"].(map[string]any)
		if !ok {
			continue
		}
		timestamp, ok := rangeClause["@timestamp"].(map[string]any)
		if !ok {
			continue
		}
		if value, ok := timestamp["gte"].(string); ok {
			return value
		}
	}
	return ""
}

func TestEffectiveFromUsesSince(t *testing.T) {
	svc := NewService(testConfig(t), nil, nil)
	if got := svc.effectiveFrom("2026-09-01T10:00:00+08:00", "2026-09-01T10:30:00+08:00"); got != "2026-09-01T10:30:00+08:00" {
		t.Fatalf("effectiveFrom=%s", got)
	}
	// since 早于 from 或不可解析：回退 from。
	if got := svc.effectiveFrom("2026-09-01T10:00:00+08:00", "2026-09-01T09:00:00+08:00"); got != "2026-09-01T10:00:00+08:00" {
		t.Fatalf("effectiveFrom=%s", got)
	}
	if got := svc.effectiveFrom("2026-09-01T10:00:00+08:00", "not-a-time"); got != "2026-09-01T10:00:00+08:00" {
		t.Fatalf("effectiveFrom=%s", got)
	}
}

// ---- 5. 单层 cursor ----

func TestMonitorSingleLayerCursorRoundTrip(t *testing.T) {
	svc := NewService(testConfig(t), nil, nil)
	now := time.Unix(1_700_000_000, 0)
	cursor := monitorCursor{
		Version:     1,
		Scope:       "scope-1",
		Collector:   "net",
		SearchAfter: []any{"2026-09-01T10:00:00Z", float64(42)},
		Expires:     now.Add(300 * time.Second).Unix(),
	}
	token, err := svc.signer.encode(cursor)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := svc.signer.decode(token, now)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Scope != "scope-1" || decoded.Collector != "net" || len(decoded.SearchAfter) != 2 {
		t.Fatalf("decoded=%+v", decoded)
	}

	// 过期：decode 失败 → 上层 require_full_refresh。
	expired := cursor
	expired.Expires = now.Add(-time.Second).Unix()
	expiredToken, _ := svc.signer.encode(expired)
	if _, err := svc.signer.decode(expiredToken, now); err == nil {
		t.Fatal("过期 cursor 应解码失败")
	}
	// 篡改签名。
	if _, err := svc.signer.decode(token+"x", now); err == nil {
		t.Fatal("篡改 cursor 应解码失败")
	}
}

func TestMonitorCursorScopeMismatchRequiresFullRefresh(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	fake := &fakeSearcher{respond: respondByCollector("cpumem")}
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }
	svc.now = func() time.Time { return time.Unix(1_700_000_000, 0) }

	// 用错误 scope 签发的 cursor：结构/签名合法，但 scope 不匹配。
	cursor := monitorCursor{
		Version:   1,
		Scope:     "other-scope",
		Collector: "cpumem",
		Expires:   svc.now().Add(300 * time.Second).Unix(),
	}
	token, err := svc.signer.encode(cursor)
	if err != nil {
		t.Fatal(err)
	}
	params := baseParams()
	params.Cursor = token
	result := svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), params)
	if result.Status != "200" {
		t.Fatalf("status=%s", result.Status)
	}
	data, ok := result.Data.(map[string]any)
	if !ok || data["require_full_refresh"] != true {
		t.Fatalf("scope 不匹配应 require_full_refresh：%#v", result.Data)
	}
	if fake.callCount() != 0 {
		t.Fatalf("scope 不匹配不应发起 ES 查询：%d", fake.callCount())
	}

	// 非法 cursor 字符串同样 require_full_refresh。
	params.Cursor = "not-a-cursor"
	result = svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), params)
	data, _ = result.Data.(map[string]any)
	if data["require_full_refresh"] != true {
		t.Fatalf("非法 cursor 应 require_full_refresh：%#v", result.Data)
	}
}

// ---- 6. 无数据 404 ----

func TestMonitorNoDataReturns404(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	fake := &fakeSearcher{respond: func([]string, map[string]any) *repository.SearchResult {
		return &repository.SearchResult{Total: 0}
	}}
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }

	result := svc.GetMonitorData(context.Background(), condorCluster("c", "t1"), baseParams())
	if result.Status != "404" || result.Data != nil {
		t.Fatalf("status=%s data=%#v", result.Status, result.Data)
	}
	if result.Msg != "The usage of job resources has not been collected yet" {
		t.Fatalf("msg=%q", result.Msg)
	}
}
