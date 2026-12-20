package monitor

// timeseries_agg_test.go 固化 ClusterTimeseries 的配对授权、filters 分桶与两阶段
// TopN 语义（方案 v4.1 Task 5 九组断言）：
//   ① 配对隔离反例 + 查询体配对嵌套结构
//   ② 空 refs 不发查询
//   ③ 采样密度不变性（每桶 1/2/6 文档，均值结果一致）
//   ④ 双 tag 同 ID：none=300%、同 host=300%、job 模式两条线
//   ⑤ none 21 作业×100% → 2100%（全量不截断）
//   ⑥ 两阶段固定集合与 null 契约（整窗 doc_count 冠军、[100,null,0]、未入选 key 缺席）
//   ⑦ 预算与参数校验拒绝且 Searcher 零调用（恰好阈值 / 非整分钟 from/to / refs>1000 /
//      TopN=0,-1,51 / 反向窗口 / 窗>24h / interval 越界）
//   ⑧ mem/gpu/net 单位换算
//   ⑨ timestamps/metrics 真实序列化键
//
// fake searcher 按查询体自身对内存文档求值（range/bool.should/具名 filters/
// date_histogram/terms/avg 全部模拟 ES 语义）——行为级回放而非硬编码响应；
// 两阶段为两次真实 Search 调用，fake 依查询树形状天然区分阶段。

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/repository"
)

// ---- fake：按查询体对内存文档求值的 ES 聚合模拟 ----

// tsDoc 是回放用内存文档（对齐 ES _source 最小形状 + 预解析时间戳）。
type tsDoc struct {
	ts     time.Time
	source map[string]any
}

// tsSearcher 记录每次查询的索引/查询体并按查询体求值回放聚合。
type tsSearcher struct {
	mu      sync.Mutex
	calls   int
	indices [][]string
	queries []map[string]any
	docs    []tsDoc
}

func (f *tsSearcher) Search(_ context.Context, indices []string, query map[string]any, _ string, _ ...int64) (*repository.SearchResult, error) {
	f.mu.Lock()
	f.calls++
	f.indices = append(f.indices, indices)
	f.queries = append(f.queries, query)
	docs := f.docs
	f.mu.Unlock()
	aggs, evalErr := evalTSQuery(docs, query)
	if evalErr != nil {
		// 非法查询体（如 terms order 非法键）按真实 ES 语义拒绝：错误必须
		// 传播到调用方，模拟器不得无条件忽略非法参数而假通过。
		return nil, evalErr
	}
	if aggs == nil {
		aggs = map[string]any{}
	}
	return &repository.SearchResult{Aggregations: aggs}, nil
}

func (f *tsSearcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// capturedQueries 返回已记录的查询体副本。
func (f *tsSearcher) capturedQueries() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.queries...)
}

// tsMustTime 解析测试常量时间（常量均合法，解析失败直接 panic）。
func tsMustTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return parsed
}

// evalTSQuery 按查询体对文档求值：先过 query.bool.filter，再逐聚合求值。
// 非法聚合参数（terms order 等）以 error 返回，对齐真实 ES 的 400 拒绝语义。
func evalTSQuery(docs []tsDoc, query map[string]any) (map[string]any, error) {
	matched := make([]tsDoc, 0, len(docs))
	for _, doc := range docs {
		if tsQueryMatches(doc, latestMap(latestMap(query["query"])["bool"])) {
			matched = append(matched, doc)
		}
	}
	return evalTSAggs(matched, latestMap(query["aggs"]))
}

// tsQueryMatches 判定文档是否命中 bool 查询（filter 全命中 / should 任一命中）。
func tsQueryMatches(doc tsDoc, boolBody map[string]any) bool {
	if should, ok := boolBody["should"]; ok {
		for _, clause := range latestFilterTerms(should) {
			if tsFilterMatches(doc, clause) {
				return true
			}
		}
		return false
	}
	for _, clause := range latestFilterTerms(boolBody["filter"]) {
		if !tsFilterMatches(doc, clause) {
			return false
		}
	}
	return true
}

// tsFilterMatches 判定单过滤子句：嵌套 bool（配对 should 组）递归求值；
// range(@timestamp gte/lte) 或 term（精确相等，.keyword 回退去后缀路径，
// 与索引期子字段语义一致）。
func tsFilterMatches(doc tsDoc, filter any) bool {
	body := latestMap(filter)
	if rawBool, ok := body["bool"]; ok {
		return tsQueryMatches(doc, latestMap(rawBool))
	}
	if rawRange, ok := body["range"]; ok {
		for field, bounds := range latestMap(rawRange) {
			if field != "@timestamp" {
				return false
			}
			rb := latestMap(bounds)
			if gte, ok := rb["gte"]; ok && doc.ts.Before(tsMustTime(fmt.Sprint(gte))) {
				return false
			}
			if lte, ok := rb["lte"]; ok && doc.ts.After(tsMustTime(fmt.Sprint(lte))) {
				return false
			}
		}
		return true
	}
	if rawTerm, ok := body["term"]; ok {
		for field, want := range latestMap(rawTerm) {
			got, ok := latestSourceField(doc.source, field)
			if !ok || fmt.Sprint(got) != fmt.Sprint(want) {
				return false
			}
		}
		return true
	}
	return false
}

// evalTSAggs 逐聚合求值：filters / terms / date_histogram / avg 四类。
// 任一子聚合非法（如 terms order 非法键）以 error 传播。
func evalTSAggs(docs []tsDoc, aggs map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for name, rawBody := range aggs {
		body := latestMap(rawBody)
		switch {
		case body["filters"] != nil:
			sub, err := evalTSNamedFilters(docs, latestMap(body["filters"]), latestMap(body["aggs"]))
			if err != nil {
				return nil, err
			}
			out[name] = sub
		case body["terms"] != nil:
			sub, err := evalTSTerms(docs, latestMap(body["terms"]), latestMap(body["aggs"]))
			if err != nil {
				return nil, err
			}
			out[name] = sub
		case body["date_histogram"] != nil:
			sub, err := evalTSDateHist(docs, latestMap(body["date_histogram"]), latestMap(body["aggs"]))
			if err != nil {
				return nil, err
			}
			out[name] = sub
		case body["avg"] != nil:
			out[name] = evalTSAvg(docs, latestMap(body["avg"]))
		}
	}
	return out, nil
}

// evalTSNamedFilters 具名 filters：一 filter 一桶（other_bucket=false，未命名桶不产生）。
func evalTSNamedFilters(docs []tsDoc, filtersBody map[string]any, subAggs map[string]any) (map[string]any, error) {
	buckets := map[string]any{}
	for key, filter := range latestMap(filtersBody["filters"]) {
		sub := make([]tsDoc, 0, len(docs))
		for _, doc := range docs {
			if tsFilterMatches(doc, filter) {
				sub = append(sub, doc)
			}
		}
		bucket := map[string]any{"doc_count": len(sub)}
		for subName, subBody := range subAggs {
			evaluated, err := evalTSAggs(sub, map[string]any{subName: subBody})
			if err != nil {
				return nil, err
			}
			bucket[subName] = evaluated[subName]
		}
		buckets[key] = bucket
	}
	return map[string]any{"buckets": buckets}, nil
}

// evalTSTerms terms 聚合：doc_count 降序、同数键升序，取 size（对齐 ES 默认排序）。
// order 键按真实 ES 语义校验：仅接受 _count/_key/子聚合名（doc_count 等非法键
// 真实 ES 直接 400 拒绝），模拟器不得无条件忽略非法 order 而假通过。
func evalTSTerms(docs []tsDoc, termsBody map[string]any, subAggs map[string]any) (map[string]any, error) {
	if err := tsValidateTermsOrder(termsBody["order"], subAggs); err != nil {
		return nil, err
	}
	field, _ := termsBody["field"].(string)
	counts := map[string][]tsDoc{}
	for _, doc := range docs {
		value, ok := latestSourceField(doc.source, field)
		if !ok {
			continue
		}
		key := fmt.Sprint(value)
		counts[key] = append(counts[key], doc)
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	size := 10
	switch raw := termsBody["size"].(type) {
	case int:
		size = raw
	case float64:
		size = int(raw)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			ki, kj := keys[i], keys[j]
			if len(counts[ki]) < len(counts[kj]) || (len(counts[ki]) == len(counts[kj]) && ki > kj) {
				keys[i], keys[j] = kj, ki
			}
		}
	}
	if len(keys) > size {
		keys = keys[:size]
	}
	buckets := make([]any, 0, len(keys))
	for _, key := range keys {
		group := counts[key]
		bucket := map[string]any{"key": key, "doc_count": len(group)}
		for subName, subBody := range subAggs {
			evaluated, err := evalTSAggs(group, map[string]any{subName: subBody})
			if err != nil {
				return nil, err
			}
			bucket[subName] = evaluated[subName]
		}
		buckets = append(buckets, bucket)
	}
	return map[string]any{"buckets": buckets}, nil
}

// tsValidateTermsOrder 校验 terms order 形态（对齐真实 ES 的 x_content 解析拒绝
// 语义）：order 若存在必须是单键对象，键 ∈ {_count, _key} ∪ 子聚合名，方向 ∈
// {asc, desc}；doc_count 等非法键按 ES 行为报错，让缺陷在测试调用处真实失败。
func tsValidateTermsOrder(order any, subAggs map[string]any) error {
	if order == nil {
		return nil
	}
	body, ok := order.(map[string]any)
	if !ok || len(body) != 1 {
		return fmt.Errorf("terms order 必须为单键对象（真实 ES 将拒绝）：%#v", order)
	}
	for key, direction := range body {
		if key != "_count" && key != "_key" {
			if _, isSubAgg := subAggs[key]; !isSubAgg {
				return fmt.Errorf("terms order 键 %q 非法（合法：_count/_key/子聚合名；真实 ES 将 400 拒绝）", key)
			}
		}
		dir, ok := direction.(string)
		if !ok || (dir != "asc" && dir != "desc") {
			return fmt.Errorf("terms order 方向必须为 asc|desc（真实 ES 将拒绝）：%#v", direction)
		}
	}
	return nil
}

// evalTSDateHist date_histogram：fixed_interval 按 epoch 对齐分桶，
// min_doc_count=0 + extended_bounds → 界内全部桶（含空桶）依序输出。
func evalTSDateHist(docs []tsDoc, dh map[string]any, subAggs map[string]any) (map[string]any, error) {
	interval, err := time.ParseDuration(fmt.Sprint(dh["fixed_interval"]))
	if err != nil {
		return map[string]any{"buckets": []any{}}, nil
	}
	bounds := latestMap(dh["extended_bounds"])
	start := tsFloorBucket(tsMustTime(fmt.Sprint(bounds["min"])), interval)
	end := tsFloorBucket(tsMustTime(fmt.Sprint(bounds["max"])), interval)
	buckets := make([]any, 0, int(end.Sub(start)/interval)+1)
	for cursor := start; !cursor.After(end); cursor = cursor.Add(interval) {
		group := make([]tsDoc, 0, len(docs))
		for _, doc := range docs {
			if tsFloorBucket(doc.ts, interval) == cursor {
				group = append(group, doc)
			}
		}
		bucket := map[string]any{
			"key_as_string": cursor.UTC().Format(time.RFC3339),
			"doc_count":     len(group),
		}
		for subName, subBody := range subAggs {
			evaluated, evalErr := evalTSAggs(group, map[string]any{subName: subBody})
			if evalErr != nil {
				return nil, evalErr
			}
			bucket[subName] = evaluated[subName]
		}
		buckets = append(buckets, bucket)
	}
	return map[string]any{"buckets": buckets}, nil
}

// tsFloorBucket 按 epoch 对齐取桶起点（ES date_histogram 默认对齐语义）。
func tsFloorBucket(t time.Time, interval time.Duration) time.Time {
	secs := int64(interval / time.Second)
	unix := t.Unix()
	return time.Unix(unix-unix%secs, 0)
}

// evalTSAvg avg 聚合：field 路径取值求均值；script 仅支持 connections 数组长度；
// 无值文档跳过（对齐 ES avg 的 missing 语义），全无值 → value=null。
func evalTSAvg(docs []tsDoc, avgBody map[string]any) map[string]any {
	var values []float64
	if field, ok := avgBody["field"].(string); ok {
		for _, doc := range docs {
			if value, ok := latestSourceField(doc.source, field); ok {
				if num, ok := tsToFloat(value); ok {
					values = append(values, num)
				}
			}
		}
	}
	if script, ok := latestMap(avgBody["script"])["source"].(string); ok && strings.Contains(script, "connections?.size()") {
		for _, doc := range docs {
			if conns, ok := latestLookupPath(doc.source, "data.summary.connections"); ok {
				if list, ok := conns.([]any); ok {
					values = append(values, float64(len(list)))
				}
			}
		}
	}
	out := map[string]any{"doc_count": len(values)}
	if len(values) == 0 {
		out["value"] = nil
		return out
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	out["value"] = sum / float64(len(values))
	return out
}

// tsToFloat 把内存文档中的数值标量统一为 float64。
func tsToFloat(value any) (float64, bool) {
	switch num := value.(type) {
	case float64:
		return num, true
	case int:
		return float64(num), true
	case int64:
		return float64(num), true
	case json.Number:
		parsed, err := num.Float64()
		return parsed, err == nil
	}
	return 0, false
}

// ---- 测试构造 helper ----

// newTSService 构造只依赖 searcherFor 的服务。
func newTSService(t *testing.T, fake *tsSearcher) *Service {
	t.Helper()
	svc := NewService(testConfig(t), nil, nil)
	svc.searcherFor = func(string) (Searcher, error) { return fake, nil }
	return svc
}

// tsBaseParams 返回合法基线参数：cpumem/none，窗 9 分钟（10:00:30→10:09:30，
// epoch 对齐后恰为单个 10:00 桶），interval 10 分钟。
func tsBaseParams() TSParams {
	return TSParams{
		Collector: "cpumem",
		GroupBy:   "none",
		From:      "2026-11-03T10:00:30+08:00",
		To:        "2026-11-03T10:09:30+08:00",
		Interval:  10 * time.Minute,
		TopN:      TSDefaultTopN,
	}
}

// tsSource 构造带 job_info 配对 / hostname / data 负载的文档 _source。
func tsSource(tag, jobID, host, ts string, summary map[string]any) map[string]any {
	return map[string]any{
		"@timestamp": ts,
		"hostname":   host,
		"job_info":   map[string]any{"clusterTag": tag, "NativeJobID": jobID},
		"data":       map[string]any{"summary": summary},
	}
}

// tsCPUDoc 构造 cpumem 文档（cpuPercent）。
func tsCPUDoc(tag, jobID, host, ts string, cpu float64) tsDoc {
	return tsDoc{ts: tsMustTime(ts), source: tsSource(tag, jobID, host, ts,
		map[string]any{"cpuPercent": cpu})}
}

// tsMemDoc 构造 cpumem 文档（mem_rss_kb，KiB）。
func tsMemDoc(tag, jobID, host, ts string, memKB float64) tsDoc {
	return tsDoc{ts: tsMustTime(ts), source: tsSource(tag, jobID, host, ts,
		map[string]any{"mem_rss_kb": memKB})}
}

// tsGPUDoc 构造 gpu 文档（avg_gpu_util / total_mem_used_bytes）。
func tsGPUDoc(tag, jobID, host, ts string, util, memBytes float64) tsDoc {
	return tsDoc{ts: tsMustTime(ts), source: tsSource(tag, jobID, host, ts,
		map[string]any{"avg_gpu_util": util, "total_mem_used_bytes": memBytes})}
}

// tsNetDoc 构造 net 文档（connections 数组，长度即连接数）。
func tsNetDoc(tag, jobID, host, ts string, connections int) tsDoc {
	list := make([]any, connections)
	for i := range list {
		list[i] = map[string]any{"peer": i}
	}
	return tsDoc{ts: tsMustTime(ts), source: tsSource(tag, jobID, host, ts,
		map[string]any{"connections": list})}
}

// tsRangeDocs 在指定时刻为单个 ref 造 count 条同值 cpu 文档。
func tsRangeDocs(tag, jobID, host, ts string, cpu float64, count int) []tsDoc {
	docs := make([]tsDoc, 0, count)
	for i := 0; i < count; i++ {
		docs = append(docs, tsCPUDoc(tag, jobID, host, ts, cpu))
	}
	return docs
}

// tsRefs 生成 count 个互异 (tag_i, jobid_i) 配对。
func tsRefs(prefix string, count int) []JobRef {
	refs := make([]JobRef, 0, count)
	for i := 0; i < count; i++ {
		refs = append(refs, JobRef{Tag: prefix + strconv.Itoa(i), JobID: strconv.Itoa(i)})
	}
	return refs
}

// assertSeries 断言序列逐点相等（nil=断线 null，数值=实测值）。
func assertSeries(t *testing.T, name string, got []*float64, want ...any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s 序列长度 %d，期望 %d：%v", name, len(got), len(want), got)
	}
	for i, w := range want {
		switch expected := w.(type) {
		case nil:
			if got[i] != nil {
				t.Fatalf("%s[%d] = %v，期望 null（断线）", name, i, *got[i])
			}
		case float64:
			if got[i] == nil || *got[i] != expected {
				t.Fatalf("%s[%d] = %v，期望 %v", name, i, got[i], expected)
			}
		default:
			t.Fatalf("%s 期望值类型不支持：%T", name, w)
		}
	}
}

// assertTSQueryFilter 断言共同外层：filter = [时间 range(gte/lte), 授权配对 should
// （一 ref 一子句 + minimum_should_match=1）]。
func assertTSQueryFilter(t *testing.T, query map[string]any, from, to string, refs []JobRef) {
	t.Helper()
	body := latestMap(latestMap(query["query"])["bool"])
	filter := latestFilterTerms(body["filter"])
	if len(filter) != 2 {
		t.Fatalf("外层 filter 应为 [时间 range, 授权配对]，实际 %d 项", len(filter))
	}
	wantRange := map[string]any{"range": map[string]any{"@timestamp": map[string]any{"gte": from, "lte": to}}}
	if !reflect.DeepEqual(filter[0], wantRange) {
		t.Fatalf("时间窗不符：%#v", filter[0])
	}
	shouldBody := latestMap(filter[1])["bool"]
	should := latestFilterTerms(latestMap(shouldBody)["should"])
	if len(should) != len(refs) {
		t.Fatalf("一 ref 一 should 子句，实际 %d 项", len(should))
	}
	if fmt.Sprint(latestMap(shouldBody)["minimum_should_match"]) != "1" {
		t.Fatalf("minimum_should_match 应为 1")
	}
	for i, ref := range refs {
		if !reflect.DeepEqual(should[i], latestPair(ref.Tag, ref.JobID)) {
			t.Fatalf("should[%d] 配对子句不符：%#v", i, should[i])
		}
	}
}

// assertTSNamedRefFilters 断言具名 filters 分桶：other_bucket=false、
// 桶总数 = expectCount，indexes 列出的每桶配对子句与期望一致。
func assertTSNamedRefFilters(t *testing.T, filtersAgg any, refs []JobRef, expectCount int, indexes ...int) {
	t.Helper()
	body := latestMap(filtersAgg)
	if body["other_bucket"] != false {
		t.Fatalf("other_bucket 应为 false")
	}
	named := latestMap(body["filters"])
	if len(named) != expectCount {
		t.Fatalf("具名 filters 应有 %d 桶，实际 %d 桶", expectCount, len(named))
	}
	for _, idx := range indexes {
		key := latestBucketKey(idx)
		bucket, ok := named[key]
		if !ok {
			t.Fatalf("缺少桶 %s", key)
		}
		if !reflect.DeepEqual(bucket, latestPair(refs[idx].Tag, refs[idx].JobID)) {
			t.Fatalf("桶 %s 配对子句不符：%#v", key, bucket)
		}
	}
}

// expectTSInvalid 断言参数校验失败（*TSValidationError）且 Searcher 零调用。
func expectTSInvalid(t *testing.T, p TSParams) {
	t.Helper()
	fake := &tsSearcher{}
	svc := newTSService(t, fake)
	if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tag0"), p); err == nil {
		t.Fatalf("应拒绝参数：%#v", p)
	} else if _, ok := err.(*TSValidationError); !ok {
		t.Fatalf("应返回 *TSValidationError，实际 %T: %v", err, err)
	}
	if fake.callCount() != 0 {
		t.Fatalf("校验失败不应发 ES 查询，实际 %d 次", fake.callCount())
	}
}

// ---- ① 配对隔离反例 + 查询体配对嵌套结构 ----

func TestClusterTimeseriesNonePairIsolation(t *testing.T) {
	refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}}
	docs := []tsDoc{
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100),
		tsCPUDoc("tagB", "2", "h1", "2026-11-03T10:05:00+08:00", 200),
		// 反例：tag 与 jobid 交叉组合，任何一桶都不得吸收。
		tsCPUDoc("tagA", "2", "h1", "2026-11-03T10:05:00+08:00", 999),
		tsCPUDoc("tagB", "1", "h1", "2026-11-03T10:05:00+08:00", 888),
	}
	fake := &tsSearcher{docs: docs}
	svc := newTSService(t, fake)

	p := tsBaseParams()
	p.AuthorizedRefs = refs
	result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
	if err != nil {
		t.Fatalf("ClusterTimeseries: %v", err)
	}
	assertSeries(t, "cpu_percent.total", result.Metrics["cpu_percent"]["total"], 300.0)

	// 查询体：外层配对 should + by_time→by_ref 具名 filters（一 ref 一桶）。
	queries := fake.capturedQueries()
	if len(queries) != 1 {
		t.Fatalf("none 模式应一次查询，实际 %d 次", len(queries))
	}
	assertTSQueryFilter(t, queries[0], p.From, p.To, refs)
	byTime := latestMap(latestMap(queries[0]["aggs"])[tsTimeAggName])
	dh := latestMap(byTime["date_histogram"])
	if fmt.Sprint(dh["fixed_interval"]) != "10m0s" && fmt.Sprint(dh["fixed_interval"]) != "10m" {
		t.Fatalf("fixed_interval 应为 10m：%#v", dh["fixed_interval"])
	}
	if dh["min_doc_count"] != 0 {
		t.Fatalf("min_doc_count 应为 0（空桶保留，承载 null 断线点）")
	}
	bounds := latestMap(dh["extended_bounds"])
	if bounds["min"] != p.From || bounds["max"] != p.To {
		t.Fatalf("extended_bounds 应为 [from,to]：%#v", bounds)
	}
	assertTSNamedRefFilters(t, latestMap(latestMap(byTime["aggs"])[tsRefAggName])["filters"], refs, 2, 0, 1)
	// 指标子聚合：cpumem → cpu_avg(cpuPercent) / mem_avg(mem_rss_kb)。
	metricAggs := latestMap(latestMap(latestMap(byTime["aggs"])[tsRefAggName])["aggs"])
	cpuAvg := latestMap(metricAggs["cpu_avg"])["avg"]
	if !reflect.DeepEqual(cpuAvg, map[string]any{"field": "data.summary.cpuPercent"}) {
		t.Fatalf("cpu_avg 字段不符：%#v", cpuAvg)
	}
	memAvg := latestMap(metricAggs["mem_avg"])["avg"]
	if !reflect.DeepEqual(memAvg, map[string]any{"field": "data.summary.mem_rss_kb"}) {
		t.Fatalf("mem_avg 字段不符：%#v", memAvg)
	}
	// routing 空串、索引为 cpumem 族。
	if len(fake.indices[0]) != 1 || collectorFromIndex(fake.indices[0][0]) != "cpumem" {
		t.Fatalf("索引族不符：%v", fake.indices[0])
	}
}

// ---- ② 空 refs 不发查询，返回空结果 ----

func TestClusterTimeseriesEmptyRefs(t *testing.T) {
	fake := &tsSearcher{}
	svc := newTSService(t, fake)
	p := tsBaseParams()
	result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c"), p)
	if err != nil {
		t.Fatalf("空 refs 不应报错：%v", err)
	}
	if fake.callCount() != 0 {
		t.Fatalf("空 refs 不应发 ES 查询，实际 %d 次", fake.callCount())
	}
	if result == nil || len(result.Timestamps) != 0 {
		t.Fatalf("空 refs 应返回空 timestamps：%#v", result)
	}
	if len(result.Metrics["cpu_percent"]) != 0 || len(result.Metrics["mem_mb"]) != 0 {
		t.Fatalf("空 refs 应返回空序列：%#v", result.Metrics)
	}
}

// ---- ③ 采样密度不变性：每桶 1/2/6 文档，固定资源值下均值一致 ----

func TestClusterTimeseriesSamplingDensityInvariance(t *testing.T) {
	// 窗 [10:00,10:25]：桶 10:00/10:10/10:20 各含 1/2/6 条文档（同值 100）。
	docs := []tsDoc{
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100), // 桶1：1 条
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:15:00+08:00", 100), // 桶2：2 条
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:15:30+08:00", 100),
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:25:00+08:00", 100), // 桶3：6 条
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:25:10+08:00", 100),
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:25:20+08:00", 100),
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:25:30+08:00", 100),
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:25:40+08:00", 100),
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:25:50+08:00", 100),
	}
	fake := &tsSearcher{docs: docs}
	svc := newTSService(t, fake)
	p := tsBaseParams()
	p.From = "2026-11-03T10:00:00+08:00"
	p.To = "2026-11-03T10:25:00+08:00"
	p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
	result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA"), p)
	if err != nil {
		t.Fatalf("ClusterTimeseries: %v", err)
	}
	if len(result.Timestamps) != 3 {
		t.Fatalf("应 3 个时间桶（含空桶），实际 %d：%v", len(result.Timestamps), result.Timestamps)
	}
	assertSeries(t, "cpu_percent.total", result.Metrics["cpu_percent"]["total"], 100.0, 100.0, 100.0)
}

// ---- ④ 双 tag 同 ID：none=300%、同 host=300%、job 两条线 ----

func TestClusterTimeseriesDualTagSameID(t *testing.T) {
	refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "1", Tag: "tagB"}}
	docs := []tsDoc{
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100),
		tsCPUDoc("tagB", "1", "h1", "2026-11-03T10:05:00+08:00", 200),
	}

	t.Run("none 模式跨 ref 求和=300%", func(t *testing.T) {
		fake := &tsSearcher{docs: docs}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.AuthorizedRefs = refs
		result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
		if err != nil {
			t.Fatalf("ClusterTimeseries: %v", err)
		}
		assertSeries(t, "cpu_percent.total", result.Metrics["cpu_percent"]["total"], 300.0)
	})

	t.Run("host 模式同 host 求和=300% 且查询体两阶段", func(t *testing.T) {
		fake := &tsSearcher{docs: docs}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.GroupBy = "host"
		p.AuthorizedRefs = refs
		result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
		if err != nil {
			t.Fatalf("ClusterTimeseries: %v", err)
		}
		if _, ok := result.Metrics["cpu_percent"]["h1"]; !ok {
			t.Fatalf("host 模式序列键应为 hostname，实际：%#v", result.Metrics["cpu_percent"])
		}
		assertSeries(t, "cpu_percent.h1", result.Metrics["cpu_percent"]["h1"], 300.0)

		queries := fake.capturedQueries()
		if len(queries) != 2 {
			t.Fatalf("host 模式应两阶段两次查询，实际 %d 次", len(queries))
		}
		// 阶段 1：整窗 terms(hostname.keyword, size=topN, _count desc)，无时间聚合。
		phase1 := queries[0]
		assertTSQueryFilter(t, phase1, p.From, p.To, refs)
		termsAgg := latestMap(latestMap(latestMap(phase1["aggs"])[tsHostAggName])["terms"])
		if termsAgg["field"] != "hostname.keyword" {
			t.Fatalf("terms 字段应为 hostname.keyword：%#v", termsAgg)
		}
		if fmt.Sprint(termsAgg["size"]) != "20" {
			t.Fatalf("terms size 应为 topN=20：%#v", termsAgg["size"])
		}
		if !reflect.DeepEqual(termsAgg["order"], map[string]any{"_count": "desc"}) {
			t.Fatalf("terms 排序应为 _count desc（真实 ES 的桶计数 metadata 键；doc_count 非法键会被 ES 400 拒绝）：%#v", termsAgg["order"])
		}
		if _, ok := latestMap(phase1["aggs"])[tsTimeAggName]; ok {
			t.Fatalf("阶段 1 不应含时间聚合")
		}
		// 阶段 2：by_time → by_host(具名 filters 固定 keys) → by_ref(全量 refs) → avg。
		phase2 := queries[1]
		assertTSQueryFilter(t, phase2, p.From, p.To, refs)
		byTime := latestMap(latestMap(phase2["aggs"])[tsTimeAggName])
		byHost := latestMap(byTime["aggs"])[tsHostAggName]
		namedHosts := latestMap(latestMap(byHost)["filters"])["filters"]
		wantHostFilter := map[string]any{"term": map[string]any{"hostname.keyword": "h1"}}
		if !reflect.DeepEqual(latestMap(namedHosts)["host_0"], wantHostFilter) {
			t.Fatalf("by_host 应为固定 keys 的具名 filters：%#v", namedHosts)
		}
		assertTSNamedRefFilters(t, latestMap(latestMap(latestMap(byHost)["aggs"])[tsRefAggName])["filters"], refs, 2, 0, 1)
	})

	t.Run("job 模式两条独立序列", func(t *testing.T) {
		fake := &tsSearcher{docs: docs}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.GroupBy = "job"
		p.AuthorizedRefs = refs
		result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
		if err != nil {
			t.Fatalf("ClusterTimeseries: %v", err)
		}
		assertSeries(t, "cpu_percent[tagA|1]", result.Metrics["cpu_percent"]["tagA|1"], 100.0)
		assertSeries(t, "cpu_percent[tagB|1]", result.Metrics["cpu_percent"]["tagB|1"], 200.0)
	})
}

// ---- ⑤ none 模式 21 作业×100% → 2100%（全量不截断） ----

func TestClusterTimeseriesNoneSumsAllJobs(t *testing.T) {
	refs := tsRefs("tag", 21)
	var docs []tsDoc
	for _, ref := range refs {
		docs = append(docs, tsCPUDoc(ref.Tag, ref.JobID, "h1", "2026-11-03T10:05:00+08:00", 100))
	}
	fake := &tsSearcher{docs: docs}
	svc := newTSService(t, fake)
	p := tsBaseParams()
	p.AuthorizedRefs = refs
	result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tag0", "tag20"), p)
	if err != nil {
		t.Fatalf("ClusterTimeseries: %v", err)
	}
	assertSeries(t, "cpu_percent.total", result.Metrics["cpu_percent"]["total"], 2100.0)

	// 查询体：21 桶全量下发（具名 filters 不截断，作业数上界由参数校验保证）。
	named := latestMap(latestMap(latestMap(fake.capturedQueries()[0]["aggs"])[tsTimeAggName])["aggs"])
	assertTSNamedRefFilters(t, latestMap(named[tsRefAggName])["filters"], refs, 21, 0, 20)
}

// ---- ⑥ 两阶段固定集合与 null 契约 ----

func TestClusterTimeseriesTwoPhaseFixedSet(t *testing.T) {
	refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}}
	// 整窗 doc_count：tagA|1 共 1 条，tagB|2 共 2 条 → TopN=1 冠军为 tagB|2；
	// 冠军曲线三桶：有值 100 / 无样本 / 实测零。
	docs := []tsDoc{
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 55),
		tsCPUDoc("tagB", "2", "h1", "2026-11-03T10:05:00+08:00", 100),
		tsCPUDoc("tagB", "2", "h1", "2026-11-03T10:20:00+08:00", 0),
	}
	fake := &tsSearcher{docs: docs}
	svc := newTSService(t, fake)
	p := tsBaseParams()
	p.From = "2026-11-03T10:00:00+08:00"
	p.To = "2026-11-03T10:20:00+08:00"
	p.GroupBy = "job"
	p.TopN = 1
	p.AuthorizedRefs = refs
	result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
	if err != nil {
		t.Fatalf("ClusterTimeseries: %v", err)
	}

	// 序列集合 = 阶段 1 整窗冠军；未入选 key 不出现在响应。
	if len(result.Metrics["cpu_percent"]) != 1 {
		t.Fatalf("TopN=1 应只有一条序列：%#v", result.Metrics["cpu_percent"])
	}
	assertSeries(t, "cpu_percent[tagB|2]", result.Metrics["cpu_percent"]["tagB|2"], 100.0, nil, 0.0)
	if _, ok := result.Metrics["cpu_percent"]["tagA|1"]; ok {
		t.Fatal("未入选 key 不应出现在响应中")
	}
	if _, ok := result.Metrics["mem_mb"]["tagB|2"]; !ok {
		t.Fatal("mem_mb 应有冠军序列（无样本点为 null）")
	}

	// 真实序列化：null 断线点必须原样出现在 JSON（不得补零）。
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(payload), `"tagB|2":[100,null,0`) {
		t.Fatalf("JSON 应含 [100,null,0]：%s", payload)
	}

	// 两阶段查询体：阶段 1 仅选集合（无时间聚合）；阶段 2 只含固定 keys。
	queries := fake.capturedQueries()
	if len(queries) != 2 {
		t.Fatalf("job 模式应两阶段两次查询，实际 %d 次", len(queries))
	}
	if _, ok := latestMap(queries[0]["aggs"])[tsTimeAggName]; ok {
		t.Fatal("阶段 1 不应含时间聚合")
	}
	assertTSNamedRefFilters(t, latestMap(latestMap(queries[0]["aggs"])[tsRefAggName])["filters"], refs, 2, 0, 1)
	phase2ByTime := latestMap(latestMap(queries[1]["aggs"])[tsTimeAggName])
	phase2ByRef := latestMap(latestMap(phase2ByTime["aggs"])[tsRefAggName])["filters"]
	assertTSNamedRefFilters(t, phase2ByRef, refs, 1, 1)
}

// ---- ⑦ 预算与参数校验拒绝且 Searcher 零调用 ----

func TestClusterTimeseriesValidationAndBudget(t *testing.T) {
	t.Run("桶预算恰好 65536 允许", func(t *testing.T) {
		// none：timeBuckets=ceil(61380/60)+1=1024，refs=63 → 1024×64=65536。
		fake := &tsSearcher{}
		svc := newTSService(t, fake)
		p := TSParams{
			Collector: "cpumem",
			GroupBy:   "none",
			From:      "2026-11-03T00:00:00Z",
			To:        "2026-11-03T17:03:00Z", // 61380s
			Interval:  time.Minute,
			TopN:      TSDefaultTopN,
			AuthorizedRefs: func() []JobRef {
				refs := tsRefs("tag", 62)
				return append(refs, JobRef{Tag: "tail", JobID: "tail"})
			}(),
		}
		if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tag0", "tail"), p); err != nil {
			t.Fatalf("恰达预算上界应放行：%v", err)
		}
		if fake.callCount() != 1 {
			t.Fatalf("应恰好一次查询，实际 %d 次", fake.callCount())
		}
	})

	t.Run("桶预算超限拒绝", func(t *testing.T) {
		// none：timeBuckets=ceil(78660/60)+1=1312，refs=49 → 1312×50=65600 > 65536。
		p := tsBaseParams()
		p.From = "2026-11-03T00:00:00Z"
		p.To = "2026-11-03T21:51:00Z" // 78660s
		p.Interval = time.Minute
		p.AuthorizedRefs = tsRefs("tag", 49)
		expectTSInvalid(t, p)
	})

	t.Run("非整分钟 from/to 仍按 ceil(span/interval)+1 计预算", func(t *testing.T) {
		// from 偏移 30s：整分对齐下界若按 floor 计会低估桶数；公式按 span ceil，
		// 1312×50=65600 仍超限 → 拒绝。
		p := tsBaseParams()
		p.From = "2026-11-03T00:00:30Z"
		p.To = "2026-11-03T21:51:30Z" // 78660s
		p.Interval = time.Minute
		p.AuthorizedRefs = tsRefs("tag", 49)
		expectTSInvalid(t, p)
	})

	t.Run("refs 去重后恰 1000 允许", func(t *testing.T) {
		fake := &tsSearcher{}
		svc := newTSService(t, fake)
		refs := tsRefs("tag", 900)
		for i := 0; i < 100; i++ {
			refs = append(refs, JobRef{Tag: "tag" + strconv.Itoa(i), JobID: strconv.Itoa(i)})
		}
		p := tsBaseParams()
		p.To = "2026-11-03T11:00:00+08:00" // 窗 1h → timeBuckets=61 → 61×1001=61061
		p.AuthorizedRefs = refs
		if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tag0"), p); err != nil {
			t.Fatalf("去重后恰 1000 应放行：%v", err)
		}
		if fake.callCount() != 1 {
			t.Fatalf("应恰好一次查询，实际 %d 次", fake.callCount())
		}
	})

	t.Run("refs 去重后 1001 拒绝", func(t *testing.T) {
		p := tsBaseParams()
		p.AuthorizedRefs = tsRefs("tag", 1001)
		expectTSInvalid(t, p)
	})

	for _, topN := range []int{0, -1, 51} {
		t.Run(fmt.Sprintf("TopN=%d 拒绝", topN), func(t *testing.T) {
			p := tsBaseParams()
			p.GroupBy = "job"
			p.TopN = topN
			p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
			expectTSInvalid(t, p)
		})
	}

	t.Run("none 模式忽略 TopN", func(t *testing.T) {
		fake := &tsSearcher{}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.TopN = 51 // 超显式上界，但 none 模式忽略
		p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
		if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA"), p); err != nil {
			t.Fatalf("none 模式应忽略 TopN：%v", err)
		}
	})

	t.Run("反向窗口拒绝", func(t *testing.T) {
		for name, p := range map[string]TSParams{
			"from==to": {Collector: "cpumem", GroupBy: "none", From: tsBaseParams().From, To: tsBaseParams().From,
				Interval: 10 * time.Minute, AuthorizedRefs: []JobRef{{JobID: "1", Tag: "tagA"}}},
			"from>to": {Collector: "cpumem", GroupBy: "none", From: tsBaseParams().To, To: tsBaseParams().From,
				Interval: 10 * time.Minute, AuthorizedRefs: []JobRef{{JobID: "1", Tag: "tagA"}}},
		} {
			expectTSInvalid(t, p)
			_ = name
		}
	})

	t.Run("窗超 24h 拒绝 / 恰 24h 允许", func(t *testing.T) {
		p := tsBaseParams()
		p.From = "2026-11-03T00:00:00Z"
		p.To = "2026-11-04T00:00:01Z" // 24h+1s
		p.Interval = time.Minute
		p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
		expectTSInvalid(t, p)

		fake := &tsSearcher{}
		svc := newTSService(t, fake)
		p.To = "2026-11-04T00:00:00Z" // 恰 24h：timeBuckets=1441 → 1441×2=2882
		if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA"), p); err != nil {
			t.Fatalf("恰 24h 窗应放行：%v", err)
		}
		if fake.callCount() != 1 {
			t.Fatalf("应恰好一次查询，实际 %d 次", fake.callCount())
		}
	})

	t.Run("interval 越界拒绝 / 缺省默认 60s", func(t *testing.T) {
		for _, interval := range []time.Duration{59 * time.Second, 2 * time.Hour} {
			p := tsBaseParams()
			p.Interval = interval
			p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
			expectTSInvalid(t, p)
		}
		fake := &tsSearcher{}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.Interval = 0 // 缺省 → 60s
		p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
		if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA"), p); err != nil {
			t.Fatalf("interval 缺省应放行：%v", err)
		}
	})

	t.Run("collector/group_by 白名单与时间解析拒绝", func(t *testing.T) {
		for name, mutate := range map[string]func(*TSParams){
			"collector 非白名单": func(p *TSParams) { p.Collector = "io" },
			"collector 为空":   func(p *TSParams) { p.Collector = "" },
			"group_by 非白名单":  func(p *TSParams) { p.GroupBy = "user" },
			"group_by 为空":    func(p *TSParams) { p.GroupBy = "" },
			"from 非法":        func(p *TSParams) { p.From = "not-a-time" },
			"to 非法":          func(p *TSParams) { p.To = "2026/11/03" },
		} {
			p := tsBaseParams()
			p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
			mutate(&p)
			expectTSInvalid(t, p)
			_ = name
		}
	})

	t.Run("job 模式预算公式含阶段 1 桶层", func(t *testing.T) {
		// job：1 + 1441×(1+45) = 66287 > 65536（窗恰 24h，topN=45）。
		p := tsBaseParams()
		p.GroupBy = "job"
		p.From = "2026-11-03T00:00:00Z"
		p.To = "2026-11-04T00:00:00Z"
		p.Interval = time.Minute
		p.TopN = 45
		p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
		expectTSInvalid(t, p)
	})

	t.Run("host 模式预算公式含 host×ref 乘积", func(t *testing.T) {
		// host：1 + 1441×(1+50×2) = 145542 > 65536。
		p := tsBaseParams()
		p.GroupBy = "host"
		p.From = "2026-11-03T00:00:00Z"
		p.To = "2026-11-04T00:00:00Z"
		p.Interval = time.Minute
		p.TopN = 50
		p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
		expectTSInvalid(t, p)
	})
}

// ---- ⑧ mem/gpu/net 单位换算 ----

func TestClusterTimeseriesUnitConversions(t *testing.T) {
	t.Run("mem_mb：avg 后跨 ref 求和再 /1024（KiB→MiB）", func(t *testing.T) {
		refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}}
		docs := []tsDoc{
			tsMemDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 204800), // 200 MiB
			tsMemDoc("tagB", "2", "h1", "2026-11-03T10:05:00+08:00", 204800),
		}
		fake := &tsSearcher{docs: docs}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.AuthorizedRefs = refs
		result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
		if err != nil {
			t.Fatalf("ClusterTimeseries: %v", err)
		}
		assertSeries(t, "mem_mb.total", result.Metrics["mem_mb"]["total"], 400.0)
	})

	t.Run("gpu：gpu_util 求和、mem_mb 按 /1048576（bytes→MiB）", func(t *testing.T) {
		refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}}
		docs := []tsDoc{
			tsGPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 50, 1073741824), // 1 GiB
			tsGPUDoc("tagB", "2", "h1", "2026-11-03T10:05:00+08:00", 30, 1073741824),
		}
		fake := &tsSearcher{docs: docs}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.Collector = "gpu"
		p.AuthorizedRefs = refs
		result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
		if err != nil {
			t.Fatalf("ClusterTimeseries: %v", err)
		}
		assertSeries(t, "gpu_util.total", result.Metrics["gpu_util"]["total"], 80.0)
		assertSeries(t, "mem_mb.total", result.Metrics["mem_mb"]["total"], 2048.0)
		if _, ok := result.Metrics["cpu_percent"]; ok {
			t.Fatal("gpu 采集器不应产出 cpu_percent 键")
		}
	})

	t.Run("net：connections 为 avg script 计数组长度后求和", func(t *testing.T) {
		refs := []JobRef{{JobID: "1", Tag: "tagA"}, {JobID: "2", Tag: "tagB"}}
		docs := []tsDoc{
			tsNetDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 2),
			tsNetDoc("tagB", "2", "h1", "2026-11-03T10:05:00+08:00", 3),
		}
		fake := &tsSearcher{docs: docs}
		svc := newTSService(t, fake)
		p := tsBaseParams()
		p.Collector = "net"
		p.AuthorizedRefs = refs
		result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA", "tagB"), p)
		if err != nil {
			t.Fatalf("ClusterTimeseries: %v", err)
		}
		assertSeries(t, "connections.total", result.Metrics["connections"]["total"], 5.0)
		if _, ok := result.Metrics["mem_mb"]; ok {
			t.Fatal("net 采集器不应产出 mem_mb 键")
		}
		// 查询体：connections 走 avg script（计数组长度），非字段 avg。
		queries := fake.capturedQueries()
		byTime := latestMap(latestMap(queries[0]["aggs"])[tsTimeAggName])
		metricAggs := latestMap(latestMap(latestMap(byTime["aggs"])[tsRefAggName])["aggs"])
		script := latestMap(latestMap(metricAggs["conn_avg"])["avg"])["script"]
		source, _ := latestMap(script)["source"].(string)
		if !strings.Contains(source, "connections?.size()") {
			t.Fatalf("conn_avg 应为 connections 数组长度 script：%#v", script)
		}
	})
}

// ---- ⑨ timestamps/metrics 真实序列化键 ----

func TestClusterTimeseriesSerializedKeys(t *testing.T) {
	fake := &tsSearcher{docs: []tsDoc{
		tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100),
	}}
	svc := newTSService(t, fake)
	p := tsBaseParams()
	p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
	result, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA"), p)
	if err != nil {
		t.Fatalf("ClusterTimeseries: %v", err)
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(payload, &raw) != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := raw["timestamps"]; !ok {
		t.Fatalf("序列化键应为 timestamps：%s", payload)
	}
	if _, ok := raw["metrics"]; !ok {
		t.Fatalf("序列化键应为 metrics：%s", payload)
	}
	if len(raw) != 2 {
		t.Fatalf("TSResult 应只含 timestamps/metrics 两键：%s", payload)
	}
	var decoded struct {
		Timestamps []string                         `json:"timestamps"`
		Metrics    map[string]map[string][]*float64 `json:"metrics"`
	}
	if json.Unmarshal(payload, &decoded) != nil || len(decoded.Timestamps) != 1 {
		t.Fatalf("timestamps 应为桶键字符串数组：%s", payload)
	}
	if _, ok := decoded.Metrics["cpu_percent"]["total"]; !ok {
		t.Fatalf("metrics 应为 metric → seriesKey → 序列：%s", payload)
	}
}

// ---- B1 回归：host 模式阶段 1 的 terms order 必须是真实 ES 合法形态 ----

// host 模式两阶段对合法查询应成功，且阶段 1 查询体的 order 为 _count desc
// （真实 ES 的桶计数 metadata 键；历史缺陷 doc_count 不是合法 order 键，真实
// ES 会 400 拒绝——模拟器已按同语义拒绝非法 order，本用例证明服务端下发的
// 查询可被真实 ES 接受）。
func TestClusterTimeseriesHostSelectOrderIsValidForRealES(t *testing.T) {
	docs := []tsDoc{tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100)}
	fake := &tsSearcher{docs: docs}
	svc := newTSService(t, fake)
	p := tsBaseParams()
	p.GroupBy = "host"
	p.AuthorizedRefs = []JobRef{{JobID: "1", Tag: "tagA"}}
	if _, err := svc.ClusterTimeseries(context.Background(), condorCluster("c", "tagA"), p); err != nil {
		t.Fatalf("host 模式对合法 _count order 应成功：err=%v", err)
	}
	queries := fake.capturedQueries()
	if len(queries) != 2 {
		t.Fatalf("host 模式应两阶段两次查询，实际 %d 次", len(queries))
	}
	termsAgg := latestMap(latestMap(latestMap(queries[0]["aggs"])[tsHostAggName])["terms"])
	if !reflect.DeepEqual(termsAgg["order"], map[string]any{"_count": "desc"}) {
		t.Fatalf("阶段 1 order 应为 {\"_count\":\"desc\"}：%#v", termsAgg["order"])
	}
}

// 模拟器按真实 ES 语义拒绝非法 order 并把错误传播到 Search 调用方：
// doc_count 非法键（历史缺陷形态）与非法方向均不得假通过。
func TestTSSimulatorRejectsIllegalTermsOrder(t *testing.T) {
	fake := &tsSearcher{docs: []tsDoc{tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100)}}
	for name, order := range map[string]any{
		"illegal_key_doc_count": map[string]any{"doc_count": "desc"},
		"illegal_direction":     map[string]any{"_count": "ascending"},
	} {
		t.Run(name, func(t *testing.T) {
			query := map[string]any{
				"size": 0,
				"aggs": map[string]any{
					tsHostAggName: map[string]any{
						"terms": map[string]any{"field": "hostname.keyword", "size": 20, "order": order},
					},
				},
			}
			if _, err := fake.Search(context.Background(), []string{"idx"}, query, ""); err == nil {
				t.Fatalf("非法 order %#v 应被模拟器拒绝（错误传播到调用方）", order)
			}
		})
	}
}

// 合法形态不得被误拒：_count desc / _key asc / 子聚合名均通过。
func TestTSSimulatorAcceptsLegalTermsOrder(t *testing.T) {
	fake := &tsSearcher{docs: []tsDoc{tsCPUDoc("tagA", "1", "h1", "2026-11-03T10:05:00+08:00", 100)}}
	for name, order := range map[string]any{
		"count_desc": map[string]any{"_count": "desc"},
		"key_asc":    map[string]any{"_key": "asc"},
		"no_order":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			terms := map[string]any{"field": "hostname.keyword", "size": 20}
			if order != nil {
				terms["order"] = order
			}
			query := map[string]any{"size": 0, "aggs": map[string]any{tsHostAggName: map[string]any{"terms": terms}}}
			result, err := fake.Search(context.Background(), []string{"idx"}, query, "")
			if err != nil {
				t.Fatalf("合法 order %#v 不应被拒绝：%v", order, err)
			}
			if result == nil || result.Aggregations == nil {
				t.Fatalf("应返回聚合结果：%#v", result)
			}
		})
	}
}
