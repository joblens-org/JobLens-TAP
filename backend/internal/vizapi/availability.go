// availability.go 免认证可用性探测端点 GET /api/v2/share/{token}/availability
// （Phase 3 Task 8）。
//
// 移植权威：legacy/backend/api/stream_availability.py（HTTP 语义与错误码）+
// legacy/backend/tap/presence.py（count_for / omitted-total 语义）。
//
// 路径合并：legacy 逐 tag × 逐 collector 串行请求 `/data/raw?size=1&full_range`
// （tags×5 次）→ 现在每个 tag **单次进程内 ES terms 聚合**（按 collector 计数）。
// 响应字段（exists/count/job_id/cluster_name）与错误码
// （404/410/403/429/502 + Retry-After: 2）保持不变。
//
// 说明（偏差）：legacy 的并发闸使用 TAP StreamClient 的共享 admission；Go 侧
// 因 StreamDeps 的 admission 未暴露，这里为 availability 单独构造同参 admission
// （限额来源同为 Viz.StreamAdmission*），并发上限语义一致但计数不跨 lane 共享。
package vizapi

import (
	"context"
	"errors"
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

// availabilityTimeout 对齐 legacy anyio.fail_after(20)。
const availabilityTimeout = 20 * time.Second

// jobAvailability 数据可用性（原 share 面 GET /share/{token}/availability 迁入
// 访问令牌面）：令牌校验由 AgentTokenAuth 完成。
func (h *shareHandler) jobAvailability(c *gin.Context) {
	row := agentTokenFromContext(c)
	if row == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	clusterName := c.Param("cluster")
	jobID := c.Param("job")
	scope := requestJobScope(c.Request.Context())
	if scope == nil {
		abortDetail(c, http.StatusForbidden, "no authorized tags")
		return
	}
	windows, err := scope.TagWindows("", "")
	if err != nil {
		abortDetail(c, http.StatusForbidden, "no authorized time window")
		return
	}

	clusterNames := scope.ClusterRefs()
	subject := row.Username
	if subject == "" {
		subject = "share"
	}
	identity := detail.QueryIdentity{
		Subject: subject,
		Cluster: strings.Join(clusterNames, ","),
		Lane:    detail.LaneAgent,
	}
	if err := h.admission.Enter(identity); err != nil {
		c.Header("Retry-After", "2")
		abortDetail(c, http.StatusTooManyRequests, "busy")
		return
	}
	defer h.admission.Leave(identity)

	counter, bounded := h.availabilityCounter.(boundedAvailabilityCounter)
	if !bounded {
		abortDetail(c, http.StatusBadGateway, "availability upstream failed")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), availabilityTimeout)
	defer cancel()

	count := 0
	for _, window := range windows {
		counts, err := counter.CountWindow(ctx, availabilityWindow{ClusterRef: window.ClusterRef, JobID: jobID, From: window.From, To: window.To, Collectors: collectors.PluginOrder})
		if err != nil {
			abortDetail(c, http.StatusBadGateway, "availability upstream failed")
			return
		}
		count += share.SumCollectorCounts(counts, collectors.PluginOrder)
	}

	c.JSON(http.StatusOK, share.AvailabilityResult{
		Exists:      count > 0,
		Count:       count,
		JobID:       jobID,
		ClusterName: clusterName,
	})
}

// availabilityScopes 对齐 legacy clusters 构造：slurm 仅集群名；
// condor 逐去重 tag 拼 `name:tag`。
func availabilityScopes(meta *model.ClusterMeta, tags []string) []string {
	if meta.Type == "slurm" {
		return []string{meta.Name}
	}
	seen := map[string]bool{}
	scopes := make([]string, 0, len(tags))
	for _, tag := range tags {
		if seen[tag] {
			continue
		}
		seen[tag] = true
		scopes = append(scopes, meta.Name+":"+tag)
	}
	return scopes
}

// availabilityIdentityCluster 对齐 legacy QueryIdentity 的 cluster 字段：
// 无论集群类型都以 `name:tag` 逗号拼接（仅用于准入计数，不参与查询路由）。
func availabilityIdentityCluster(name string, tags []string) string {
	parts := make([]string, 0, len(tags))
	for _, tag := range tags {
		parts = append(parts, name+":"+tag)
	}
	return strings.Join(parts, ",")
}

// ---------------------------------------------------------------------------
// availability 的生产聚合实现（单次 ES terms 聚合）
// ---------------------------------------------------------------------------

// esAvailabilityCounter 是 AvailabilityCounter 的生产实现：对单个 tag 执行一次
// ES terms 聚合（`_index` 桶），按采集器汇总命中数。
type esAvailabilityCounter struct {
	query     *service.QueryService
	esManager *repository.ClientManager
	registry  *model.CollectorRegistry
}

type availabilityWindow struct {
	ClusterRef string
	JobID      string
	From       string
	To         string
	Collectors []string
}

type boundedAvailabilityCounter interface {
	CountWindow(context.Context, availabilityWindow) (map[string]int, error)
}

// newESAvailabilityCounter 构造生产聚合器；依赖缺失时返回不可用实现（端点 502）。
func newESAvailabilityCounter(query *service.QueryService, esManager *repository.ClientManager, cfg *config.Config) share.AvailabilityCounter {
	var registry *model.CollectorRegistry
	if cfg != nil {
		registry = cfg.Registry
	}
	if query == nil || esManager == nil {
		return unavailableAvailabilityCounter{}
	}
	return &esAvailabilityCounter{query: query, esManager: esManager, registry: registry}
}

// unavailableAvailabilityCounter 在依赖未装配时统一返回错误（端点映射 502）。
type unavailableAvailabilityCounter struct{}

// CountByCollector 实现 AvailabilityCounter：依赖缺失即失败。
func (unavailableAvailabilityCounter) CountByCollector(context.Context, string, string, []string) (map[string]int, error) {
	return nil, errors.New("availability query unavailable")
}

// CountByCollector 实现 AvailabilityCounter：单 tag 一次聚合，返回采集器计数。
func (c *esAvailabilityCounter) CountByCollector(ctx context.Context, clusterRef, job string, collectorsList []string) (map[string]int, error) {
	return c.CountWindow(ctx, availabilityWindow{ClusterRef: clusterRef, JobID: job, Collectors: collectorsList})
}

func (c *esAvailabilityCounter) CountWindow(ctx context.Context, window availabilityWindow) (map[string]int, error) {
	clusterRef, job, collectorsList := window.ClusterRef, window.JobID, window.Collectors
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
		filters = append(filters, service.ClusterTagFilter(clusterTag))
	}
	query := map[string]any{
		"size":             0,
		"track_total_hits": true,
		"query":            map[string]any{"bool": map[string]any{"filter": filters}},
		"aggs":             map[string]any{"collectors": map[string]any{"terms": map[string]any{"field": "_index", "size": 1024}}},
	}
	client, _, err := c.esManager.GetClientForCluster(clusterName)
	if err != nil {
		return nil, err
	}
	result, err := client.Search(ctx, indices, query, clusterTag)
	if err != nil {
		return nil, err
	}
	return parseCollectorAggregation(result.Aggregations, collectorsList, c.registry), nil
}

// clusterNameFilter 匹配作业所属集群。写入端键位现为 job_info.clusterName，
// 升级过渡期新旧键位并存（job_info.cluster_name 为升级前文档）；历史上还
// 曾有顶层 cluster_name 文档，故三者取或，避免只匹配其一导致计数为 0 的漏计。
func clusterNameFilter(clusterName string) map[string]any {
	return map[string]any{"bool": map[string]any{
		"should": []any{
			map[string]any{"term": map[string]any{"job_info.clusterName.keyword": clusterName}},
			map[string]any{"term": map[string]any{"job_info.cluster_name.keyword": clusterName}},
			map[string]any{"term": map[string]any{"cluster_name.keyword": clusterName}},
		},
		"minimum_should_match": 1,
	}}
}

// parseCollectorAggregation 把 ES `_index` 桶解析为「采集器 → 命中数」：
// 桶 key 命中某采集器的索引前缀即归入该采集器；否则按 key 原样作为采集器名。
// 未出现的采集器不写入 map（求和时按 0 计，等价 omitted-total）。
func parseCollectorAggregation(aggs map[string]any, collectorsList []string, registry *model.CollectorRegistry) map[string]int {
	counts := map[string]int{}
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
		counts[collector] += int(numericValue(bucket["doc_count"]))
	}
	return counts
}

// extractAggBuckets 从 ES 聚合响应提取 buckets 数组（容错缺失/类型不符）。
func extractAggBuckets(aggs map[string]any) []map[string]any {
	collectorsAgg, ok := aggs["collectors"].(map[string]any)
	if !ok {
		return nil
	}
	rawBuckets, ok := collectorsAgg["buckets"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(rawBuckets))
	for _, raw := range rawBuckets {
		if bucket, ok := raw.(map[string]any); ok {
			out = append(out, bucket)
		}
	}
	return out
}

// numericValue 把 JSON 数字（float64 / json.Number / int）转为 float64。
func numericValue(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}
