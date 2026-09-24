package monitor

// check.go 聚合版作业监控检查（Phase 3 Task 5，路径合并重点）。
//
// 移植权威：legacy/backend/tap/router.py 的 tap_check_job_by_cluster（L183-229）、
// legacy/backend/tap/presence.py（count_for 的存在性语义）、
// legacy/backend/tap/monitoring_time.py（duration_sec 计算）、
// legacy/backend/tap/collector_selection.py（默认 5 个采集器）。
//
// # 路径合并（计划 Task 5）
//
// Python 现状：`tap_check_job_by_cluster` 对每个 tag × 每个采集器发一次
// `/data/raw`（size=1, full_range）做存在性探测，再对每个 tag 发一次
// `/data/check-job` 算 duration，合计约 tags×(5+1) 次 HTTP。
//
// Go 版合并为：**每个 tag 单次 ES terms 聚合**（按 collector 分桶，每桶
// count + min/max `@timestamp`），多 tag 并行。一次聚合同时得到：
//   - 每个 collector 的文档数（counts），用于 exists / new_io_ready；
//   - 每个 tag 的全采集器时间范围（min first / max last），用于 duration_sec。
//
// 等价性与不变式（镜像 Python 语义）：
//   - exists = 任一所查 tag 的 count 之和 > 0；
//   - new_io_ready = tags 非空 且 每个所查 tag 的 `new_io_usage` 计数 > 0
//     （对齐 router.py L192/207 的 `new_io_ready = new_io_ready and counts[...] > 0`）；
//   - count = 各 tag 计数之和的最大值（对齐 max_count）；
//   - time/duration_sec = 跨 tag 取最早 first_seen 与最晚 last_seen 之差
//     （对齐 monitoring_time.py 的 min/max 聚合）；任一所查 tag 有数据但时间
//     不可解析时，整体 time 为空 `{}`（对齐 monitoring_time 的"任一路由不完整
//     就不提供时间"）；
//   - **不涉及 SQLite**：检查仅依赖 scheduler+ES，与 collect_service 的预检一致。
//
// # 已知偏差（记录于代码与报告）
//
//   - 聚合分桶字段：计划写作「terms on collector」，但 TAP 的 collector 身份由索引名
//     派生（service/flatten.go extractCollectorFromIndex；backend/doc/API_zh.md L234
//     "collector 从索引名自动提取"），ES 文档不保证存在 collector 字段。为保证映射无关
//     且精确，此处对 ES 元字段 `_index` 做 terms 分桶，再经索引名归并为 collector
//     （等价于"按 collector 分组"，且与现有 `_index` terms 过滤的既有用法一致）。
//   - 多 tag 并行：Python 串行且遇错立即返回；Go 并行查询全部所查 tag，任一失败即返回
//     502。最终 exists/new_io_ready/count/time 与串行结果一致，仅失败时的查询次数略多。
//   - tag 去重：Python 使用 `dict.fromkeys`（保序去重）；Go 同样保序去重。
//   - time 字段格式：first_seen/last_seen 以 RFC3339（UTC，`Z` 后缀）输出；Python
//     monitoring_time 用 `datetime.isoformat()`（`+00:00` 后缀）。两者均不出现在
//     job_is_monitoring / job_opt 的对外响应（仅 duration_sec 暴露），不影响前端契约。

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/viz/jobs"
)

const (
	// checkAggName 是 terms 聚合名（按 collector 分桶）。
	checkAggName = "collectors"
	// checkCollectorField 是聚合分桶字段：ES 元字段 `_index`（见文件头偏差说明）。
	checkCollectorField = "_index"
	// checkAggSize 是 terms 桶上限，需覆盖"采集器 × 日期索引"（full_range 通配全部日期）。
	checkAggSize = 1000
	// invalidPresenceMessage 对齐 router.py 的 "invalid collector presence response"。
	invalidPresenceMessage = "invalid collector presence response"
	// checkQueryFailedMessage 对齐 router.py 的 "collector presence query failed"。
	checkQueryFailedMessage = "collector presence query failed"
	// checkSuccessMessage 对齐 router.py 成功分支的 "success"。
	checkSuccessMessage = "success"
	// checkFailureCode 对齐 router.py 失败分支的业务码（HTTP 恒 200，code=502 表示上游失败）。
	checkFailureCode = 502
	// newIOCollector 是新 IO 采集器名（判定 new_io_ready 的键）。
	newIOCollector = "new_io_usage"
)

// CheckParams 是 CheckJob 的输入（对齐 tap_check_job_by_cluster 的关键字参数）。
type CheckParams struct {
	From string
	To   string
	// JobID 为作业原生 ID（Python 已 str(jobid)）。
	JobID string
	// Groups 为用户组列表（用于 resolve_tags；nil 对齐 Python None）。
	Groups []string
}

// CheckTime 对齐 monitoring_time 的有效时间范围；DurationSec 为秒（float，
// 对齐 Python `(last - first).total_seconds()`；首末相同时为 0）。
type CheckTime struct {
	FirstSeen   string
	LastSeen    string
	DurationSec float64
}

// CheckData 对齐 tap_check_job_by_cluster 返回的 data 块。
type CheckData struct {
	Exists     bool
	NewIOReady bool
	Count      int64
	JobID      string
	// ObservedHosts 来自已授权样本的 hostname，不能等同于调度器执行节点。
	ObservedHosts []string
	// Time 为 nil 时对齐 Python 的 `time: {}`（不存在/不完整）。
	Time *CheckTime
}

// CheckResult 对齐 tap_check_job_by_cluster 返回的 {code,message,data}；
// Code==0 为成功，其余为失败（调用方据此返回 is_monitoring=false / best-effort 回退）。
type CheckResult struct {
	Code    int
	Message string
	Data    *CheckData
}

// CheckJob 执行聚合版作业监控检查：多 tag 并行、每 tag 单次 ES terms 聚合。
//
// 返回 Code==0 且 Data 非空表示检查成功；否则 Code 为失败码（502）。
func (s *Service) CheckJob(ctx context.Context, rc *jobs.ResolvedCluster, p CheckParams) CheckResult {
	if rc == nil {
		return CheckResult{Code: checkFailureCode, Message: checkQueryFailedMessage}
	}
	tags := s.effectiveTags(rc, p.Groups)
	queries := checkTagQueries(rc, tags)
	for i := range queries {
		queries[i].from = p.From
		queries[i].to = p.To
	}

	outcomes := make([]checkTagOutcome, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Add(1)
		go func(index int, q checkTagQuery) {
			defer wg.Done()
			outcomes[index] = s.checkTag(ctx, rc, p.JobID, q)
		}(i, q)
	}
	wg.Wait()

	// 任一 tag 失败 → 整体失败（对齐 Python 任一 tag 失败即返回错误）。
	for _, outcome := range outcomes {
		if outcome.errMessage != "" {
			return CheckResult{Code: checkFailureCode, Message: outcome.errMessage}
		}
	}

	exists := false
	newIOReady := len(tags) > 0
	var maxCount int64
	timeValid := true
	var first, last time.Time
	haveSpan := false
	hosts := make(map[string]struct{})
	for _, outcome := range outcomes {
		if outcome.haveSpan && outcome.timeValid {
			for _, host := range outcome.hosts {
				hosts[host] = struct{}{}
			}
		}
		var count int64
		for _, c := range outcome.counts {
			count += c
		}
		if count > 0 {
			exists = true
		}
		if outcome.counts[newIOCollector] <= 0 {
			newIOReady = false
		}
		if count > maxCount {
			maxCount = count
		}
		if count == 0 {
			continue
		}
		if !outcome.timeValid || !outcome.haveSpan {
			timeValid = false
			continue
		}
		if !haveSpan || outcome.first.Before(first) {
			first = outcome.first
		}
		if !haveSpan || outcome.last.After(last) {
			last = outcome.last
		}
		haveSpan = true
	}

	data := &CheckData{
		Exists:        exists,
		NewIOReady:    newIOReady,
		Count:         maxCount,
		JobID:         p.JobID,
		ObservedHosts: []string{},
	}
	for host := range hosts {
		data.ObservedHosts = append(data.ObservedHosts, host)
	}
	sort.Strings(data.ObservedHosts)
	if exists && timeValid && haveSpan {
		data.Time = &CheckTime{
			FirstSeen:   first.UTC().Format(time.RFC3339),
			LastSeen:    last.UTC().Format(time.RFC3339),
			DurationSec: last.Sub(first).Seconds(),
		}
	}
	return CheckResult{Code: 0, Message: checkSuccessMessage, Data: data}
}

// checkTagQuery 是单个待查 tag：filterTag 控制是否追加 clusterTag 过滤。
//
// 对齐 Python：condor 逐 tag 过滤；slurm 只查一次且不带 clusterTag（cluster 参数
// 即集群真实名），因而 slurm 的存在性与时间范围都覆盖全部 tag。
type checkTagQuery struct {
	from      string
	to        string
	tag       string
	filterTag bool
}

// checkTagQueries 依据集群类型与已解析 tag 生成待查 tag 列表（保序去重）。
func checkTagQueries(rc *jobs.ResolvedCluster, tags []string) []checkTagQuery {
	if rc.Type == "slurm" && rc.Meta != nil {
		if len(tags) == 0 {
			return nil
		}
		return []checkTagQuery{{tag: tags[0], filterTag: false}}
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]checkTagQuery, 0, len(tags))
	for _, tag := range tags {
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, checkTagQuery{tag: tag, filterTag: true})
	}
	return out
}

// checkTagOutcome 是单 tag 聚合结果的内部表示。
type checkTagOutcome struct {
	counts     map[string]int64
	hosts      []string
	first      time.Time
	last       time.Time
	haveSpan   bool
	timeValid  bool
	errMessage string
}

// checkTag 对单个 tag 执行一次 ES terms 聚合并解析结果。
func (s *Service) checkTag(ctx context.Context, rc *jobs.ResolvedCluster, jobID string, q checkTagQuery) checkTagOutcome {
	realName := realClusterName(rc)
	parser := s.parser()
	if parser == nil {
		return checkTagOutcome{errMessage: checkQueryFailedMessage}
	}
	jobFilters, err := parser.BuildJobFilter(jobID)
	if err != nil {
		return checkTagOutcome{errMessage: checkQueryFailedMessage}
	}
	searcher, err := s.searcherFor(realName)
	if err != nil {
		return checkTagOutcome{errMessage: checkQueryFailedMessage}
	}
	query := buildCheckQuery(realName, jobFilters, q)
	routing := ""
	if q.filterTag {
		routing = q.tag
	}
	result, err := searcher.Search(ctx, s.checkIndices(), query, routing)
	if err != nil {
		return checkTagOutcome{errMessage: checkQueryFailedMessage}
	}
	return parseCheckAggregations(result, s.registry())
}

// buildCheckQuery 构造单 tag 的检查聚合查询。
func buildCheckQuery(realName string, jobFilters []map[string]any, q checkTagQuery) map[string]any {
	filters := []map[string]any{
		{"term": map[string]any{"job_info.cluster_name.keyword": realName}},
	}
	filters = append(filters, jobFilters...)
	if q.from != "" && q.to != "" {
		filters = append(filters, map[string]any{"range": map[string]any{"@timestamp": map[string]any{"gte": q.from, "lte": q.to}}})
	}
	if q.filterTag && q.tag != "" {
		filters = append(filters, map[string]any{
			"term": map[string]any{"job_info.clusterTag.keyword": q.tag},
		})
	}
	return map[string]any{
		"query": map[string]any{
			"bool": map[string]any{"filter": filters},
		},
		"size": 0,
		"aggs": map[string]any{
			"observed_hosts": map[string]any{"terms": map[string]any{"field": "hostname.keyword", "size": 64}},
			checkAggName: map[string]any{
				"terms": map[string]any{"field": checkCollectorField, "size": checkAggSize},
				"aggs": map[string]any{
					"first_seen": map[string]any{"min": map[string]any{"field": "@timestamp"}},
					"last_seen":  map[string]any{"max": map[string]any{"field": "@timestamp"}},
				},
			},
		},
	}
}

// checkIndices 返回全部默认采集器的通配索引（对齐 Python 逐采集器遍历的口径，
// 但合并为一次搜索；collector 集合 = 注册顺序 PluginOrder，不含已退役的 io）。
func (s *Service) checkIndices() []string {
	colls := registryCollectors()
	indices := make([]string, 0, len(colls))
	reg := s.registry()
	for _, c := range colls {
		if reg != nil {
			indices = append(indices, reg.RenderIndexName(c, "*"))
			continue
		}
		indices = append(indices, c+"_collector_*")
	}
	return indices
}

// parseCheckAggregations 解析 terms 聚合：按 collector 汇总 count 与时间范围。
// 结构非法时返回 invalidPresenceMessage（对齐 presence 校验失败语义）。
func parseCheckAggregations(result *repository.SearchResult, reg *model.CollectorRegistry) checkTagOutcome {
	if result == nil {
		return checkTagOutcome{errMessage: invalidPresenceMessage}
	}
	aggRaw, ok := result.Aggregations[checkAggName].(map[string]any)
	if !ok {
		return checkTagOutcome{errMessage: invalidPresenceMessage}
	}
	bucketList, ok := aggRaw["buckets"].([]any)
	if !ok {
		return checkTagOutcome{errMessage: invalidPresenceMessage}
	}

	counts := make(map[string]int64)
	var first, last time.Time
	haveSpan := false
	timeValid := true
	for _, raw := range bucketList {
		bucket, ok := raw.(map[string]any)
		if !ok {
			return checkTagOutcome{errMessage: invalidPresenceMessage}
		}
		key, _ := bucket["key"].(string)
		collector := collectorFromIndexName(key, reg)
		if collector == "" {
			// 非本集群采集器索引（不应出现）：忽略，不影响已知采集器计数。
			continue
		}
		docCount, ok := aggInt64(bucket["doc_count"])
		if !ok || docCount < 0 {
			return checkTagOutcome{errMessage: invalidPresenceMessage}
		}
		counts[collector] += docCount
		if docCount == 0 {
			continue
		}
		bucketFirst, okFirst := aggTime(bucket["first_seen"])
		bucketLast, okLast := aggTime(bucket["last_seen"])
		if !okFirst || !okLast || bucketLast.Before(bucketFirst) {
			timeValid = false
			continue
		}
		if !haveSpan || bucketFirst.Before(first) {
			first = bucketFirst
		}
		if !haveSpan || bucketLast.After(last) {
			last = bucketLast
		}
		haveSpan = true
	}
	var hosts []string
	if hostAgg, ok := result.Aggregations["observed_hosts"].(map[string]any); ok {
		if buckets, ok := hostAgg["buckets"].([]any); ok {
			for _, raw := range buckets {
				if bucket, ok := raw.(map[string]any); ok {
					if host, ok := bucket["key"].(string); ok && host != "" {
						hosts = append(hosts, host)
					}
				}
			}
		}
	}
	return checkTagOutcome{counts: counts, hosts: hosts, first: first, last: last, haveSpan: haveSpan, timeValid: timeValid}
}

// collectorFromIndexName 从索引名提取 collector（镜像 service.extractCollectorFromIndex，
// 支持含下划线的 collector 名与旧站点前缀模式）。
func collectorFromIndexName(index string, reg *model.CollectorRegistry) string {
	at := strings.Index(index, "_collector_")
	if at < 0 {
		return ""
	}
	prefix := index[:at]
	if !strings.Contains(prefix, "_") {
		return prefix
	}
	parts := strings.SplitN(prefix, "_", 2)
	if reg != nil && reg.HasCollector(parts[1]) && !reg.HasCollector(prefix) {
		return parts[1]
	}
	return prefix
}

// aggInt64 把聚合响应中的数值（encoding/json 默认 float64，测试可能注入 int/int64）转 int64。
func aggInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	}
	return 0, false
}

// aggTime 解析 min/max 聚合的时间值：优先 value_as_string，回退 value（epoch millis）。
func aggTime(value any) (time.Time, bool) {
	m, ok := value.(map[string]any)
	if !ok {
		return time.Time{}, false
	}
	if text, ok := m["value_as_string"].(string); ok && text != "" {
		if t, err := time.Parse(time.RFC3339, text); err == nil {
			return t, true
		}
		if t, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return t, true
		}
	}
	if raw, ok := m["value"]; ok {
		if f, ok := numberFloat(raw); ok && f != 0 {
			return time.UnixMilli(int64(f)), true
		}
	}
	return time.Time{}, false
}

// numberFloat 把 JSON/测试注入的数值转 float64。
func numberFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}
