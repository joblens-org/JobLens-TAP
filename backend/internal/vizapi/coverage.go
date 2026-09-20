// coverage.go 作业数据覆盖区间端点
// GET /api/v2/agent/{token}/jobs/{cluster}/{job}/coverage
//
// 语义：在授权时间窗内做一次 ES min/max 聚合，回答"这个作业有哪些时间段真的
// 采到了数据"。与 availability 的区别：
//   - availability 只回答窗口内是否有记录（count>0），不告诉时间范围；
//   - coverage 返回窗口内最早/最晚记录时间与计数（按采集器拆分），
//     便于 Agent 直接构造有数据交集的 from/to 读取历史，而不是对已结束作业
//     白等轮询或误判"无数据"。
//
// 授权与窗口裁剪复用 Agent 面统一路径（授权窗口 = 作业提交时间 ~ 最后一次
// 确认存活时间；请求 from/to 与之取交集）。
package vizapi

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/share"
)

// coverageTimeout 与 availability 一致（对齐 legacy anyio.fail_after(20)）。
const coverageTimeout = 20 * time.Second

// errCoverageUnavailable 是聚合依赖未装配时的统一错误（端点映射 502）。
var errCoverageUnavailable = errors.New("coverage query unavailable")

// coverageWindow 是 coverage 单 tag 聚合入参。
type coverageWindow struct {
	ClusterRef string
	JobID      string
	From       string
	To         string
	Collectors []string
}

// jobCoverage 返回作业在授权窗口内有采集数据的时间段。
func (h *shareHandler) jobCoverage(c *gin.Context) {
	row := agentTokenFromContext(c)
	if row == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	clusterName := c.Param("cluster")
	jobID := c.Param("job")
	fromTime := c.Query("from")
	toTime := c.Query("to")
	if (fromTime != "") != (toTime != "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be provided together"})
		return
	}
	scope := requestJobScope(c.Request.Context())
	if scope == nil {
		abortDetail(c, http.StatusForbidden, "no authorized tags")
		return
	}
	windows, err := scope.TagWindows(fromTime, toTime)
	if err != nil {
		// 请求窗口与授权区间无交集（或 from/to 无法解析）：不是上游故障，重试无意义。
		writeJobWindowError(c, err)
		return
	}

	clusterRefs := scope.ClusterRefs()
	subject := row.Username
	if subject == "" {
		subject = "share"
	}
	identity := detail.QueryIdentity{
		Subject: subject,
		Cluster: strings.Join(clusterRefs, ","),
		Lane:    detail.LaneAgent,
	}
	if err := h.admission.Enter(identity); err != nil {
		c.Header("Retry-After", "2")
		abortDetail(c, http.StatusTooManyRequests, "busy")
		return
	}
	defer h.admission.Leave(identity)

	ctx, cancel := context.WithTimeout(c.Request.Context(), coverageTimeout)
	defer cancel()

	merged := map[string]share.CollectorCoverage{}
	from, to := windows[0].From, windows[0].To
	for _, window := range windows {
		from = *earlier(&from, &window.From)
		to = *later(&to, &window.To)
		coverages, err := h.coverageCounter.CoverageByCollector(ctx, window.ClusterRef, jobID, window.From, window.To, collectors.PluginOrder)
		if err != nil {
			abortDetail(c, http.StatusBadGateway, "coverage upstream failed")
			return
		}
		for _, name := range collectors.PluginOrder {
			item, ok := coverages[name]
			if !ok {
				continue
			}
			merged[name] = mergeCollectorCoverage(merged[name], item)
		}
	}

	count := 0
	var first, last *string
	for _, name := range collectors.PluginOrder {
		item, ok := merged[name]
		if !ok {
			continue
		}
		count += item.Count
		first = earlier(first, item.From)
		last = later(last, item.To)
	}
	c.JSON(http.StatusOK, share.CoverageResult{
		Exists:           count > 0,
		From:             first,
		To:               last,
		Count:            count,
		Collectors:       merged,
		JobID:            jobID,
		ClusterName:      clusterName,
		AuthorizedWindow: share.CoverageWindow{From: from, To: to},
	})
}

// mergeCollectorCoverage 合并同一采集器跨 tag/多索引的覆盖区间：计数相加，
// from 取最早、to 取最晚。
func mergeCollectorCoverage(dst, src share.CollectorCoverage) share.CollectorCoverage {
	return share.CollectorCoverage{
		From:  earlier(dst.From, src.From),
		To:    later(dst.To, src.To),
		Count: dst.Count + src.Count,
	}
}

// earlier 返回两个时间串中较早者；nil 与解析失败按字典序兜底。
func earlier(a, b *string) *string {
	return pickTime(a, b, true)
}

// later 返回两个时间串中较晚者；nil 与解析失败按字典序兜底。
func later(a, b *string) *string {
	return pickTime(a, b, false)
}

func pickTime(a, b *string, wantEarlier bool) *string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if less, ok := compareCoverageTime(*a, *b); ok {
		if less == wantEarlier {
			return a
		}
		return b
	}
	if (*a < *b) == wantEarlier {
		return a
	}
	return b
}

// compareCoverageTime 解析两个时间串并比较；任一侧无法解析时返回 ok=false。
func compareCoverageTime(a, b string) (less bool, ok bool) {
	left, leftOK := parseCoverageTime(a)
	right, rightOK := parseCoverageTime(b)
	if !leftOK || !rightOK {
		return false, false
	}
	return left.Before(right), true
}

func parseCoverageTime(raw string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// ---------------------------------------------------------------------------
// coverage 的生产聚合实现（单次 ES terms + min/max 聚合）
// ---------------------------------------------------------------------------

// esCoverageCounter 是 CoverageCounter 的生产实现：对单个 tag 执行一次
// `_index` terms 聚合，桶内用 min/max 求该采集器最早/最晚记录时间。
type esCoverageCounter struct {
	query     *service.QueryService
	esManager *repository.ClientManager
	registry  *model.CollectorRegistry
}

// newESCoverageCounter 构造生产聚合器；依赖缺失时返回不可用实现（端点 502）。
func newESCoverageCounter(query *service.QueryService, esManager *repository.ClientManager, cfg *config.Config) share.CoverageCounter {
	var registry *model.CollectorRegistry
	if cfg != nil {
		registry = cfg.Registry
	}
	if query == nil || esManager == nil {
		return unavailableCoverageCounter{}
	}
	return &esCoverageCounter{query: query, esManager: esManager, registry: registry}
}

// unavailableCoverageCounter 在依赖未装配时统一返回错误（端点映射 502）。
type unavailableCoverageCounter struct{}

// CoverageByCollector 实现 share.CoverageCounter：依赖缺失即失败。
func (unavailableCoverageCounter) CoverageByCollector(context.Context, string, string, string, string, []string) (map[string]share.CollectorCoverage, error) {
	return nil, errCoverageUnavailable
}

// CoverageByCollector 实现 share.CoverageCounter：单 tag 一次聚合。
func (c *esCoverageCounter) CoverageByCollector(ctx context.Context, clusterRef, job, from, to string, collectorsList []string) (map[string]share.CollectorCoverage, error) {
	window := coverageWindow{ClusterRef: clusterRef, JobID: job, From: from, To: to, Collectors: collectorsList}
	clusterName, clusterTag := config.ParseClusterFilter(clusterRef)
	indices := c.query.IndexService().ResolveWildcardIndices("", collectorsList)
	jobFilters, err := c.query.ParserService().BuildJobFilter(job)
	if err != nil {
		return nil, err
	}
	filters := make([]any, 0, len(jobFilters)+2)
	filters = append(filters, clusterNameFilter(clusterName))
	if window.From != "" && window.To != "" {
		filters = append(filters, map[string]any{"range": map[string]any{"@timestamp": map[string]any{"gte": window.From, "lte": window.To}}})
	}
	for _, filter := range jobFilters {
		filters = append(filters, filter)
	}
	if clusterTag != "" {
		filters = append(filters, map[string]any{"term": map[string]any{"job_info.clusterTag.keyword": clusterTag}})
	}
	query := map[string]any{
		"size":             0,
		"track_total_hits": true,
		"query":            map[string]any{"bool": map[string]any{"filter": filters}},
		"aggs": map[string]any{"collectors": map[string]any{
			"terms": map[string]any{"field": "_index", "size": 1024},
			"aggs": map[string]any{
				"first_seen": map[string]any{"min": map[string]any{"field": "@timestamp"}},
				"last_seen":  map[string]any{"max": map[string]any{"field": "@timestamp"}},
			},
		}},
	}
	client, _, err := c.esManager.GetClientForCluster(clusterName)
	if err != nil {
		return nil, err
	}
	result, err := client.Search(ctx, indices, query, clusterTag)
	if err != nil {
		return nil, err
	}
	return parseCollectorCoverage(result.Aggregations, collectorsList, c.registry), nil
}

// parseCollectorCoverage 把 `_index` 桶（含 min/max 子聚合）解析为
// 「采集器 → 覆盖区间」；同一采集器的多个索引桶合并计数与区间。
func parseCollectorCoverage(aggs map[string]any, collectorsList []string, registry *model.CollectorRegistry) map[string]share.CollectorCoverage {
	out := map[string]share.CollectorCoverage{}
	buckets := extractAggBuckets(aggs)
	prefixToCollector := map[string]string{}
	if registry != nil {
		for _, collector := range collectorsList {
			prefix := strings.TrimSuffix(registry.RenderIndexName(collector, "*"), "*")
			if prefix == "" {
				continue
			}
			prefixToCollector[prefix] = collector
		}
	}
	for _, bucket := range buckets {
		key, _ := bucket["key"].(string)
		collector := key
		for prefix, candidate := range prefixToCollector {
			if strings.HasPrefix(key, prefix) {
				collector = candidate
				break
			}
		}
		if collector == "" {
			continue
		}
		item := share.CollectorCoverage{
			From:  coverageTimeString(bucket["first_seen"]),
			To:    coverageTimeString(bucket["last_seen"]),
			Count: int(numericValue(bucket["doc_count"])),
		}
		out[collector] = mergeCollectorCoverage(out[collector], item)
	}
	return out
}

// coverageTimeString 把 ES min/max 聚合值渲染为时间串：优先 value_as_string
// （date 字段的 ISO 文本），其次按 epoch 毫秒换算 RFC3339Nano(UTC)，
// 再次原样字符串（keyword 时间字段）。空桶（value=null）返回 nil。
func coverageTimeString(raw any) *string {
	agg, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if text, ok := agg["value_as_string"].(string); ok && text != "" {
		return &text
	}
	switch value := agg["value"].(type) {
	case string:
		if value == "" {
			return nil
		}
		return &value
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
		text := time.UnixMilli(int64(value)).UTC().Format(time.RFC3339Nano)
		return &text
	}
	return nil
}
