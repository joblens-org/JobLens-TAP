// timeseries_agg.go 实现 GET /joblens/cluster_timeseries 的聚合服务
// ClusterTimeseries（方案 v4.1 Task 5：配对授权 + filters 分桶 + 两阶段 TopN）。
//
// 授权边界与分桶（与 latest.go Task 2 同构）：JobRef 是服务端授权产生的
// (tag, jobid) 配对；查询外层 = 时间 range + 授权配对 should（一 ref 一子句），
// by_ref 分桶统一具名 filters（ref_N 一桶、other_bucket=false）——一 ref 一桶
// 配对天然成立，不存在 terms size 截断；作业数上界由参数校验（去重后 ≤1000）保证。
//
// 三模式查询树（序列集合整窗固定，不逐桶漂移）：
//   none：by_time(date_histogram) → by_ref(filters 全量) → avg → Go 侧跨 ref 求和
//         （语义等价 ES sum_bucket(by_ref>avg)；桶内全部 ref 无样本 → null）
//   job： 两阶段。阶段 1 整窗 by_ref(filters) 取 doc_count 选 TopN（覆盖度排序，
//         同数按 ref 序稳定）；阶段 2 by_time → by_ref(filters 固定子集) → avg。
//         序列数恒 ≤ topN；未入选 key 不出现在响应里。
//   host：两阶段。阶段 1 整窗 terms(hostname.keyword, size=topN, _count desc
//         ——覆盖度排序，明确非资源排序)；阶段 2 by_time → by_host(filters 固定
//         hosts) → by_ref(filters 全量) → avg → host 内 Go 侧跨 ref 求和。
//
// null 语义（TSResult.Metrics 的 []*float64）：该序列在某桶无样本（avg 无值，
// 如断线）→ nil（JSON null）；实测为零（样本值为 0）→ &0。不用零冒充缺失。
//
// 桶预算（拒绝发生在 Searcher 调用之前；timeBuckets = ceil((to-from)/interval)+1
// 含端点桶；ceil 按 span 计算而非对齐下界，非整分钟 from/to 不低估桶数）：
//   none：timeBuckets × (1 + len(refs))
//   job： 1 + timeBuckets × (1 + topN)
//   host：1 + timeBuckets × (1 + topN×(1 + len(refs)))（avgRefsPerHost 保守取 len(refs)）
//   任一上界 > tsBucketBudget(65536，ES 默认 search.max_buckets) → 拒绝。

package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/viz/jobs"
)

const (
	// tsTimeAggName / tsRefAggName / tsHostAggName 是查询树聚合的固定名称。
	tsTimeAggName = "by_time"
	tsRefAggName  = "by_ref"
	tsHostAggName = "by_host"

	// tsSeriesTotal 是 none 模式（集群总量）的唯一序列键（方案 Task 7 消费
	// cpu_percent.total 等面板键）。
	tsSeriesTotal = "total"

	// tsMaxWindow 是单次查询时间窗上界；TSMinInterval/TSMaxInterval 是分桶
	// 步长边界（TSMinInterval 导出供 vizapi handler 应用缺省值）。
	tsMaxWindow   = 24 * time.Hour
	TSMinInterval = time.Minute
	TSMaxInterval = time.Hour

	// TSDefaultTopN 是 top_n 缺省值（handler 对显式值校验后透传）；
	// TSMaxTopN 是显式值上界；none 模式忽略 TopN。导出供 vizapi handler
	// 与服务层共用同一份边界。
	TSDefaultTopN = 20
	TSMaxTopN     = 50

	// tsMaxRefs 是去重后授权配对数上界（具名 filters 桶数上界，拒绝在查询前）。
	tsMaxRefs = 1000

	// tsBucketBudget 是三模式查询树的组合桶预算上界（ES 默认 search.max_buckets；
	// 生产值实施时以真实配置复核，见方案 Task 11）。
	tsBucketBudget = 65536

	// tsConnScript 是 net 采集器连接数的 avg script（计数组长度，缺失文档跳过）。
	tsConnScript = "params._source?.data?.summary?.connections?.size()"
)

// TSParams 是 cluster_timeseries 的输入参数（方案 v4.1 Task 5 接口契约）。
type TSParams struct {
	// Collector 是采集器族：cpumem|net|gpu。
	Collector string
	// GroupBy 是序列维度：none（集群总量）|job|host。
	GroupBy string
	// From/To 是 RFC3339 时间窗；要求 from<to 且窗 ≤24h。
	From, To string
	// Interval 是分桶步长，∈[60s,1h]；0 表示缺省（默认 60s）。
	Interval time.Duration
	// TopN 是 host/job 模式序列数上限；none 模式忽略；显式值须 ∈[1,50]。
	TopN int
	// AuthorizedRefs 是服务端授权 (tag, jobid) 配对；去重后 ≤1000。
	AuthorizedRefs []JobRef
}

// TSResult 是 cluster_timeseries 的聚合结果：metric → seriesKey → 值序列。
// 序列键：none=total；host=hostname；job=tag|jobid。nil=null（该桶无样本，
// 断线），&0=实测零。
type TSResult struct {
	Timestamps []string                         `json:"timestamps"`
	Metrics    map[string]map[string][]*float64 `json:"metrics"`
}

// TSValidationError 参数校验失败（handler 映射 400 INVALID_REQUEST）。
type TSValidationError struct{ Msg string }

func (e *TSValidationError) Error() string { return e.Msg }

// tsInvalid 构造参数校验失败错误。
func tsInvalid(format string, args ...any) error {
	return &TSValidationError{Msg: fmt.Sprintf(format, args...)}
}

// TSCollectorLegal 是 collector 参数白名单（handler 与服务层共用一份判定）。
func TSCollectorLegal(collector string) bool {
	return tsMetricDefs(collector) != nil
}

// TSGroupByLegal 是 group_by 参数白名单。
func TSGroupByLegal(groupBy string) bool {
	switch groupBy {
	case "none", "job", "host":
		return true
	}
	return false
}

// TSTopNLegal 校验显式 TopN ∈[1,50]（none 模式不调用）。
func TSTopNLegal(topN int) bool { return topN >= 1 && topN <= TSMaxTopN }

// TSIntervalLegal 校验显式 interval ∈[60s,1h]（0 表示缺省，不在此校验）。
func TSIntervalLegal(interval time.Duration) bool {
	return interval >= TSMinInterval && interval <= TSMaxInterval
}

// tsMetricDef 描述单采集器的一个指标：查询树 avg 子聚合名、响应 metrics 键、
// 单位换算分母（1 = 不换算；1024 = KiB→MiB；1048576 = bytes→MiB）。
type tsMetricDef struct {
	aggName  string
	metric   string
	divideBy float64
}

// tsMetricDefs 返回采集器的指标定义（顺序即响应构造顺序；未登记采集器返回 nil）。
func tsMetricDefs(collector string) []tsMetricDef {
	switch collector {
	case "cpumem":
		return []tsMetricDef{
			{aggName: "cpu_avg", metric: "cpu_percent", divideBy: 1},
			{aggName: "mem_avg", metric: "mem_mb", divideBy: 1024},
		}
	case "net":
		return []tsMetricDef{
			{aggName: "conn_avg", metric: "connections", divideBy: 1},
		}
	case "gpu":
		return []tsMetricDef{
			{aggName: "gpu_util_avg", metric: "gpu_util", divideBy: 1},
			{aggName: "gpu_mem_avg", metric: "mem_mb", divideBy: 1048576},
		}
	}
	return nil
}

// tsMetricAggs 构造采集器的 avg 子聚合（挂在每个 ref 桶下）。
func tsMetricAggs(collector string) map[string]any {
	aggs := make(map[string]any, 2)
	for _, def := range tsMetricDefs(collector) {
		if def.aggName == "conn_avg" {
			// connections 是数组，长度即连接数：avg script 计数（缺失跳过）。
			aggs[def.aggName] = map[string]any{
				"avg": map[string]any{"script": map[string]any{"source": tsConnScript}},
			}
			continue
		}
		aggs[def.aggName] = map[string]any{"avg": map[string]any{"field": tsMetricField(def.aggName)}}
	}
	return aggs
}

// tsMetricField 返回 avg 子聚合对应的 ES 字段路径。
func tsMetricField(aggName string) string {
	switch aggName {
	case "cpu_avg":
		return "data.summary.cpuPercent"
	case "mem_avg":
		return "data.summary.mem_rss_kb"
	case "gpu_util_avg":
		return "data.summary.avg_gpu_util"
	case "gpu_mem_avg":
		return "data.summary.total_mem_used_bytes"
	}
	return aggName
}

// ClusterTimeseries 查询授权配对 refs 的分桶聚合时序。参数校验全部在
// Searcher 调用之前；空 refs 直接返回空结果不发查询。
func (s *Service) ClusterTimeseries(ctx context.Context, rc *jobs.ResolvedCluster, p TSParams) (*TSResult, error) {
	if rc == nil {
		return nil, errors.New("cluster not resolved")
	}
	if !TSCollectorLegal(p.Collector) {
		return nil, tsInvalid("collector 必须为 cpumem|net|gpu，实际 %q", p.Collector)
	}
	if !TSGroupByLegal(p.GroupBy) {
		return nil, tsInvalid("group_by 必须为 none|job|host，实际 %q", p.GroupBy)
	}
	from, err := time.Parse(time.RFC3339, p.From)
	if err != nil {
		return nil, tsInvalid("from 必须为 RFC3339：%v", err)
	}
	to, err := time.Parse(time.RFC3339, p.To)
	if err != nil {
		return nil, tsInvalid("to 必须为 RFC3339：%v", err)
	}
	if !from.Before(to) {
		return nil, tsInvalid("要求 from < to（反向窗口拒绝）")
	}
	if to.Sub(from) > tsMaxWindow {
		return nil, tsInvalid("时间窗不得超过 24h")
	}
	interval := p.Interval
	if interval == 0 {
		interval = TSMinInterval // 缺省 60s
	}
	if !TSIntervalLegal(interval) {
		return nil, tsInvalid("interval 须 ∈[60s,1h]，实际 %s", interval)
	}
	// none 模式忽略 TopN（集群总量无序列数上限概念）。
	topN := p.TopN
	if p.GroupBy != "none" && !TSTopNLegal(topN) {
		return nil, tsInvalid("top_n 缺省 %d，显式值须 ∈[1,%d]，实际 %d", TSDefaultTopN, TSMaxTopN, topN)
	}
	refs, err := dedupeJobRefs(p.AuthorizedRefs)
	if err != nil {
		// 空 tag 属上游授权缺陷（非请求方错误），不映射 400。
		return nil, err
	}
	if len(refs) > tsMaxRefs {
		return nil, tsInvalid("授权配对去重后不得超过 %d，实际 %d", tsMaxRefs, len(refs))
	}
	timeBuckets := tsTimeBucketCount(from, to, interval)
	if tsBudgetOver(p.GroupBy, timeBuckets, topN, len(refs)) {
		return nil, tsInvalid("组合桶预算超过 %d（timeBuckets=%d, refs=%d, topN=%d），请加大 interval 或缩小窗口",
			tsBucketBudget, timeBuckets, len(refs), topN)
	}
	if len(refs) == 0 {
		return tsEmptyResult(p.Collector), nil
	}

	searcher, err := s.searcherFor(realClusterName(rc))
	if err != nil {
		return nil, err
	}
	indices := latestIndices(s.registry(), p.Collector)

	switch p.GroupBy {
	case "none":
		result, err := searcher.Search(ctx, indices, tsNoneQuery(p.From, p.To, refs, interval, p.Collector), "")
		if err != nil {
			return nil, fmt.Errorf("cluster timeseries none: %w", err)
		}
		return tsReduceNone(result, refs, tsMetricDefs(p.Collector))
	case "job":
		selectResult, err := searcher.Search(ctx, indices, tsJobSelectQuery(p.From, p.To, refs), "")
		if err != nil {
			return nil, fmt.Errorf("cluster timeseries job select: %w", err)
		}
		selected := tsSelectTopRefs(selectResult, refs, topN)
		if len(selected) == 0 {
			// 选集合为空（窗内无任何样本）：跳过阶段 2，返回空曲线。
			return tsEmptyResult(p.Collector), nil
		}
		timeResult, err := searcher.Search(ctx, indices,
			tsJobTimeQuery(p.From, p.To, refs, selected, interval, p.Collector), "")
		if err != nil {
			return nil, fmt.Errorf("cluster timeseries job time: %w", err)
		}
		return tsReduceByRefSeries(timeResult, refs, selected, tsMetricDefs(p.Collector))
	case "host":
		selectResult, err := searcher.Search(ctx, indices, tsHostSelectQuery(p.From, p.To, refs, topN), "")
		if err != nil {
			return nil, fmt.Errorf("cluster timeseries host select: %w", err)
		}
		hosts := tsSelectTopHosts(selectResult)
		if len(hosts) == 0 {
			// 选集合为空（窗内无任何样本）：跳过阶段 2，返回空曲线。
			return tsEmptyResult(p.Collector), nil
		}
		timeResult, err := searcher.Search(ctx, indices,
			tsHostTimeQuery(p.From, p.To, hosts, refs, interval, p.Collector), "")
		if err != nil {
			return nil, fmt.Errorf("cluster timeseries host time: %w", err)
		}
		return tsReduceHost(timeResult, refs, hosts, tsMetricDefs(p.Collector))
	}
	return nil, tsInvalid("group_by 必须为 none|job|host，实际 %q", p.GroupBy)
}

// tsTimeBucketCount 计算含端点桶的时间桶数：ceil((to-from)/interval)+1。
// ceil 按 span 计算而非对齐下界，保证非整分钟 from/to 不低估桶数。
func tsTimeBucketCount(from, to time.Time, interval time.Duration) int {
	span := to.Sub(from)
	return int((span+interval-1)/interval) + 1
}

// tsBudgetOver 按模式计算查询树组合桶预算上界是否超过 tsBucketBudget。
// none：timeBuckets × (1+len(refs))；
// job：1 + timeBuckets × (1+topN)（阶段 1 选集合按 1 个桶层计）；
// host：1 + timeBuckets × (1+topN×(1+len(refs)))（avgRefsPerHost 保守取 len(refs)）。
func tsBudgetOver(groupBy string, timeBuckets, topN, refCount int) bool {
	var budget int
	switch groupBy {
	case "none":
		budget = timeBuckets * (1 + refCount)
	case "job":
		budget = 1 + timeBuckets*(1+topN)
	case "host":
		budget = 1 + timeBuckets*(1+topN*(1+refCount))
	}
	return budget > tsBucketBudget
}

// tsEmptyResult 构造空结果：timestamps 空数组、metrics 各键空序列（键集合
// 稳定，前端 Object.keys(metrics) 可依赖采集器指标键）。
func tsEmptyResult(collector string) *TSResult {
	metrics := make(map[string]map[string][]*float64, 2)
	for _, def := range tsMetricDefs(collector) {
		metrics[def.metric] = map[string][]*float64{}
	}
	return &TSResult{Timestamps: []string{}, Metrics: metrics}
}

// tsFixedInterval 把步长格式化为 ES fixed_interval（整小时 h / 整分 m / 其余 s）。
func tsFixedInterval(interval time.Duration) string {
	switch {
	case interval%time.Hour == 0:
		return fmt.Sprintf("%dh", int64(interval/time.Hour))
	case interval%time.Minute == 0:
		return fmt.Sprintf("%dm", int64(interval/time.Minute))
	default:
		return fmt.Sprintf("%ds", int64(interval/time.Second))
	}
}

// tsQueryBody 构造共同外层：size=0，bool.filter = [时间 range(gte/lte),
// 授权配对 should（一 ref 一子句 + minimum_should_match=1）]。
func tsQueryBody(from, to string, refs []JobRef) map[string]any {
	should := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		should = append(should, refPairFilter(ref))
	}
	return map[string]any{
		"size": 0,
		"query": map[string]any{"bool": map[string]any{"filter": []map[string]any{
			{"range": map[string]any{"@timestamp": map[string]any{"gte": from, "lte": to}}},
			{"bool": map[string]any{"should": should, "minimum_should_match": 1}},
		}}},
	}
}

// tsDateHistAgg 构造 date_histogram 体：min_doc_count=0 + extended_bounds 保证
// 界内全部桶（含空桶）依序输出，空桶承载 null 断线点。
func tsDateHistAgg(from, to string, interval time.Duration) map[string]any {
	return map[string]any{
		"field":          "@timestamp",
		"fixed_interval": tsFixedInterval(interval),
		"min_doc_count":  0,
		"extended_bounds": map[string]any{
			"min": from,
			"max": to,
		},
	}
}

// tsNamedRefFilters 构造具名 filters 分桶体：ref_N 一桶（other_bucket=false）。
func tsNamedRefFilters(refs []JobRef, indexes []int) map[string]any {
	named := make(map[string]any, len(indexes))
	for _, idx := range indexes {
		named[latestBucketKey(idx)] = refPairFilter(refs[idx])
	}
	return map[string]any{"other_bucket": false, "filters": named}
}

// tsAllRefIndexes 返回 0..n-1（全量 ref 下标）。
func tsAllRefIndexes(count int) []int {
	indexes := make([]int, count)
	for i := range indexes {
		indexes[i] = i
	}
	return indexes
}

// tsNoneQuery 构造 none 模式查询树：by_time → by_ref(filters 全量) → avg。
func tsNoneQuery(from, to string, refs []JobRef, interval time.Duration, collector string) map[string]any {
	query := tsQueryBody(from, to, refs)
	query["aggs"] = map[string]any{
		tsTimeAggName: map[string]any{
			"date_histogram": tsDateHistAgg(from, to, interval),
			"aggs": map[string]any{
				tsRefAggName: map[string]any{
					"filters": tsNamedRefFilters(refs, tsAllRefIndexes(len(refs))),
					"aggs":    tsMetricAggs(collector),
				},
			},
		},
	}
	return query
}

// tsJobSelectQuery 构造 job 模式阶段 1 查询：整窗 by_ref(filters 全量) 仅取
// doc_count（一桶一层；TopN 截断在 Go 侧按覆盖度完成）。
func tsJobSelectQuery(from, to string, refs []JobRef) map[string]any {
	query := tsQueryBody(from, to, refs)
	query["aggs"] = map[string]any{
		tsRefAggName: map[string]any{
			"filters": tsNamedRefFilters(refs, tsAllRefIndexes(len(refs))),
		},
	}
	return query
}

// tsJobTimeQuery 构造 job 模式阶段 2 查询：by_time → by_ref(filters 固定子集)
// → avg。固定 keys 用原始 ref 下标命名（ref_N），序列集合整窗固定。
func tsJobTimeQuery(from, to string, refs []JobRef, selected []int, interval time.Duration, collector string) map[string]any {
	query := tsQueryBody(from, to, refs)
	query["aggs"] = map[string]any{
		tsTimeAggName: map[string]any{
			"date_histogram": tsDateHistAgg(from, to, interval),
			"aggs": map[string]any{
				tsRefAggName: map[string]any{
					"filters": tsNamedRefFilters(refs, selected),
					"aggs":    tsMetricAggs(collector),
				},
			},
		},
	}
	return query
}

// tsHostSelectQuery 构造 host 模式阶段 1 查询：整窗 terms(hostname.keyword,
// size=topN, _count desc)——覆盖度排序，明确非资源排序；授权配对 should
// 与其余模式同构（防止越权样本参与选集合）。order 键必须是真实 ES 合法的
// 桶计数 metadata 键 _count（doc_count 不是合法 order 键，真实 ES 会 400 拒绝）。
func tsHostSelectQuery(from, to string, refs []JobRef, topN int) map[string]any {
	query := tsQueryBody(from, to, refs)
	query["aggs"] = map[string]any{
		tsHostAggName: map[string]any{
			"terms": map[string]any{
				"field": "hostname.keyword",
				"size":  topN,
				"order": map[string]any{"_count": "desc"},
			},
		},
	}
	return query
}

// tsHostTimeQuery 构造 host 模式阶段 2 查询：by_time → by_host(filters 固定
// hosts) → by_ref(filters 全量) → avg。固定 keys 用 host_N 具名桶。
func tsHostTimeQuery(from, to string, hosts []string, refs []JobRef, interval time.Duration, collector string) map[string]any {
	namedHosts := make(map[string]any, len(hosts))
	for i, host := range hosts {
		namedHosts["host_"+fmt.Sprint(i)] = map[string]any{"term": map[string]any{"hostname.keyword": host}}
	}
	query := tsQueryBody(from, to, refs)
	query["aggs"] = map[string]any{
		tsTimeAggName: map[string]any{
			"date_histogram": tsDateHistAgg(from, to, interval),
			"aggs": map[string]any{
				tsHostAggName: map[string]any{
					"filters": map[string]any{"other_bucket": false, "filters": namedHosts},
					"aggs": map[string]any{
						tsRefAggName: map[string]any{
							"filters": tsNamedRefFilters(refs, tsAllRefIndexes(len(refs))),
							"aggs":    tsMetricAggs(collector),
						},
					},
				},
			},
		},
	}
	return query
}

// ---- 聚合解析（结构体与 ES 响应 JSON 形状逐层对齐） ----

// tsMetricValue 是 avg 子聚合的解析结构（无值桶 value=null）。
type tsMetricValue struct {
	Value *float64 `json:"value"`
}

// tsMetricBucket 是单 ref 桶：doc_count 与各 avg 子聚合（仅当前采集器的子聚合
// 出现在响应中，其余解码为 nil）。
type tsMetricBucket struct {
	DocCount  int64          `json:"doc_count"`
	CPUAvg    *tsMetricValue `json:"cpu_avg"`
	MemAvg    *tsMetricValue `json:"mem_avg"`
	ConnAvg   *tsMetricValue `json:"conn_avg"`
	GPUtilAvg *tsMetricValue `json:"gpu_util_avg"`
	GPUMemAvg *tsMetricValue `json:"gpu_mem_avg"`
}

// value 返回指定 avg 子聚合的值；无值（doc_count=0 / value=null）返回 nil。
func (b tsMetricBucket) value(aggName string) *float64 {
	var agg *tsMetricValue
	switch aggName {
	case "cpu_avg":
		agg = b.CPUAvg
	case "mem_avg":
		agg = b.MemAvg
	case "conn_avg":
		agg = b.ConnAvg
	case "gpu_util_avg":
		agg = b.GPUtilAvg
	case "gpu_mem_avg":
		agg = b.GPUMemAvg
	}
	if agg == nil {
		return nil
	}
	return agg.Value
}

// tsTimeRefRoot 是 none / job 阶段 2 的响应解析结构：
// by_time.buckets[].by_ref.buckets（具名 ref_N）。
type tsTimeRefRoot struct {
	ByTime struct {
		Buckets []struct {
			KeyAsString string `json:"key_as_string"`
			ByRef       struct {
				Buckets map[string]tsMetricBucket `json:"buckets"`
			} `json:"by_ref"`
		} `json:"buckets"`
	} `json:"by_time"`
}

// tsRefSelectRoot 是 job 阶段 1 的响应解析结构：by_ref.buckets（具名）→ doc_count。
type tsRefSelectRoot struct {
	ByRef struct {
		Buckets map[string]struct {
			DocCount int64 `json:"doc_count"`
		} `json:"buckets"`
	} `json:"by_ref"`
}

// tsHostSelectRoot 是 host 阶段 1 的响应解析结构：terms 桶数组（ES 已按
// order=_count desc 排序返回）。
type tsHostSelectRoot struct {
	ByHost struct {
		Buckets []struct {
			Key      string `json:"key"`
			DocCount int64  `json:"doc_count"`
		} `json:"buckets"`
	} `json:"by_host"`
}

// tsHostTimeRoot 是 host 阶段 2 的响应解析结构：
// by_time.buckets[].by_host.buckets（具名 host_N）→ by_ref.buckets（具名 ref_N）。
type tsHostTimeRoot struct {
	ByTime struct {
		Buckets []struct {
			KeyAsString string `json:"key_as_string"`
			ByHost      struct {
				Buckets map[string]struct {
					ByRef struct {
						Buckets map[string]tsMetricBucket `json:"buckets"`
					} `json:"by_ref"`
				} `json:"buckets"`
			} `json:"by_host"`
		} `json:"buckets"`
	} `json:"by_time"`
}

// tsDecodeAgg 把 repository 的聚合 map（map[string]any）经一次 marshal/unmarshal
// 桥接为响应结构体，保证解析代码与 ES 响应形状逐字段对齐（同 walkLatestBuckets）。
func tsDecodeAgg[T any](result *repository.SearchResult, out *T) bool {
	if result == nil || len(result.Aggregations) == 0 {
		return false
	}
	payload, err := json.Marshal(result.Aggregations)
	if err != nil {
		return false
	}
	return json.Unmarshal(payload, out) == nil
}

// tsSelectTopRefs 按阶段 1 doc_count 降序选 TopN ref 下标（覆盖度排序；
// 同数按 ref 序稳定——与具名桶键序一致，不受 map 迭代序影响）。缺失桶按 0 计。
func tsSelectTopRefs(result *repository.SearchResult, refs []JobRef, topN int) []int {
	var root tsRefSelectRoot
	if !tsDecodeAgg(result, &root) {
		return nil
	}
	counts := make(map[int]int64, len(refs))
	for key, bucket := range root.ByRef.Buckets {
		if idx, ok := latestBucketIndex(key); ok && idx < len(refs) {
			counts[idx] = bucket.DocCount
		}
	}
	indexes := tsAllRefIndexes(len(refs))
	sort.SliceStable(indexes, func(i, j int) bool { return counts[indexes[i]] > counts[indexes[j]] })
	if len(indexes) > topN {
		indexes = indexes[:topN]
	}
	return indexes
}

// tsSelectTopHosts 取阶段 1 terms 桶键（ES 已按 order=_count desc 返回，恒 ≤topN）。
func tsSelectTopHosts(result *repository.SearchResult) []string {
	var root tsHostSelectRoot
	if !tsDecodeAgg(result, &root) {
		return nil
	}
	hosts := make([]string, 0, len(root.ByHost.Buckets))
	for _, bucket := range root.ByHost.Buckets {
		hosts = append(hosts, bucket.Key)
	}
	return hosts
}

// tsBucketValue 从具名桶 map 取单 ref 单指标的换算值；桶缺失或无样本返回 nil。
func tsBucketValue(buckets map[string]tsMetricBucket, key string, def tsMetricDef) *float64 {
	bucket, ok := buckets[key]
	if !ok {
		return nil
	}
	value := bucket.value(def.aggName)
	if value == nil {
		return nil
	}
	scaled := *value / def.divideBy
	return &scaled
}

// tsSumBucketValues 跨 ref 求和（语义等价 ES sum_bucket(by_ref>avg)）：
// 任一 ref 有值即求和（部分缺样本的桶按现有样本合计），全部无样本 → nil（断线）。
func tsSumBucketValues(buckets map[string]tsMetricBucket, keys []string, def tsMetricDef) *float64 {
	var sum float64
	have := false
	for _, key := range keys {
		if value := tsBucketValue(buckets, key, def); value != nil {
			sum += *value
			have = true
		}
	}
	if !have {
		return nil
	}
	return &sum
}

// tsRefKeys 生成全部 ref 具名桶键（ref_0..ref_{n-1}）。
func tsRefKeys(count int) []string {
	keys := make([]string, count)
	for i := range keys {
		keys[i] = latestBucketKey(i)
	}
	return keys
}

// tsReduceNone 解析 none 模式响应：每桶跨全量 ref 求和（序列键 total）。
func tsReduceNone(result *repository.SearchResult, refs []JobRef, defs []tsMetricDef) (*TSResult, error) {
	var root tsTimeRefRoot
	if !tsDecodeAgg(result, &root) {
		return tsEmptyResult(""), nil
	}
	keys := tsRefKeys(len(refs))
	timestamps := make([]string, 0, len(root.ByTime.Buckets))
	metrics := make(map[string]map[string][]*float64, len(defs))
	for _, def := range defs {
		metrics[def.metric] = map[string][]*float64{
			tsSeriesTotal: make([]*float64, 0, len(root.ByTime.Buckets)),
		}
	}
	for _, timeBucket := range root.ByTime.Buckets {
		timestamps = append(timestamps, timeBucket.KeyAsString)
		for _, def := range defs {
			metrics[def.metric][tsSeriesTotal] = append(metrics[def.metric][tsSeriesTotal],
				tsSumBucketValues(timeBucket.ByRef.Buckets, keys, def))
		}
	}
	return &TSResult{Timestamps: timestamps, Metrics: metrics}, nil
}

// tsReduceByRefSeries 解析 job 模式阶段 2 响应：每序列 = 单 ref 桶内均值
// （序列键 tag|jobid，仅固定 keys；未入选 key 不出现在响应里）。
func tsReduceByRefSeries(result *repository.SearchResult, refs []JobRef, selected []int, defs []tsMetricDef) (*TSResult, error) {
	var root tsTimeRefRoot
	if !tsDecodeAgg(result, &root) {
		return tsEmptyResult(""), nil
	}
	seriesKeys := make(map[int]string, len(selected))
	for _, idx := range selected {
		seriesKeys[idx] = refs[idx].Tag + "|" + refs[idx].JobID
	}
	timestamps := make([]string, 0, len(root.ByTime.Buckets))
	metrics := make(map[string]map[string][]*float64, len(defs))
	for _, def := range defs {
		series := make(map[string][]*float64, len(selected))
		for _, key := range seriesKeys {
			series[key] = make([]*float64, 0, len(root.ByTime.Buckets))
		}
		metrics[def.metric] = series
	}
	for _, timeBucket := range root.ByTime.Buckets {
		timestamps = append(timestamps, timeBucket.KeyAsString)
		for _, def := range defs {
			for _, idx := range selected {
				value := tsBucketValue(timeBucket.ByRef.Buckets, latestBucketKey(idx), def)
				metrics[def.metric][seriesKeys[idx]] = append(metrics[def.metric][seriesKeys[idx]], value)
			}
		}
	}
	return &TSResult{Timestamps: timestamps, Metrics: metrics}, nil
}

// tsReduceHost 解析 host 模式阶段 2 响应：每 host 桶内跨全量 ref 求和
// （序列键 hostname，仅固定 keys）。
func tsReduceHost(result *repository.SearchResult, refs []JobRef, hosts []string, defs []tsMetricDef) (*TSResult, error) {
	var root tsHostTimeRoot
	if !tsDecodeAgg(result, &root) {
		return tsEmptyResult(""), nil
	}
	keys := tsRefKeys(len(refs))
	timestamps := make([]string, 0, len(root.ByTime.Buckets))
	metrics := make(map[string]map[string][]*float64, len(defs))
	for _, def := range defs {
		series := make(map[string][]*float64, len(hosts))
		for _, host := range hosts {
			series[host] = make([]*float64, 0, len(root.ByTime.Buckets))
		}
		metrics[def.metric] = series
	}
	for _, timeBucket := range root.ByTime.Buckets {
		timestamps = append(timestamps, timeBucket.KeyAsString)
		for hi, host := range hosts {
			// 具名 filters 恒为每个固定 key 产桶；桶缺失（异常响应）按无样本处理。
			refBuckets := timeBucket.ByHost.Buckets["host_"+fmt.Sprint(hi)].ByRef.Buckets
			for _, def := range defs {
				metrics[def.metric][host] = append(metrics[def.metric][host],
					tsSumBucketValues(refBuckets, keys, def))
			}
		}
	}
	return &TSResult{Timestamps: timestamps, Metrics: metrics}, nil
}
