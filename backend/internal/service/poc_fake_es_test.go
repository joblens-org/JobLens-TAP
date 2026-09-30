package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type pocHit struct {
	Index string
	Time  string
	ID    string
	Doc   map[string]any
}

type pocFakeES struct {
	mu       sync.Mutex
	hits     []pocHit
	pitOpens int
	pitClose int
	searches int
	openIdx  []string
	searchAt []time.Time // 每次 _search 到达时刻（预取重叠断言用）
}

func newPocFakeES() *pocFakeES { return &pocFakeES{} }

func (f *pocFakeES) add(index, ts, id string, doc map[string]any) {
	f.hits = append(f.hits, pocHit{Index: index, Time: ts, ID: id, Doc: doc})
}

func (f *pocFakeES) counts() (int, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pitOpens, f.pitClose, f.searches
}

func (f *pocFakeES) searchTimes() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.searchAt...)
}

// extractTermFilter 从 bool.filter 中提取指定字段的 term 过滤值（含 ClusterTagFilter
// 的 bool.should 形态；空 tag 分支会作为 "" 一并返回，供 fake ES 复现容错匹配）。
func extractTermFilter(q map[string]any, field string) []string {
	if q == nil {
		return nil
	}
	b, ok := q["bool"].(map[string]any)
	if !ok {
		return nil
	}
	filters, _ := b["filter"].([]any)
	var out []string
	for _, f := range filters {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		if term, ok := fm["term"].(map[string]any); ok {
			if v, ok := term[field].(string); ok {
				out = append(out, v)
			}
			continue
		}
		if inner, ok := fm["bool"].(map[string]any); ok {
			should, _ := inner["should"].([]any)
			for _, s := range should {
				sm, _ := s.(map[string]any)
				term, _ := sm["term"].(map[string]any)
				if v, ok := term[field].(string); ok {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

func pitIndicesFromPath(p string) []string {
	trimmed := strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/_pit")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func extractIndexTerms(q map[string]any) []string {
	if q == nil {
		return nil
	}
	if terms, ok := q["terms"].(map[string]any); ok {
		if idx, ok := terms["_index"].([]any); ok {
			return toStrings(idx)
		}
	}
	b, ok := q["bool"].(map[string]any)
	if !ok {
		return nil
	}
	filters, _ := b["filter"].([]any)
	var out []string
	for _, f := range filters {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		terms, ok := fm["terms"].(map[string]any)
		if !ok {
			continue
		}
		if idx, ok := terms["_index"].([]any); ok {
			out = append(out, toStrings(idx)...)
		}
	}
	return out
}

func toStrings(xs []any) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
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

// hitHasTag 判断文档的 job_info.clusterTag 是否命中 tag 过滤集。
func hitHasTag(h pocHit, tags []string) bool {
	ji, _ := h.Doc["job_info"].(map[string]any)
	if ji == nil {
		return false
	}
	tag, _ := ji["clusterTag"].(string)
	return containsStr(tags, tag)
}

func (f *pocFakeES) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("X-Elastic-Product", "Elasticsearch")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": map[string]any{"number": "9.1.3"}})
		case strings.HasSuffix(r.URL.Path, "_pit") && r.Method == http.MethodPost:
			f.mu.Lock()
			f.pitOpens++
			f.openIdx = pitIndicesFromPath(r.URL.Path)
			f.mu.Unlock()
			w.Header().Set("X-Elastic-Product", "Elasticsearch")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "poc-pit-1", "succeeded": true})
		case strings.HasSuffix(r.URL.Path, "_pit") && r.Method == http.MethodDelete:
			f.mu.Lock()
			f.pitClose++
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"succeeded": true, "num_freed": 1})
		case strings.HasSuffix(r.URL.Path, "_search"):
			f.handleSearch(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
}

func (f *pocFakeES) handleSearch(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Size        int            `json:"size"`
		SearchAfter []any          `json:"search_after"`
		Query       map[string]any `json:"query"`
	}
	_ = json.Unmarshal(raw, &body)

	f.mu.Lock()
	f.searches++
	f.searchAt = append(f.searchAt, time.Now())
	all := append([]pocHit(nil), f.hits...)
	f.mu.Unlock()

	wanted := extractIndexTerms(body.Query)
	wantedTags := extractTermFilter(body.Query, "job_info.clusterTag.keyword")
	candidates := make([]pocHit, 0, len(all))
	for _, h := range all {
		if len(wanted) > 0 && !containsStr(wanted, h.Index) {
			continue
		}
		if len(wantedTags) > 0 && !hitHasTag(h, wantedTags) {
			continue
		}
		candidates = append(candidates, h)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Time != candidates[j].Time {
			return candidates[i].Time > candidates[j].Time
		}
		return candidates[i].ID > candidates[j].ID
	})

	start := 0
	if len(body.SearchAfter) >= 2 {
		afterTime, _ := body.SearchAfter[0].(string)
		afterID, _ := body.SearchAfter[1].(string)
		for i, h := range candidates {
			if h.Time == afterTime && h.ID == afterID {
				start = i + 1
				break
			}
		}
	}
	size := body.Size
	if size <= 0 {
		size = 10
	}
	end := start + size
	if end > len(candidates) {
		end = len(candidates)
	}
	page := candidates[start:end]
	out := make([]map[string]any, 0, len(page))
	for _, h := range page {
		src := map[string]any{"@timestamp": h.Time}
		for k, v := range h.Doc {
			src[k] = v
		}
		out = append(out, map[string]any{
			"_id":     h.ID,
			"_index":  h.Index,
			"_score":  1.0,
			"sort":    []any{h.Time, h.ID},
			"_source": src,
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"took":      1,
		"timed_out": false,
		"hits": map[string]any{
			"total": map[string]any{"value": len(candidates), "relation": "eq"},
			"hits":  out,
		},
	})
}

func TestPOCFakeESRoutesByIndexFilter(t *testing.T) {
	f := newPocFakeES()
	f.add("cpumem_collector_2026.09.17", "2026-09-17T10:00:01+08:00", "a1", map[string]any{"data": map[string]any{"summary": map[string]any{"cpuPercent": 1.0}}})
	f.add("new_io_usage_collector_2026.09.17", "2026-09-17T10:00:02+08:00", "b1", map[string]any{"data": map[string]any{"job_total": map[string]any{"rchar": 2.0}}})

	srv := f.server(t)
	defer srv.Close()

	post := func(body string) map[string]any {
		resp, err := http.Post(srv.URL+"/_search", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	out := post(`{"size":10,"query":{"terms":{"_index":["cpumem_collector_2026.09.17"]}},"sort":[{"@timestamp":{"order":"desc"}},{"_shard_doc":"asc"}]}`)
	hits := out["hits"].(map[string]any)["hits"].([]any)
	if len(hits) != 1 {
		t.Fatalf("want 1 hit, got %d", len(hits))
	}
	if got := hits[0].(map[string]any)["_index"]; got != "cpumem_collector_2026.09.17" {
		t.Fatalf("index filter leaked: %v", got)
	}

	out = post(`{"size":10,"query":{"terms":{"_index":["new_io_usage_collector_2026.09.17"]}},"sort":[{"@timestamp":{"order":"desc"}},{"_shard_doc":"asc"}]}`)
	hits = out["hits"].(map[string]any)["hits"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["_index"] != "new_io_usage_collector_2026.09.17" {
		t.Fatalf("new_io filter failed: %+v", hits)
	}

	if opens, closes, searches := f.counts(); opens != 0 || closes != 0 || searches != 2 {
		t.Fatalf("counts opens=%d closes=%d searches=%d", opens, closes, searches)
	}
}

func TestPOCFakeESPagingAndPITCounts(t *testing.T) {
	f := newPocFakeES()
	for i := 0; i < 5; i++ {
		f.add("cpumem_collector_2026.09.17",
			"2026-09-17T10:00:0"+string(rune('0'+i))+"+08:00",
			"a"+string(rune('0'+i)),
			map[string]any{"data": map[string]any{"summary": map[string]any{"cpuPercent": float64(i)}}})
	}
	srv := f.server(t)
	defer srv.Close()

	post := func(body string) map[string]any {
		resp, err := http.Post(srv.URL+"/_search", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	page1 := post(`{"size":2,"query":{"bool":{"filter":[{"terms":{"_index":["cpumem_collector_2026.09.17"]}}]}},"sort":[{"@timestamp":{"order":"desc"}},{"_shard_doc":"asc"}]}`)
	hits1 := page1["hits"].(map[string]any)["hits"].([]any)
	if len(hits1) != 2 {
		t.Fatalf("page1 want 2 hits, got %d", len(hits1))
	}
	last := hits1[len(hits1)-1].(map[string]any)["sort"].([]any)
	after, _ := json.Marshal(last)
	page2 := post(`{"size":2,"search_after":` + string(after) + `,"query":{"bool":{"filter":[{"terms":{"_index":["cpumem_collector_2026.09.17"]}}]}},"sort":[{"@timestamp":{"order":"desc"}},{"_shard_doc":"asc"}]}`)
	hits2 := page2["hits"].(map[string]any)["hits"].([]any)
	if len(hits2) != 2 {
		t.Fatalf("page2 want 2 hits, got %d", len(hits2))
	}
	if hits1[0].(map[string]any)["_id"] == hits2[0].(map[string]any)["_id"] {
		t.Fatalf("paging repeated page1 content")
	}
}
