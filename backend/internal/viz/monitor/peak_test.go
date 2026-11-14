// peak_test.go PeakByJobs 契约测试：查询体形状（逐 ref 下界 + max 聚合字段）、
// KiB→MiB 换算、输出对齐与去重、TTL 缓存（新鲜轮次不发查询）、无开始时间跳过、
// ES 失败向上返回错误（降级语义由 vizapi 承担）。
package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/joblens/tap/internal/repository"
)

// newPeakService 构造带 fake searcher 与可控时钟的 Service（隔离 ES）。
func newPeakService(t *testing.T, respond func(indices []string, query map[string]any) *repository.SearchResult) (*Service, *fakeSearcher, *time.Time) {
	t.Helper()
	cfg := testConfig(t)
	svc := NewService(cfg, nil, nil)
	fake := &fakeSearcher{respond: respond}
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }
	current := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	clock := &current
	svc.now = func() time.Time { return *clock }
	return svc, fake, clock
}

// peakAggResponse 构造 by_ref 具名桶响应：refs 下标 → max mem_rss_kb（KiB）。
func peakAggResponse(values map[int]float64) *repository.SearchResult {
	buckets := map[string]any{}
	for index, value := range values {
		buckets[latestBucketKey(index)] = map[string]any{
			"doc_count": 1,
			"mem_max":   map[string]any{"value": value},
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"by_ref": map[string]any{"buckets": buckets},
	})
	aggs := map[string]any{}
	_ = json.Unmarshal(payload, &aggs)
	return &repository.SearchResult{Aggregations: aggs}
}

func TestPeakByJobsQueryShape(t *testing.T) {
	svc, fake, _ := newPeakService(t, func(_ []string, _ map[string]any) *repository.SearchResult {
		return peakAggResponse(map[int]float64{0: 2048 /* KiB → 2 MiB */})
	})
	refs := []PeakRef{
		{JobID: "1.0", Tag: "tagA", Since: "2026-11-01 08:00:00"},  // 上海裸格式
		{JobID: "2.0", Tag: "tagB", Since: "2026-11-02T00:00:00Z"}, // RFC3339
	}
	got, err := svc.PeakByJobs(context.Background(), condorCluster("c"), refs)
	if err != nil {
		t.Fatalf("PeakByJobs: %v", err)
	}
	if fake.calls != 1 {
		t.Fatalf("应恰好一次 ES 查询，实际 %d", fake.calls)
	}
	if len(got) != 2 || got[0].MemMaxMB != 2 || got[1].MemMaxMB != 0 {
		t.Fatalf("输出对齐/换算错误：%#v", got)
	}
	query := fake.queries[0]
	encoded, _ := json.Marshal(query)
	var body struct {
		Size int `json:"size"`
		Aggs struct {
			ByRef struct {
				Filters struct {
					Filters map[string]struct {
						Bool struct {
							Filter []struct {
								Range map[string]map[string]string `json:"range"`
							} `json:"filter"`
						} `json:"bool"`
					} `json:"filters"`
				} `json:"filters"`
				Aggs struct {
					MemMax struct {
						Max struct {
							Field string `json:"field"`
						} `json:"max"`
					} `json:"mem_max"`
				} `json:"aggs"`
			} `json:"by_ref"`
		} `json:"aggs"`
	}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("查询体不是合法 JSON 聚合形状：%v", err)
	}
	if body.Size != 0 {
		t.Fatalf("size 应为 0（纯聚合）：%d", body.Size)
	}
	if field := body.Aggs.ByRef.Aggs.MemMax.Max.Field; field != "data.summary.mem_rss_kb" {
		t.Fatalf("max 聚合字段错误：%q", field)
	}
	// 逐 ref 下界：上海裸格式归一为 RFC3339 带时区（+08:00），不做 UTC 猜测。
	ref0 := body.Aggs.ByRef.Filters.Filters["ref_0"]
	if len(ref0.Bool.Filter) != 2 {
		t.Fatalf("桶内应有配对 + 时间下界两个 filter：%+v", ref0.Bool.Filter)
	}
	if gte := ref0.Bool.Filter[1].Range["@timestamp"]["gte"]; gte != "2026-11-01T00:00:00Z" {
		t.Fatalf("ref_0 下界应为上海 08:00 归一后的 UTC：%q", gte)
	}
	ref1 := body.Aggs.ByRef.Filters.Filters["ref_1"]
	if gte := ref1.Bool.Filter[1].Range["@timestamp"]["gte"]; gte != "2026-11-02T00:00:00Z" {
		t.Fatalf("ref_1 下界应原样 RFC3339：%q", gte)
	}
}

func TestPeakByJobsCacheTTL(t *testing.T) {
	svc, fake, clock := newPeakService(t, func(_ []string, _ map[string]any) *repository.SearchResult {
		return peakAggResponse(map[int]float64{0: 4096})
	})
	refs := []PeakRef{{JobID: "1.0", Tag: "tagA", Since: "2026-11-01 08:00:00"}}
	for i := 0; i < 3; i++ {
		got, err := svc.PeakByJobs(context.Background(), condorCluster("c"), refs)
		if err != nil {
			t.Fatalf("第 %d 次调用: %v", i+1, err)
		}
		if got[0].MemMaxMB != 4 {
			t.Fatalf("第 %d 次峰值应为 4 MiB：%#v", i+1, got[0])
		}
		*clock = clock.Add(peakCacheTTL / 4) // TTL 内：不重算（3 次共 0.5 TTL）
	}
	if fake.calls != 1 {
		t.Fatalf("TTL 内应只有 1 次 ES 查询，实际 %d", fake.calls)
	}
	*clock = clock.Add(peakCacheTTL) // 过期：重算
	if _, err := svc.PeakByJobs(context.Background(), condorCluster("c"), refs); err != nil {
		t.Fatalf("过期重算: %v", err)
	}
	if fake.calls != 2 {
		t.Fatalf("过期后应重算（2 次查询），实际 %d", fake.calls)
	}
}

func TestPeakByJobsSkipsMissingSince(t *testing.T) {
	svc, fake, _ := newPeakService(t, func(_ []string, _ map[string]any) *repository.SearchResult {
		t.Fatal("无开始时间的 ref 不应触发 ES 查询")
		return nil
	})
	got, err := svc.PeakByJobs(context.Background(), condorCluster("c"), []PeakRef{
		{JobID: "1.0", Tag: "tagA", Since: ""},
		{JobID: "2.0", Tag: "tagA", Since: "not-a-time"},
	})
	if err != nil {
		t.Fatalf("PeakByJobs: %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("全部无下界时不应查询，实际 %d 次", fake.calls)
	}
	if got[0].MemMaxMB != 0 || got[1].MemMaxMB != 0 {
		t.Fatalf("无下界峰值应为 0：%#v", got)
	}
}

func TestPeakByJobsDedupesAndAligns(t *testing.T) {
	svc, _, _ := newPeakService(t, func(_ []string, query map[string]any) *repository.SearchResult {
		encoded, _ := json.Marshal(query)
		var body struct {
			Aggs struct {
				ByRef struct {
					Filters struct {
						Filters map[string]any `json:"filters"`
					} `json:"filters"`
				} `json:"by_ref"`
			} `json:"aggs"`
		}
		if err := json.Unmarshal(encoded, &body); err != nil {
			t.Fatalf("查询体解析：%v", err)
		}
		if len(body.Aggs.ByRef.Filters.Filters) != 1 {
			t.Fatalf("重复配对应合并为一桶，实际 %d", len(body.Aggs.ByRef.Filters.Filters))
		}
		return peakAggResponse(map[int]float64{0: 1024})
	})
	got, err := svc.PeakByJobs(context.Background(), condorCluster("c"), []PeakRef{
		{JobID: "1.0", Tag: "tagA", Since: "2026-11-01 08:00:00"},
		{JobID: "1.0", Tag: "tagA", Since: "2026-11-01 08:00:00"}, // 重复配对
	})
	if err != nil {
		t.Fatalf("PeakByJobs: %v", err)
	}
	if len(got) != 2 || got[0].MemMaxMB != 1 || got[1].MemMaxMB != 1 {
		t.Fatalf("重复配对的所有下标共享峰值：%#v", got)
	}
}

func TestPeakByJobsEmptyRefs(t *testing.T) {
	svc, _, _ := newPeakService(t, nil)
	got, err := svc.PeakByJobs(context.Background(), condorCluster("c"), nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("空 refs 应返回空切片无查询：%#v %v", got, err)
	}
}

func TestPeakByJobsSearchError(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, nil, nil)
	svc.searcherFor = func(string) (Searcher, error) {
		return nil, errors.New("es down")
	}
	if _, err := svc.PeakByJobs(context.Background(), condorCluster("c"), []PeakRef{
		{JobID: "1.0", Tag: "tagA", Since: "2026-11-01 08:00:00"},
	}); err == nil {
		t.Fatal("ES 失败应向上返回错误（降级由 vizapi 决定）")
	}
}
