package monitor

// latest_test.go 固化 LatestByJobs 的配对授权边界与字段级合并语义（Task 2）：
//   - 查询体：时间窗 + 一 ref 一配对子句（禁止拆成两个独立 terms）+ 具名 filters 分桶
//   - 行为：配对隔离反例（①）、双 tag 同 jobid 两行保留（②）、字段级合并（③）、
//     输出按 refs 顺序（④）、空 refs 不发查询（⑤）、.keyword 与 routing 空串（⑥）、
//     空 tag 拒绝（⑦）、refs 去重合并为一桶（⑧）
//
// fake searcher 回放方式：按查询体里的具名 filters 对内存文档求值（term 精确相等），
// 模拟 ES 的 filters+top_hits 语义——不匹配任何 ref 配对的文档不入桶，因此
// 配对隔离是行为级断言，而非仅断言查询体形状。

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/joblens/tap/internal/repository"
)

// latestSearcher 记录每次查询的索引/查询体/routing 并回放聚合响应。
type latestSearcher struct {
	mu       sync.Mutex
	indices  [][]string
	queries  []map[string]any
	routings []string
	respond  func(indices []string, query map[string]any) *repository.SearchResult
}

func (f *latestSearcher) Search(_ context.Context, indices []string, query map[string]any, routing string, _ ...int64) (*repository.SearchResult, error) {
	f.mu.Lock()
	f.indices = append(f.indices, indices)
	f.queries = append(f.queries, query)
	f.routings = append(f.routings, routing)
	respond := f.respond
	f.mu.Unlock()
	if respond != nil {
		return respond(indices, query), nil
	}
	return &repository.SearchResult{}, nil
}

// latestCallCount 返回已发生的查询次数。
func (f *latestSearcher) latestCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

// newLatestService 构造只依赖 searcherFor 的服务（LatestByJobs 不触碰 query/timeseries）。
func newLatestService(t *testing.T, fake *latestSearcher) *Service {
	t.Helper()
	svc := NewService(testConfig(t), nil, nil)
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }
	return svc
}

// latestSource 构造带 job_info 配对与 data 负载的文档 _source。
func latestSource(tag, jobID, ts string, data map[string]any) map[string]any {
	return map[string]any{
		"@timestamp": ts,
		"job_info":   map[string]any{"clusterTag": tag, "NativeJobID": jobID},
		"data":       data,
	}
}

// latestDoc 是回放用内存文档（对齐 ES _source 最小形状）。
type latestDoc struct {
	family    string // 所属采集器族：cpumem / net
	timestamp string // RFC3339 同一时区下字符串比较即时间比较
	source    map[string]any
}

func latestCPUMemDoc(tag, jobID, ts string, data map[string]any) latestDoc {
	return latestDoc{family: "cpumem", timestamp: ts, source: latestSource(tag, jobID, ts, data)}
}

func latestNetDoc(tag, jobID, ts string, data map[string]any) latestDoc {
	return latestDoc{family: "net", timestamp: ts, source: latestSource(tag, jobID, ts, data)}
}

// respondLatestDocs 按查询体的具名 filters 对内存文档求值并回放 filters+top_hits 聚合。
// 语义对齐 ES：不匹配任何 ref 配对的文档不入桶（配对隔离的负例来源）。
func respondLatestDocs(docs []latestDoc) func([]string, map[string]any) *repository.SearchResult {
	return func(indices []string, query map[string]any) *repository.SearchResult {
		family := collectorFromIndex(indices[0])
		named := latestMap(latestMap(latestMap(latestMap(query["aggs"])[latestAggName])["filters"])["filters"])
		buckets := map[string]any{}
		for key, rawFilter := range named {
			var best latestDoc
			found := false
			for _, doc := range docs {
				if doc.family != family || !latestDocMatches(doc.source, rawFilter) {
					continue
				}
				if !found || doc.timestamp > best.timestamp {
					best, found = doc, true
				}
			}
			if !found {
				buckets[key] = map[string]any{
					"doc_count":       0,
					latestHitsAggName: map[string]any{"hits": map[string]any{"hits": []any{}}},
				}
				continue
			}
			buckets[key] = map[string]any{
				"doc_count": 1,
				latestHitsAggName: map[string]any{"hits": map[string]any{"hits": []any{
					map[string]any{"_index": indices[0], "_source": best.source},
				}}},
			}
		}
		return &repository.SearchResult{
			Aggregations: map[string]any{latestAggName: map[string]any{"buckets": buckets}},
		}
	}
}

// latestDocMatches 判定文档是否命中 ref 配对过滤（bool.filter 的全部 term 精确相等）。
// .keyword 是索引期子字段，_source 上不存在，按去掉后缀的路径取值。
func latestDocMatches(source map[string]any, filter any) bool {
	for _, rawTerm := range latestFilterTerms(latestMap(latestMap(filter)["bool"])["filter"]) {
		for field, want := range latestMap(latestMap(rawTerm)["term"]) {
			got, ok := latestSourceField(source, field)
			if !ok || fmt.Sprint(got) != fmt.Sprint(want) {
				return false
			}
		}
	}
	return true
}

// latestFilterTerms 兼容 []map[string]any（实现侧构造）与 []any（JSON 解码）两种列表。
func latestFilterTerms(raw any) []map[string]any {
	switch terms := raw.(type) {
	case []map[string]any:
		return terms
	case []any:
		out := make([]map[string]any, 0, len(terms))
		for _, item := range terms {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func latestMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// latestSourceField 按 dot 路径取值；未命中且带 .keyword 后缀时回退去掉后缀的路径。
func latestSourceField(source map[string]any, field string) (any, bool) {
	if value, ok := latestLookupPath(source, field); ok {
		return value, true
	}
	if trimmed, ok := strings.CutSuffix(field, ".keyword"); ok {
		return latestLookupPath(source, trimmed)
	}
	return nil, false
}

func latestLookupPath(source map[string]any, field string) (any, bool) {
	var current any = source
	for _, part := range strings.Split(field, ".") {
		m, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

// latestPair 复刻实现侧的单 ref 配对子句形状（固化线上契约）。
// 过渡期 jobid 侧对新旧两种写入键位取或（es_identity_transition.go）。
func latestPair(tag, jobID string) map[string]any {
	return map[string]any{"bool": map[string]any{"filter": []map[string]any{
		{"term": map[string]any{"job_info.clusterTag.keyword": tag}},
		{"bool": map[string]any{
			"minimum_should_match": 1,
			"should": []any{
				map[string]any{"term": map[string]any{"job_info.JobNativeID.keyword": jobID}},
				map[string]any{"term": map[string]any{"job_info.NativeJobID.keyword": jobID}},
			},
		}},
	}}}
}

// ---- 查询体形状（两族各一次 / 配对子句 / 具名 filters / top_hits / routing） ----

func TestLatestByJobsQueryShape(t *testing.T) {
	fake := &latestSearcher{}
	svc := newLatestService(t, fake)
	refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}}

	if _, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagA", "tagB"), refs); err != nil {
		t.Fatalf("LatestByJobs: %v", err)
	}

	if got := fake.latestCallCount(); got != 2 {
		t.Fatalf("cpumem/net 两族各一次，实际查询 %d 次", got)
	}
	indices, queries, routings := fake.indices, fake.queries, fake.routings

	families := map[string]bool{}
	for i, idx := range indices {
		if len(idx) != 1 {
			t.Fatalf("单族单索引模式，实际 %v", idx)
		}
		families[idx[0]] = true
		if routings[i] != "" {
			t.Errorf("routing 应为空串，第 %d 次实际 %q", i, routings[i])
		}
	}
	if !families["cpumem_collector_*"] || !families["net_collector_*"] {
		t.Fatalf("索引族不符：%v", families)
	}

	// 两次查询体一致（除索引族外同一份授权配对条件）。
	if !reflect.DeepEqual(queries[0], queries[1]) {
		t.Fatalf("两族查询体应一致")
	}
	assertLatestQueryBody(t, queries[0], refs)
}

// assertLatestQueryBody 断言查询体：时间 range + 授权配对 should + 具名 filters 分桶。
func assertLatestQueryBody(t *testing.T, query map[string]any, refs []JobRef) {
	t.Helper()
	body := latestMap(latestMap(query["query"])["bool"])
	filter := latestFilterTerms(body["filter"])
	if len(filter) != 2 {
		t.Fatalf("外层 filter 应为 [时间 range, 授权配对]，实际 %d 项", len(filter))
	}
	wantRange := map[string]any{"range": map[string]any{"@timestamp": map[string]any{"gte": "now-10m"}}}
	if !reflect.DeepEqual(filter[0], wantRange) {
		t.Fatalf("时间窗不符：%#v", filter[0])
	}
	shouldBody := latestMap(filter[1])["bool"]
	should := latestFilterTerms(latestMap(shouldBody)["should"])
	if len(should) != len(refs) {
		t.Fatalf("一 ref 一 should 子句，实际 %d 项", len(should))
	}
	if fmt.Sprint(latestMap(shouldBody)["minimum_should_match"]) != "1" {
		t.Fatalf("minimum_should_match 应为 1：%#v", latestMap(shouldBody)["minimum_should_match"])
	}
	for i, ref := range refs {
		if !reflect.DeepEqual(should[i], latestPair(ref.Tag, ref.JobID)) {
			t.Fatalf("should[%d] 配对子句不符：%#v", i, should[i])
		}
	}

	byRef := latestMap(latestMap(query["aggs"])[latestAggName])
	filtersAgg := latestMap(byRef)["filters"]
	if latestMap(filtersAgg)["other_bucket"] != false {
		t.Fatalf("other_bucket 应为 false")
	}
	named := latestMap(latestMap(filtersAgg)["filters"])
	if len(named) != len(refs) {
		t.Fatalf("具名 filters 应一 ref 一桶，实际 %d 桶", len(named))
	}
	for i, ref := range refs {
		bucket, ok := named[latestBucketKey(i)]
		if !ok {
			t.Fatalf("缺少桶 %s", latestBucketKey(i))
		}
		if !reflect.DeepEqual(bucket, latestPair(ref.Tag, ref.JobID)) {
			t.Fatalf("桶 %s 配对子句不符：%#v", latestBucketKey(i), bucket)
		}
	}

	latestAgg := latestMap(latestMap(latestMap(byRef)["aggs"])[latestHitsAggName])
	topHits := latestMap(latestMap(latestAgg)["top_hits"])
	if fmt.Sprint(topHits["size"]) != "1" {
		t.Fatalf("top_hits size 应为 1：%#v", topHits["size"])
	}
	wantSort := []any{map[string]any{"@timestamp": "desc"}}
	if !reflect.DeepEqual(topHits["sort"], wantSort) {
		t.Fatalf("top_hits 排序应为 @timestamp desc：%#v", topHits["sort"])
	}
}

// ---- ① 配对隔离反例：文档 (tagA,"2")、(tagB,"1") 不得进入结果 ----

func TestLatestByJobsPairIsolation(t *testing.T) {
	ts := "2026-11-03T09:00:00+08:00"
	docs := []latestDoc{
		latestCPUMemDoc("tagA", "1", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(100)}}),
		latestCPUMemDoc("tagB", "2", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(200)}}),
		// 反例：tag 与 jobid 交叉组合，任何一桶都不得吸收。
		latestCPUMemDoc("tagA", "2", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(999)}}),
		latestCPUMemDoc("tagB", "1", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(888)}}),
	}
	fake := &latestSearcher{respond: respondLatestDocs(docs)}
	svc := newLatestService(t, fake)

	rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagA", "tagB"),
		[]JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}})
	if err != nil {
		t.Fatalf("LatestByJobs: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应恰好两行，实际 %d 行：%#v", len(rows), rows)
	}
	if rows[0].CPUPercent != 100 || rows[1].CPUPercent != 200 {
		t.Fatalf("交叉配对文档污染了结果：%#v", rows)
	}
}

// ---- ② 双 tag 同 jobid：两行互不覆盖 ----

func TestLatestByJobsDualTagSameJobID(t *testing.T) {
	ts := "2026-11-03T09:00:00+08:00"
	docs := []latestDoc{
		latestCPUMemDoc("tagA", "1.0", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(100)}}),
		latestCPUMemDoc("tagB", "1.0", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(200)}}),
	}
	fake := &latestSearcher{respond: respondLatestDocs(docs)}
	svc := newLatestService(t, fake)

	rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagA", "tagB"),
		[]JobRef{{JobID: "1.0", Tag: "tagA"}, {JobID: "1.0", Tag: "tagB"}})
	if err != nil {
		t.Fatalf("LatestByJobs: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("同 jobid 不同 tag 应返回两行，实际 %d 行：%#v", len(rows), rows)
	}
	if rows[0].Tag != "tagA" || rows[0].CPUPercent != 100 || rows[1].Tag != "tagB" || rows[1].CPUPercent != 200 {
		t.Fatalf("两行互相覆盖：%#v", rows)
	}
}

// ---- ③ 字段级合并：两族字段独立、时间戳独立、缺族字段零值 ----

func TestLatestByJobsFieldLevelMerge(t *testing.T) {
	cpuTS := "2026-11-03T09:00:00+08:00"
	netTS := "2026-11-03T09:00:05+08:00"

	t.Run("两族齐全", func(t *testing.T) {
		docs := []latestDoc{
			latestCPUMemDoc("tagC", "7", cpuTS, map[string]any{
				"summary":      map[string]any{"cpuPercent": float64(37.5), "mem_rss_kb": float64(204800)},
				"process_data": []any{map[string]any{"pid": float64(201)}, map[string]any{"pid": float64(42)}, map[string]any{"pid": float64(305)}},
			}),
			latestNetDoc("tagC", "7", netTS, map[string]any{
				"summary": map[string]any{"connections": []any{"a", "b", "c"}},
			}),
		}
		fake := &latestSearcher{respond: respondLatestDocs(docs)}
		svc := newLatestService(t, fake)

		rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagC"), []JobRef{{JobID: "7", Tag: "tagC"}})
		if err != nil {
			t.Fatalf("LatestByJobs: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("应一行，实际 %d 行", len(rows))
		}
		row := rows[0]
		if row.CPUPercent != 37.5 {
			t.Errorf("cpu_percent = %v", row.CPUPercent)
		}
		if row.MemMB != 200 { // mem_rss_kb 204800 KiB ÷ 1024
			t.Errorf("mem_mb = %v", row.MemMB)
		}
		if row.PID != "42" {
			t.Errorf("pid 应为最小值 42，实际 %q", row.PID)
		}
		if row.Connections != 3 {
			t.Errorf("connections = %v", row.Connections)
		}
		if row.CPUSampleTime != cpuTS {
			t.Errorf("cpu_sample_time 应独立取 cpumem 族，实际 %q", row.CPUSampleTime)
		}
		if row.NetSampleTime != netTS {
			t.Errorf("net_sample_time 应独立取 net 族，实际 %q", row.NetSampleTime)
		}
	})

	t.Run("net 族缺失", func(t *testing.T) {
		docs := []latestDoc{
			latestCPUMemDoc("tagC", "7", cpuTS, map[string]any{
				"summary": map[string]any{"cpuPercent": float64(10), "mem_rss_kb": float64(1024)},
			}),
		}
		fake := &latestSearcher{respond: respondLatestDocs(docs)}
		svc := newLatestService(t, fake)

		rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagC"), []JobRef{{JobID: "7", Tag: "tagC"}})
		if err != nil {
			t.Fatalf("LatestByJobs: %v", err)
		}
		row := rows[0]
		if row.Connections != 0 || row.NetSampleTime != "" {
			t.Errorf("net 缺失时连接数与时间应为零值：%#v", row)
		}
		if row.CPUPercent != 10 || row.CPUSampleTime != cpuTS {
			t.Errorf("cpumem 字段不应受 net 缺失影响：%#v", row)
		}
	})

	t.Run("net-only 时 cpu 字段零值且 CPUSampleTime 为空串", func(t *testing.T) {
		docs := []latestDoc{
			latestNetDoc("tagC", "7", netTS, map[string]any{
				"summary": map[string]any{"connections": []any{"a"}},
			}),
		}
		fake := &latestSearcher{respond: respondLatestDocs(docs)}
		svc := newLatestService(t, fake)

		rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagC"), []JobRef{{JobID: "7", Tag: "tagC"}})
		if err != nil {
			t.Fatalf("LatestByJobs: %v", err)
		}
		row := rows[0]
		if row.CPUPercent != 0 || row.MemMB != 0 || row.PID != "" {
			t.Errorf("cpumem 缺失时字段应零值：%#v", row)
		}
		if row.CPUSampleTime != "" {
			t.Errorf("CPUSampleTime 应为空串（展示端据此显示 —），实际 %q", row.CPUSampleTime)
		}
		if row.Connections != 1 || row.NetSampleTime != netTS {
			t.Errorf("net 字段不应受 cpumem 缺失影响：%#v", row)
		}
	})
}

// ---- ④⑤ 输出按 refs 入参顺序；空 refs 不发查询 ----

func TestLatestByJobsOrderAndEmptyRefs(t *testing.T) {
	ts := "2026-11-03T09:00:00+08:00"
	docs := []latestDoc{
		latestCPUMemDoc("tagA", "1", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(100)}}),
		latestCPUMemDoc("tagB", "2", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(200)}}),
	}

	t.Run("输出顺序 = refs 入参顺序", func(t *testing.T) {
		fake := &latestSearcher{respond: respondLatestDocs(docs)}
		svc := newLatestService(t, fake)
		rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagA", "tagB"),
			[]JobRef{{JobID: "2", Tag: "tagB"}, {JobID: "1", Tag: "tagA"}})
		if err != nil {
			t.Fatalf("LatestByJobs: %v", err)
		}
		if rows[0].Tag != "tagB" || rows[0].JobID != "2" || rows[1].Tag != "tagA" || rows[1].JobID != "1" {
			t.Fatalf("顺序不符：%#v", rows)
		}
	})

	t.Run("空 refs 不发查询", func(t *testing.T) {
		fake := &latestSearcher{respond: respondLatestDocs(docs)}
		svc := newLatestService(t, fake)
		rows, err := svc.LatestByJobs(context.Background(), condorCluster("c"), nil)
		if err != nil {
			t.Fatalf("空 refs 不应报错：%v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("空 refs 应返回空结果：%#v", rows)
		}
		if fake.latestCallCount() != 0 {
			t.Fatalf("空 refs 不应发 ES 查询，实际 %d 次", fake.latestCallCount())
		}
	})
}

// ---- ⑦ 空 tag 拒绝且不发查询 ----

func TestLatestByJobsRejectsEmptyTag(t *testing.T) {
	for name, refs := range map[string][]JobRef{
		"单个空 tag": {{JobID: "1", Tag: ""}},
		"混合空 tag": {{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: ""}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &latestSearcher{}
			svc := newLatestService(t, fake)
			if _, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagA"), refs); err == nil {
				t.Fatalf("空 tag 应报错")
			}
			if fake.latestCallCount() != 0 {
				t.Fatalf("校验失败不应发 ES 查询，实际 %d 次", fake.latestCallCount())
			}
		})
	}
}

// ---- ⑧ 同 (tag, jobid) 重复入参合并为一桶 ----

func TestLatestByJobsDedupesRefs(t *testing.T) {
	ts := "2026-11-03T09:00:00+08:00"
	docs := []latestDoc{
		latestCPUMemDoc("tagA", "1", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(100)}}),
		latestCPUMemDoc("tagB", "2", ts, map[string]any{"summary": map[string]any{"cpuPercent": float64(200)}}),
	}
	fake := &latestSearcher{respond: respondLatestDocs(docs)}
	svc := newLatestService(t, fake)

	rows, err := svc.LatestByJobs(context.Background(), condorCluster("c", "tagA", "tagB"),
		[]JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}})
	if err != nil {
		t.Fatalf("LatestByJobs: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("重复 ref 应合并为一行组，实际 %d 行：%#v", len(rows), rows)
	}
	if rows[0].Tag != "tagA" || rows[0].JobID != "1" || rows[1].Tag != "tagB" || rows[1].JobID != "2" {
		t.Fatalf("去重后顺序/内容不符：%#v", rows)
	}

	// 每族查询的分桶只应有 ref_0/ref_1 两桶。
	_, queries, _ := fake.indices, fake.queries, fake.routings
	for i, query := range queries {
		named := latestMap(latestMap(latestMap(latestMap(query["aggs"])[latestAggName])["filters"])["filters"])
		if len(named) != 2 {
			t.Fatalf("第 %d 次查询应恰好两桶，实际 %d 桶：%v", i, len(named), named)
		}
		if _, ok := named["ref_0"]; !ok {
			t.Fatalf("第 %d 次查询缺少 ref_0 桶", i)
		}
		if _, ok := named["ref_1"]; !ok {
			t.Fatalf("第 %d 次查询缺少 ref_1 桶", i)
		}
	}
}
