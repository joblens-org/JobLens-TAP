package monitor

// check_test.go 移植并扩展 legacy/backend/tests 中与 tap_check_job_by_cluster 相关的断言：
//   - test_collect_migration_readiness.py：readiness 需每个 distinct tag 都有 new_io；
//     非法 presence 响应必须拒绝。
//   - test_monitoring_duration.py：跨 tag 取最早/最晚样本差；empty/single/invalid/missing。
//   - test_presence_omitted_total.py：零计数语义（聚合模型下等价为无桶）。
//
// 并按计划 Task 5 增加路径合并断言：每 tag 只发 1 次 ES 聚合查询（非每 collector 1 次），
// 且 exists/new_io_ready/duration_sec 与逐 collector 模型一致。

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
)

// aggBucketSpec 描述一个 terms 桶（_index 键 + count + 可选时间范围）。
type aggBucketSpec struct {
	index     string
	count     int64
	firstSeen string
	lastSeen  string
}

// aggSearchResult 构造 terms 聚合响应；timestamps 缺失时桶内不含 first_seen/last_seen。
func aggSearchResult(buckets ...aggBucketSpec) *repository.SearchResult {
	list := make([]any, 0, len(buckets))
	for _, b := range buckets {
		bucket := map[string]any{"key": b.index, "doc_count": float64(b.count)}
		if b.firstSeen != "" {
			bucket["first_seen"] = map[string]any{"value_as_string": b.firstSeen}
		}
		if b.lastSeen != "" {
			bucket["last_seen"] = map[string]any{"value_as_string": b.lastSeen}
		}
		list = append(list, bucket)
	}
	return &repository.SearchResult{
		Aggregations: map[string]any{
			checkAggName: map[string]any{"buckets": list},
		},
	}
}

// tagFromCheckQuery 从检查查询体中提取 clusterTag 过滤值（slurm 无 tag 时为空串）。
// 兼容 ClusterTagFilter 的 bool.should 形态：返回其中的精确 tag（忽略空 tag 分支）。
func tagFromCheckQuery(query map[string]any) string {
	body, _ := query["query"].(map[string]any)
	boolQuery, _ := body["bool"].(map[string]any)
	filters, _ := boolQuery["filter"].([]map[string]any)
	for _, filter := range filters {
		if term, _ := filter["term"].(map[string]any); term != nil {
			if tag, ok := term["job_info.clusterTag.keyword"].(string); ok {
				return tag
			}
		}
		if inner, ok := filter["bool"].(map[string]any); ok {
			should, _ := inner["should"].([]any)
			for _, s := range should {
				sm, _ := s.(map[string]any)
				term, _ := sm["term"].(map[string]any)
				if tag, ok := term["job_info.clusterTag.keyword"].(string); ok && tag != "" {
					return tag
				}
			}
		}
	}
	return ""
}

// newCheckService 构造带 fake searcher 的 Service（隔离 ES）。
func newCheckService(t *testing.T, respond func(indices []string, query map[string]any) *repository.SearchResult) (*Service, *fakeSearcher) {
	t.Helper()
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	fake := &fakeSearcher{respond: respond}
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }
	return svc, fake
}

// perTagBuckets 按 tag 键控的逐 collector 桶规格（等价模型的输入）。
type perTagBuckets map[string][]aggBucketSpec

// perCollectorReference 逐 collector 模型：按"每 tag 每 collector 探测"语义，
// 从桶规格计算 exists/new_io_ready/count/duration_sec，用于与聚合实现对照。
func perCollectorReference(specs perTagBuckets) (exists, newIO bool, count int64, duration *float64) {
	exists = false
	newIO = len(specs) > 0
	var first, last time.Time
	haveSpan := false
	timeValid := true
	for _, buckets := range specs {
		var tagCount int64
		for _, b := range buckets {
			tagCount += b.count
		}
		if tagCount > 0 {
			exists = true
		}
		if collectorCount(buckets, newIOCollector) <= 0 {
			newIO = false
		}
		if tagCount > count {
			count = tagCount
		}
		if tagCount == 0 {
			continue
		}
		for _, b := range buckets {
			if b.count == 0 {
				continue
			}
			f, okF := parseSpecTime(b.firstSeen)
			l, okL := parseSpecTime(b.lastSeen)
			if !okF || !okL {
				timeValid = false
				continue
			}
			if !haveSpan || f.Before(first) {
				first = f
			}
			if !haveSpan || l.After(last) {
				last = l
			}
			haveSpan = true
		}
	}
	if exists && timeValid && haveSpan {
		d := last.Sub(first).Seconds()
		duration = &d
	}
	return
}

func collectorCount(buckets []aggBucketSpec, collector string) int64 {
	var total int64
	for _, b := range buckets {
		if collectorFromIndexName(b.index, nil) == collector {
			total += b.count
		}
	}
	return total
}

func parseSpecTime(text string) (time.Time, bool) {
	if text == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// respondByTag 按 clusterTag 过滤值返回对应的聚合桶。
func respondByTag(byTag map[string]*repository.SearchResult) func([]string, map[string]any) *repository.SearchResult {
	return func(_ []string, query map[string]any) *repository.SearchResult {
		if result, ok := byTag[tagFromCheckQuery(query)]; ok {
			return result
		}
		return &repository.SearchResult{Aggregations: map[string]any{checkAggName: map[string]any{"buckets": []any{}}}}
	}
}

// TestCheckJobSingleAggregationPerTag 断言路径合并核心：tags=["a","a","b"] 只发 2 次
// ES 查询（每 distinct tag 1 次 terms 聚合），而非 tags×collectors=10 次；并断言
// exists/new_io_ready/count/duration_sec 与逐 collector 模型一致。
func TestCheckJobSingleAggregationPerTag(t *testing.T) {
	specs := perTagBuckets{
		"a": {
			{index: "cpumem_collector_2026.09.01", count: 3, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
			{index: "new_io_usage_collector_2026.09.01", count: 2, firstSeen: "2026-09-01T10:30:00Z", lastSeen: "2026-09-01T11:00:00Z"},
		},
		"b": {
			{index: "cpumem_collector_2026.09.01", count: 5, firstSeen: "2026-09-01T09:00:00Z", lastSeen: "2026-09-01T09:30:00Z"},
			{index: "new_io_usage_collector_2026.09.01", count: 1, firstSeen: "2026-09-01T09:05:00Z", lastSeen: "2026-09-01T09:30:00Z"},
		},
	}
	svc, fake := newCheckService(t, respondByTag(map[string]*repository.SearchResult{
		"a": aggSearchResult(specs["a"]...),
		"b": aggSearchResult(specs["b"]...),
	}))

	result := svc.CheckJob(context.Background(), condorCluster("c", "a", "a", "b"), CheckParams{JobID: "j"})
	if result.Code != 0 {
		t.Fatalf("code=%d msg=%s", result.Code, result.Message)
	}
	if got := fake.callCount(); got != 2 {
		t.Fatalf("ES 查询次数=%d，期望 2（每 distinct tag 单次聚合，非 tags×collectors）", got)
	}
	for i, query := range fake.capturedQueries() {
		if !hasCollectorTermsAgg(query) {
			t.Fatalf("查询[%d]缺少 terms collector 聚合：%#v", i, query)
		}
	}

	wantExists, wantNewIO, wantCount, wantDuration := perCollectorReference(specs)
	data := result.Data
	if data.Exists != wantExists || data.NewIOReady != wantNewIO || data.Count != wantCount {
		t.Fatalf("exists=%v new_io=%v count=%d，期望 exists=%v new_io=%v count=%d",
			data.Exists, data.NewIOReady, data.Count, wantExists, wantNewIO, wantCount)
	}
	if data.Time == nil || wantDuration == nil {
		t.Fatalf("time=%#v wantDuration=%v", data.Time, wantDuration)
	}
	if data.Time.DurationSec != *wantDuration {
		t.Fatalf("duration_sec=%v，期望 %v", data.Time.DurationSec, *wantDuration)
	}
	if data.Time.DurationSec != 7200 {
		t.Fatalf("跨 tag duration_sec=%v，期望 7200（最早 09:00Z → 最晚 11:00Z）", data.Time.DurationSec)
	}
}

// hasCollectorTermsAgg 断言查询体含 terms（field=_index）+ first_seen/last_seen 子聚合。
func hasCollectorTermsAgg(query map[string]any) bool {
	aggs, ok := query["aggs"].(map[string]any)
	if !ok {
		return false
	}
	collectorAgg, ok := aggs[checkAggName].(map[string]any)
	if !ok {
		return false
	}
	terms, ok := collectorAgg["terms"].(map[string]any)
	if !ok || terms["field"] != checkCollectorField {
		return false
	}
	subAggs, ok := collectorAgg["aggs"].(map[string]any)
	if !ok {
		return false
	}
	_, hasFirst := subAggs["first_seen"]
	_, hasLast := subAggs["last_seen"]
	return hasFirst && hasLast
}

// TestCheckJobEquivalenceWithPerCollectorModel 覆盖 empty/single/missing-new-io/invalid-time
// 场景，断言聚合结果与逐 collector 模型完全一致（duration_sec/exists/new_io_ready/count）。
func TestCheckJobEquivalenceWithPerCollectorModel(t *testing.T) {
	cases := []struct {
		name  string
		specs perTagBuckets
	}{
		{
			name: "single_sample_zero_duration",
			specs: perTagBuckets{
				"a": {{index: "cpumem_collector_2026.09.01", count: 4, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T10:00:00Z"},
					{index: "new_io_usage_collector_2026.09.01", count: 1, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T10:00:00Z"}},
			},
		},
		{
			name:  "empty_page",
			specs: perTagBuckets{"a": {}},
		},
		{
			name: "cpu_history_without_new_io",
			specs: perTagBuckets{
				"a": {{index: "cpumem_collector_2026.09.01", count: 7, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"}},
			},
		},
		{
			name: "existing_data_without_parsable_time",
			specs: perTagBuckets{
				"a": {{index: "cpumem_collector_2026.09.01", count: 3}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			byTag := make(map[string]*repository.SearchResult, len(tc.specs))
			for tag, buckets := range tc.specs {
				byTag[tag] = aggSearchResult(buckets...)
			}
			svc, _ := newCheckService(t, respondByTag(byTag))
			result := svc.CheckJob(context.Background(), condorCluster("c", "a"), CheckParams{JobID: "j"})
			if result.Code != 0 {
				t.Fatalf("code=%d msg=%s", result.Code, result.Message)
			}
			wantExists, wantNewIO, wantCount, wantDuration := perCollectorReference(tc.specs)
			data := result.Data
			if data.Exists != wantExists || data.NewIOReady != wantNewIO || data.Count != wantCount {
				t.Fatalf("exists=%v new_io=%v count=%d，期望 %v/%v/%d",
					data.Exists, data.NewIOReady, data.Count, wantExists, wantNewIO, wantCount)
			}
			if (data.Time != nil) != (wantDuration != nil) {
				t.Fatalf("time=%#v wantDuration=%v", data.Time, wantDuration)
			}
			if data.Time != nil && data.Time.DurationSec != *wantDuration {
				t.Fatalf("duration_sec=%v，期望 %v", data.Time.DurationSec, *wantDuration)
			}
		})
	}
}

// TestCheckJobReadinessRequiresNewIOOnEachDistinctTag 移植
// test_readiness_requires_new_io_on_each_distinct_tag：a,a,b 两个 distinct tag，
// 仅当两 tag 都有 new_io_usage 时 new_io_ready=true；查询数=distinct tag 数。
func TestCheckJobReadinessRequiresNewIOOnEachDistinctTag(t *testing.T) {
	cases := []struct {
		name      string
		readyTags map[string]bool
		wantReady bool
	}{
		{name: "none", readyTags: map[string]bool{}, wantReady: false},
		{name: "only_a", readyTags: map[string]bool{"a": true}, wantReady: false},
		{name: "a_and_b", readyTags: map[string]bool{"a": true, "b": true}, wantReady: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fake := newCheckService(t, func(_ []string, query map[string]any) *repository.SearchResult {
				tag := tagFromCheckQuery(query)
				cpumem := aggBucketSpec{index: "cpumem_collector_2026.09.01", count: 1, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T10:00:00Z"}
				buckets := []aggBucketSpec{cpumem}
				if tc.readyTags[tag] {
					buckets = append(buckets, aggBucketSpec{index: "new_io_usage_collector_2026.09.01", count: 1, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T10:00:00Z"})
				}
				return aggSearchResult(buckets...)
			})

			result := svc.CheckJob(context.Background(), condorCluster("c", "a", "a", "b"), CheckParams{JobID: "j"})
			if result.Code != 0 {
				t.Fatalf("code=%d msg=%s", result.Code, result.Message)
			}
			if !result.Data.Exists {
				t.Fatal("cpumem 有数据，exists 应为 true")
			}
			if result.Data.NewIOReady != tc.wantReady {
				t.Fatalf("new_io_ready=%v，期望 %v", result.Data.NewIOReady, tc.wantReady)
			}
			if got := fake.callCount(); got != 2 {
				t.Fatalf("查询次数=%d，期望 2（distinct tag）", got)
			}
		})
	}
}

// TestCheckJobRejectsMalformedAggregation 移植 test_sync_presence_rejects_invalid_response：
// 缺失/非法的聚合结构必须返回 502，不可伪装成成功存在或成功为空。
func TestCheckJobRejectsMalformedAggregation(t *testing.T) {
	responses := map[string]*repository.SearchResult{
		"missing_aggregations":     {},
		"missing_collector_bucket": {Aggregations: map[string]any{}},
		"buckets_not_a_list":       {Aggregations: map[string]any{checkAggName: map[string]any{"buckets": "oops"}}},
		"doc_count_not_numeric":    {Aggregations: map[string]any{checkAggName: map[string]any{"buckets": []any{map[string]any{"key": "cpumem_collector_x", "doc_count": "9"}}}}},
		"bucket_not_a_map":         {Aggregations: map[string]any{checkAggName: map[string]any{"buckets": []any{"oops"}}}},
	}
	for name, response := range responses {
		t.Run(name, func(t *testing.T) {
			svc, _ := newCheckService(t, func([]string, map[string]any) *repository.SearchResult { return response })
			result := svc.CheckJob(context.Background(), condorCluster("c", "a"), CheckParams{JobID: "j"})
			if result.Code != 502 {
				t.Fatalf("code=%d，期望 502", result.Code)
			}
			if result.Message != invalidPresenceMessage {
				t.Fatalf("message=%q，期望 %q", result.Message, invalidPresenceMessage)
			}
		})
	}
}

// TestCheckJobSearchFailureReturns502 断言 ES 查询失败返回 502 / presence query failed。
func TestCheckJobSearchFailureReturns502(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	svc.searcherFor = func(string) (Searcher, error) { return nil, errors.New("es down") }

	result := svc.CheckJob(context.Background(), condorCluster("c", "a"), CheckParams{JobID: "j"})
	if result.Code != 502 || result.Message != checkQueryFailedMessage {
		t.Fatalf("code=%d message=%q", result.Code, result.Message)
	}
}

// TestCheckJobSlurmSingleUnfilteredSearch 断言 slurm 只查一次且不带 clusterTag 过滤
// （对齐 router.py：slurm 用 cluster_name 直查、monitoring_time 以 [None] 聚合）。
func TestCheckJobSlurmSingleUnfilteredSearch(t *testing.T) {
	svc, fake := newCheckService(t, func(_ []string, query map[string]any) *repository.SearchResult {
		if tag := tagFromCheckQuery(query); tag != "" {
			t.Fatalf("slurm 不应带 clusterTag 过滤：%q", tag)
		}
		return aggSearchResult(
			aggBucketSpec{index: "cpumem_collector_2026.09.01", count: 2, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
			aggBucketSpec{index: "new_io_usage_collector_2026.09.01", count: 1, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
		)
	})

	result := svc.CheckJob(context.Background(), slurmCluster("c", "tag"), CheckParams{JobID: "j"})
	if result.Code != 0 {
		t.Fatalf("code=%d msg=%s", result.Code, result.Message)
	}
	if got := fake.callCount(); got != 1 {
		t.Fatalf("slurm 查询次数=%d，期望 1", got)
	}
	if !result.Data.Exists || !result.Data.NewIOReady || result.Data.Time.DurationSec != 3600 {
		t.Fatalf("data=%#v", result.Data)
	}
}

// 仅从授权 tag 的样本提取节点；跨 tag 去重，并且有数据但无 hostname 时不伪造节点。
func TestCheckJobReportsObservedHosts(t *testing.T) {
	svc, _ := newCheckService(t, respondByTag(map[string]*repository.SearchResult{
		"a": {
			Aggregations: map[string]any{
				checkAggName: map[string]any{"buckets": []any{map[string]any{
					"key": "cpumem_collector_2026.09.23", "doc_count": float64(2),
					"first_seen": map[string]any{"value_as_string": "2026-09-23T12:45:04Z"},
					"last_seen":  map[string]any{"value_as_string": "2026-09-23T12:45:09Z"},
				}}},
				"observed_hosts": map[string]any{"buckets": []any{
					map[string]any{"key": "node-b", "doc_count": float64(1)},
					map[string]any{"key": "node-a", "doc_count": float64(1)},
				}},
			},
		},
		"b": {
			Aggregations: map[string]any{
				checkAggName: map[string]any{"buckets": []any{map[string]any{
					"key": "cpumem_collector_2026.09.23", "doc_count": float64(1),
					"first_seen": map[string]any{"value_as_string": "2026-09-23T12:45:05Z"},
					"last_seen":  map[string]any{"value_as_string": "2026-09-23T12:45:05Z"},
				}}},
				"observed_hosts": map[string]any{"buckets": []any{map[string]any{"key": "node-a", "doc_count": float64(1)}}},
			},
		},
	}))
	result := svc.CheckJob(context.Background(), condorCluster("c", "a", "b"), CheckParams{JobID: "j"})
	if result.Code != 0 || result.Data == nil || !slices.Equal(result.Data.ObservedHosts, []string{"node-a", "node-b"}) {
		t.Fatalf("result=%+v", result)
	}
}

// TestCheckJobEmptyTags 断言无 tag 时 exists/new_io_ready 为 false 且不发查询。
func TestCheckJobEmptyTags(t *testing.T) {
	svc, fake := newCheckService(t, func([]string, map[string]any) *repository.SearchResult {
		return aggSearchResult()
	})
	rc := condorCluster("c")
	result := svc.CheckJob(context.Background(), rc, CheckParams{JobID: "j"})
	if result.Code != 0 {
		t.Fatalf("code=%d", result.Code)
	}
	if result.Data.Exists || result.Data.NewIOReady || result.Data.Time != nil {
		t.Fatalf("data=%#v", result.Data)
	}
	if fake.callCount() != 0 {
		t.Fatalf("无 tag 不应查询：%d", fake.callCount())
	}
}

// TestCollectorFromIndexName 覆盖含下划线与旧站点前缀两类索引名。
func TestCollectorFromIndexName(t *testing.T) {
	cfg := testConfig(t)
	reg := cfg.Registry
	cases := map[string]string{
		"cpumem_collector_2026.09.01":       "cpumem",
		"new_io_usage_collector_2026.09.01": "new_io_usage",
		"fs_metadata_collector_2026.09.01":  "fs_metadata",
		"sz01_cpumem_collector_2026.04.27":  "cpumem",
		"not-an-index":                      "",
	}
	for index, want := range cases {
		if got := collectorFromIndexName(index, reg); got != want {
			t.Fatalf("collectorFromIndexName(%q)=%q，期望 %q", index, got, want)
		}
	}
}
