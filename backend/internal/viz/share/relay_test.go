// relay_test.go 移植 legacy/backend/tests/test_relay.py 的聚合/缓存断言。
//
// 合并说明：legacy 的「20 页 TAP HTTP 循环」已改为单条 PIT 流消费，页数/记录/
// 墙钟预算语义保留（pages_fetched 上限 20、超预算 truncated、失败不缓存）。
package share

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// fakeRelaySource 是可注入的分页替身：按 pages 顺序回调 sink，并记录调用。
type fakeRelaySource struct {
	pages [][]model.Record
	err   error
	calls []fakeRelayCall
}

// fakeRelayCall 记录单次 Consume 的入参。
type fakeRelayCall struct {
	clusterRef string
	specs      []service.BranchSpec
}

// Consume 实现 RelaySource。
func (f *fakeRelaySource) Consume(_ context.Context, clusterRef string, specs []service.BranchSpec, sink func([]model.Record) error) error {
	f.calls = append(f.calls, fakeRelayCall{clusterRef: clusterRef, specs: specs})
	for _, page := range f.pages {
		if err := sink(page); err != nil {
			return err
		}
	}
	return f.err
}

// record 构造测试记录（collector + 序号写入 Time 便于断言顺序）。
func record(index int) model.Record {
	return model.Record{Collector: "cpumem", Time: "t", Data: map[string]any{"i": index}}
}

// TestAggregatesAllPagesInOrder 对齐 test_aggregates_all_pages_in_order：
// 多页按序聚合，pages_fetched=页数，total=记录数，未截断。
func TestAggregatesAllPagesInOrder(t *testing.T) {
	src := &fakeRelaySource{pages: [][]model.Record{
		{record(1), record(2)},
		{record(3)},
		{record(4), record(5)},
	}}
	agg, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "cluster-a", ClusterType: "slurm", JobID: "123.0",
		Collectors: []string{"cpumem"},
	})
	if err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	want := []int{1, 2, 3, 4, 5}
	if len(agg.Records) != len(want) {
		t.Fatalf("records=%d want=%d", len(agg.Records), len(want))
	}
	for i, recordValue := range agg.Records {
		if recordValue.Data["i"] != want[i] {
			t.Fatalf("records[%d].i=%v want=%d", i, recordValue.Data["i"], want[i])
		}
	}
	if agg.Pagination != (Pagination{Total: 5, HasMore: false, Truncated: false, PagesFetched: 3}) {
		t.Fatalf("pagination=%+v", agg.Pagination)
	}
	if len(src.calls) != 1 || src.calls[0].clusterRef != "cluster-a" {
		t.Fatalf("calls=%+v", src.calls)
	}
}

// TestTruncatesAtPageCap 对齐 test_truncates_at_page_cap：
// 25 页 → 只消费 20 页，truncated/has_more=true，records=20。
func TestTruncatesAtPageCap(t *testing.T) {
	pages := make([][]model.Record, 25)
	for i := range pages {
		pages[i] = []model.Record{record(i)}
	}
	src := &fakeRelaySource{pages: pages}
	agg, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "cluster-a", ClusterType: "slurm", JobID: "123.0",
		Collectors: []string{"cpumem"},
	})
	if err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	if agg.Pagination.PagesFetched != RelayPageCap {
		t.Fatalf("pages_fetched=%d want=%d", agg.Pagination.PagesFetched, RelayPageCap)
	}
	if !agg.Pagination.Truncated || !agg.Pagination.HasMore {
		t.Fatalf("truncated/has_more=%v/%v want=true/true", agg.Pagination.Truncated, agg.Pagination.HasMore)
	}
	if len(agg.Records) != RelayPageCap {
		t.Fatalf("records=%d want=%d", len(agg.Records), RelayPageCap)
	}
	if agg.TruncationReason != "record_limit" {
		t.Fatalf("truncation_reason=%q want=record_limit", agg.TruncationReason)
	}
}

// TestFullRangeSpecs 对齐 test_time_range_query_passes_from_to 的 full_range 分支：
// 无 from/to → 分支 FullRange=true 且 From/To 为空。
func TestFullRangeSpecs(t *testing.T) {
	src := &fakeRelaySource{pages: [][]model.Record{{record(1)}}}
	if _, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "cluster-a", ClusterType: "slurm", JobID: "1", Collectors: []string{"cpumem", "net"},
	}); err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	if len(src.calls) != 1 || len(src.calls[0].specs) != 2 {
		t.Fatalf("calls=%+v", src.calls)
	}
	for _, spec := range src.calls[0].specs {
		if !spec.FullRange || spec.From != "" || spec.To != "" {
			t.Fatalf("spec=%+v want FullRange=true From/To empty", spec)
		}
	}
}

// TestTimeRangeSpecs 对齐 test_time_range_query_passes_from_to：
// 带 from/to → FullRange=false 且 From/To 透传。
func TestTimeRangeSpecs(t *testing.T) {
	src := &fakeRelaySource{pages: [][]model.Record{{record(1)}}}
	if _, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "c", ClusterType: "slurm", JobID: "1", Collectors: []string{"cpumem"},
		FromTime: "2026-01-01T00:00:00Z", ToTime: "2026-01-02T00:00:00Z",
	}); err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	spec := src.calls[0].specs[0]
	if spec.FullRange || spec.From != "2026-01-01T00:00:00Z" || spec.To != "2026-01-02T00:00:00Z" {
		t.Fatalf("spec=%+v", spec)
	}
}

// TestEmptyRecordsSuccess 对齐 test_empty_records_returns_200_with_empty_list：
// 空页返回空列表成功（非错误），且页循环至少完成一次 fetch → pages_fetched=1。
func TestEmptyRecordsSuccess(t *testing.T) {
	src := &fakeRelaySource{pages: [][]model.Record{{}}}
	agg, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "c", ClusterType: "slurm", JobID: "1", Collectors: []string{"cpumem"},
	})
	if err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	if len(agg.Records) != 0 || agg.Pagination.Truncated || agg.Pagination.HasMore {
		t.Fatalf("agg=%+v", agg)
	}
	if agg.Pagination.PagesFetched != 1 {
		t.Fatalf("pages_fetched=%d want=1", agg.Pagination.PagesFetched)
	}
}

// TestEmptyFetchWithoutRecordsCountsOnePage：上游正常返回但未交付任何批次（真实空结果：
// PIT 直接 EOF、sink 从未被调用）时，pages_fetched 仍为 1（对齐 legacy 空结果计 1 页）。
func TestEmptyFetchWithoutRecordsCountsOnePage(t *testing.T) {
	src := &fakeRelaySource{}
	agg, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "c", ClusterType: "slurm", JobID: "1", Collectors: []string{"cpumem"},
	})
	if err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	if len(agg.Records) != 0 || agg.Pagination.Truncated || agg.Pagination.HasMore {
		t.Fatalf("agg=%+v", agg)
	}
	if agg.Pagination.PagesFetched != 1 {
		t.Fatalf("pages_fetched=%d want=1", agg.Pagination.PagesFetched)
	}
}

// TestUpstreamFailurePropagates 对齐 test_tap_failure_returns_502_without_token：
// 上游错误原样上抛（由端点映射 502），不缓存。
func TestUpstreamFailurePropagates(t *testing.T) {
	src := &fakeRelaySource{err: errors.New("TAP unavailable")}
	if _, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "c", ClusterType: "slurm", JobID: "1", Collectors: []string{"cpumem"},
	}); err == nil {
		t.Fatal("want error")
	}
}

// TestCondorOpensOnePITPerTag：condor 多 tag 每 tag 一条 PIT 流。
func TestCondorOpensOnePITPerTag(t *testing.T) {
	src := &fakeRelaySource{}
	if _, err := AggregateJobData(context.Background(), src, RelayInput{
		ClusterName: "c", ClusterType: "condor", Tags: []string{"a", "b"}, JobID: "1",
		Collectors: []string{"cpumem"},
	}); err != nil {
		t.Fatalf("AggregateJobData: %v", err)
	}
	if len(src.calls) != 2 || src.calls[0].clusterRef != "c:a" || src.calls[1].clusterRef != "c:b" {
		t.Fatalf("calls=%+v", src.calls)
	}
}

// TestTTLCacheExpiresEntries 对齐 test_ttl_cache_expires_entries。
func TestTTLCacheExpiresEntries(t *testing.T) {
	now := time.Now()
	cache := NewTTLCache(50*time.Millisecond, 4, 1000)
	cache.now = func() time.Time { return now }
	cache.Set("k", map[string]any{"v": 1})
	if value, ok := cache.Get("k"); !ok || value.(map[string]any)["v"] != 1 {
		t.Fatalf("hit=%v value=%v", ok, value)
	}
	now = now.Add(80 * time.Millisecond)
	if _, ok := cache.Get("k"); ok {
		t.Fatal("expired entry still present")
	}
}

// TestTTLCacheEvictsLeastRecentlyUsed 对齐 test_ttl_cache_evicts_least_recently_used_beyond_capacity。
func TestTTLCacheEvictsLeastRecentlyUsed(t *testing.T) {
	cache := NewTTLCache(time.Minute, 2, 1000)
	cache.Set("a", 1)
	cache.Set("b", 2)
	if value, _ := cache.Get("a"); value != 1 {
		t.Fatalf("a=%v", value)
	}
	cache.Set("c", 3)
	if _, ok := cache.Get("b"); ok {
		t.Fatal("b should be evicted")
	}
	if value, _ := cache.Get("a"); value != 1 {
		t.Fatalf("a=%v", value)
	}
	if value, _ := cache.Get("c"); value != 3 {
		t.Fatalf("c=%v", value)
	}
}

// TestTTLCacheSkipsOversizeEntries 对齐 test_ttl_cache_skips_oversize_entries。
func TestTTLCacheSkipsOversizeEntries(t *testing.T) {
	cache := NewTTLCache(time.Minute, 4, 10)
	cache.Set("big", map[string]any{"payload": "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"})
	if _, ok := cache.Get("big"); ok {
		t.Fatal("oversize entry should not be cached")
	}
}
