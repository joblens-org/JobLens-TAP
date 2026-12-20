// Package monitor 实现前端面 job_monitor_data 的三路径统一编排（Phase 3 Task 4）。
//
// 移植权威：legacy/backend/services/monitor_service.py（三路径分派）、
// legacy/backend/tap/router.py（per-tag 路由与合并）、tap/cursor.py（分页与 since）、
// tap/transforms.py（section 派生，见 sections.go）。
//
// # 路径合并优化（计划 Task 4 的 5 个要点）
//
//  1. 三路径统一编排：GetMonitorData 在同一 ES 客户端与同一窗口解析下分派
//     sections+interval → timeseries；sections → raw+section 过滤；默认 → raw。
//     timeseries 原为逐 tag 串行 TAP HTTP，现为一次进程内编排（各 tag 并发完成
//     ES 聚合后用 _merge_timeseries_responses 语义归并）。
//  2. collector 并行：raw 路径对采集器集合并发执行 ES 查询（sync.WaitGroup），
//     对外记录顺序 = 采集器注册顺序（PluginOrder，difftest 锁定）。
//  3. since 下推：把 since 提升为 ES `@timestamp` range 的下界（effective from），
//     不再保留 Python 侧 filter_monitor_data_by_since 后过滤。
//  4. 单层 cursor：以一条 HMAC 签名 cursor 取代「JobLens 外层 cursor + TAP 内层
//     RawCollectorCursor」双层结构（镜像 tap/cursor.py 与 internal/service/
//     stream_cursor.go 的签名/过期语义）；对外响应字段与错误语义不变——
//     cursor 无效/过期/scope 变化一律 `{require_full_refresh: true}`。
//  5. 字段投影：保持 8 个 data.* 顶层投影与 flatten=false。
//
// # 已知偏差
//
//   - raw 多 tag 归并：Python 把逗号拼接的多 tag cluster 参数交给 TAP，由 TAP
//     逐 tag 并发查询后按时间倒序归并。Go 版改为单次 ES 查询 + `terms` 过滤
//     `job_info.clusterTag.keyword` 覆盖全部已授权 tag（保持授权边界）；对
//     flatten=false 的 raw 记录，二者均为「全 tag 记录按 @timestamp 倒序取前 N」，
//     结果等价，且少一跳 HTTP。
//   - 错误文案：ES 查询失败时返回 500，msg 为 Go 侧错误文本（Python 为 TAP
//     message），状态字段/形态一致。
package monitor

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
)

// defaultMonitorSize 对齐 Python：limit 缺失/非法时单次记录上限 10000。
const defaultMonitorSize = 10000

// cursorTTL 对齐 tap/router.RawCollectorCursor.expires 默认值（now + 300s）。
const cursorTTL = 300 * time.Second

// monitorRawFields 是 raw 路径固定的 8 个顶层 data.* 投影（对齐 monitor_service.py）。
const monitorRawFields = "data.summary,data.job_total,data.job_latency," +
	"data.files,data.processes,data.job_ops,data.job_metadata_ops_total," +
	"data.job_metadata_ops_rate"

// Params 是 GetMonitorData 的输入（对齐 get_monitor_data 的关键字参数）。
type Params struct {
	Authorization  *jobs.AuthorizedJobScope
	RequestedStart string
	RequestedEnd   string
	JobID          string
	ClusterName    string
	StartTime      string
	EndTime        string
	Sections       []string
	Interval       string
	Since          string
	Cursor         string
	// CursorProvided 区分「cursor 键缺省/为 null」与「显式传入空串」：
	// Python `cursor is not None` 对显式空串为真，会开启分页封装。
	CursorProvided bool
	// Limit 为 JSON 数字（json.Number / float64）或 nil（对齐 Python 的 isinstance 判定）。
	Limit  any
	Groups []string
}

// Result 对齐 get_monitor_data 返回的 {status,msg,data}（端点 HTTP 恒 200）。
type Result struct {
	Status string
	Msg    string
	Data   any
}

// Searcher 是 monitor 服务对 ES 的最小依赖（*repository.ESClient 即满足），
// 便于测试注入 fake 并统计查询次数/断言查询体。
type Searcher interface {
	Search(ctx context.Context, indices []string, query map[string]any, routing string, maxBytes ...int64) (*repository.SearchResult, error)
}

// SearcherForFunc 按集群解析 ES 客户端（生产默认走 ClientManager 惰性缓存）。
type SearcherForFunc func(clusterName string) (Searcher, error)

// TimeseriesFunc 执行单 tag 的进程内时序聚合（默认封装 QueryService）。
type TimeseriesFunc func(ctx context.Context, clusterRef string, req *model.TimeSeriesRequest, metrics []string) (*model.TimeSeriesResponse, error)

// Service 是三路径监控数据服务。
type Service struct {
	cfg            *config.Config
	query          *service.QueryService
	searcherFor    SearcherForFunc
	timeseriesFunc TimeseriesFunc
	now            func() time.Time
	signer         monitorSigner
	cursorTTL      time.Duration

	// peakMu 保护 peakCache（PeakByJobs 的峰值 TTL 缓存）；惰性初始化，
	// 测试里直接构造 Service 字面量时零值可用。
	peakMu    sync.Mutex
	peakCache map[string]peakEntry

	// collectTrigger 是 job_opt / agent collect 复用的单 tag 采集触发接缝；
	// 由 SetCollectTrigger 注入（生产封装 service.CollectionService.TriggerCollection）。
	collectTrigger       CollectTriggerFunc
	directCollectTrigger DirectCollectTriggerFunc
}

// NewService 构造监控数据服务：复用 Phase 1/2 的 QueryService 与 ES 单例管理器。
func NewService(cfg *config.Config, query *service.QueryService, esManager *repository.ClientManager) *Service {
	s := &Service{
		cfg:       cfg,
		query:     query,
		now:       time.Now,
		cursorTTL: cursorTTL,
	}
	key := ""
	if cfg != nil {
		key = cfg.StreamCursorKey
	}
	s.signer = newMonitorSigner(key)
	s.searcherFor = func(clusterName string) (Searcher, error) {
		if esManager == nil {
			return nil, errors.New("es client manager unavailable")
		}
		client, _, err := esManager.GetClientForCluster(clusterName)
		if err != nil {
			return nil, err
		}
		return client, nil
	}
	s.timeseriesFunc = func(ctx context.Context, clusterRef string, req *model.TimeSeriesRequest, metrics []string) (*model.TimeSeriesResponse, error) {
		if query == nil {
			return nil, errors.New("query service unavailable")
		}
		return query.ExecuteMultiMetricTimeSeriesQuery(ctx, clusterRef, req, metrics)
	}
	return s
}

// GetMonitorData 对齐 monitor_service.get_monitor_data：按 sections/interval 组合
// 分派三路径，返回 {status,msg,data}。
func (s *Service) GetMonitorData(ctx context.Context, rc *jobs.ResolvedCluster, p Params) Result {
	if rc == nil {
		return Result{Status: "500", Msg: "Failed to get job monitor data: cluster not found", Data: nil}
	}

	hasPagination := p.CursorProvided || p.Cursor != "" || isPositiveLimit(p.Limit)
	size := defaultMonitorSize
	if n, ok := positiveInt(p.Limit); ok {
		size = n
	}

	// cursor 解码失败一律 require_full_refresh（对齐 decode_joblens_cursor 的 None 分支）。
	var decoded *monitorCursor
	if p.Cursor != "" {
		cursor, err := s.signer.decode(p.Cursor, s.now())
		if err != nil {
			return requireFullRefresh()
		}
		decoded = cursor
	}
	if p.Authorization != nil {
		bounded, err := authorizedCursorParams(p, decoded)
		if err != nil {
			return requireFullRefresh()
		}
		p = bounded
	}

	tags := s.effectiveTags(rc, p.Groups)
	realName := realClusterName(rc)
	fromISO := p.StartTime
	toISO := p.EndTime
	if strings.TrimSpace(toISO) == "" {
		toISO = s.now().Format(time.RFC3339Nano)
	}
	// since 下推：区间下界提升为 max(from, since)，不再做 Python 侧后过滤。
	effFrom := s.effectiveFrom(fromISO, p.Since)

	// ===== 路径 1：sections + interval → timeseries =====
	if len(p.Sections) > 0 && strings.TrimSpace(p.Interval) != "" {
		return s.timeseriesPath(ctx, rc, p, realName, tags, effFrom, toISO)
	}

	// ===== 路径 2/3：sections（无 interval）→ raw+section 过滤；默认 raw =====
	return s.rawPath(ctx, rc, p, realName, tags, fromISO, toISO, effFrom, size, hasPagination, decoded)
}

// timeseriesPath 路径 1：多 tag 并发聚合 + _merge_timeseries_responses 归并。
func (s *Service) timeseriesPath(ctx context.Context, rc *jobs.ResolvedCluster, p Params, realName string, tags []string, fromISO, toISO string) Result {
	metricsStr := sectionMetrics(p.Sections)
	metrics := splitMetric(metricsStr)
	if len(metrics) == 0 {
		return noDataFound()
	}

	// Slurm 只查一次且 cluster_name 不带 tag（对齐 router.tap_query_timeseries_by_cluster）。
	queryTags := tags
	if rc.Type == "slurm" && rc.Meta != nil {
		if len(tags) > 0 {
			queryTags = tags[:1]
		} else {
			queryTags = []string{""}
		}
	}

	results := make([]timeseriesResult, len(queryTags))
	var wg sync.WaitGroup
	for i, tag := range queryTags {
		wg.Add(1)
		go func(index int, tag string) {
			defer wg.Done()
			clusterRef := realName
			if (rc.Type != "slurm" || rc.Meta == nil) && tag != "" {
				clusterRef = realName + ":" + tag
			}
			req := &model.TimeSeriesRequest{
				Cluster:  clusterRef,
				Job:      p.JobID,
				Metric:   metricsStr,
				Interval: p.Interval,
				From:     fromISO,
				To:       toISO,
				Agg:      "avg",
			}
			resp, err := s.timeseriesFunc(ctx, clusterRef, req, metrics)
			if err != nil {
				// 对齐 Python：单 tag 失败仅告警并跳过（不影响其余 tag 归并）。
				slog.Warn("monitor timeseries query failed", "cluster", clusterRef, "error", err)
				return
			}
			results[index] = timeseriesResponseToResult(resp)
		}(i, tag)
	}
	wg.Wait()

	merged := mergeTimeseriesResults(results)
	monitorData := adaptTimeseriesToSectionedData(merged.Records, p.Sections, p.Interval)
	if len(monitorData) == 0 {
		return noDataFound()
	}
	return success(monitorData)
}

// rawPath 路径 2/3：collector 并行的 raw 查询 + 可选 section 过滤 + 单层 cursor。
func (s *Service) rawPath(
	ctx context.Context,
	rc *jobs.ResolvedCluster,
	p Params,
	realName string,
	tags []string,
	fromISO, toISO, effFrom string,
	size int,
	hasPagination bool,
	decoded *monitorCursor,
) Result {
	// 对齐 tap_query_raw_by_cluster：单次预算 = min(size, 10000)。
	budget := size
	if budget > defaultMonitorSize {
		budget = defaultMonitorSize
	}

	selected := registryCollectors()
	scope := rawScope(s.clusterParam(rc, tags), p.JobID, fromISO, p.EndTime, selected)

	startIndex := 0
	searchAfterByCollector := map[string][]any{}
	if decoded != nil {
		if decoded.Scope != scope {
			return requireFullRefresh()
		}
		index := indexOf(selected, decoded.Collector)
		if index < 0 {
			return requireFullRefresh()
		}
		startIndex = index
		if len(decoded.SearchAfter) > 0 {
			searchAfterByCollector[decoded.Collector] = decoded.SearchAfter
		}
	}

	pages := s.fetchCollectorPages(ctx, rc, p.JobID, realName, tags, effFrom, toISO, budget, selected[startIndex:], searchAfterByCollector)
	records, nextCollector, nextSearchAfter, hasMore, err := mergeRawPages(pages, budget)
	if err != nil {
		return Result{Status: "500", Msg: err.Error(), Data: nil}
	}

	rawMonitor := detail.AdaptRawToMonitorData(records)
	monitorData := make(map[string]any, len(rawMonitor))
	for key, value := range rawMonitor {
		monitorData[key] = value
	}

	if len(p.Sections) > 0 {
		monitorData = buildSectionedFromRaw(monitorData, p.Sections)
	}

	if hasPagination {
		var next any
		if hasMore {
			cursor := monitorCursor{
				Version:     1,
				Scope:       scope,
				Collector:   nextCollector,
				SearchAfter: nextSearchAfter,
				Expires:     s.now().Add(s.cursorTTL).Unix(),
			}
			if p.Authorization != nil {
				cursor.Window = &monitorCursorWindow{From: fromISO, To: toISO, Authorization: authorizationFingerprint(p.Authorization), Request: requestFingerprint(p)}
			}
			encoded, encodeErr := s.signer.encode(cursor)
			if encodeErr != nil {
				return Result{Status: "500", Msg: encodeErr.Error(), Data: nil}
			}
			next = encoded
		}
		monitorData["pagination"] = map[string]any{"has_more": hasMore, "next_cursor": next}
	}

	if !hasMonitorData(monitorData) {
		return noDataFound()
	}
	return success(monitorData)
}

// fetchCollectorPages 并发执行各 collector 的 ES 查询；返回顺序 = 传入 collectors 顺序。
func (s *Service) fetchCollectorPages(
	ctx context.Context,
	rc *jobs.ResolvedCluster,
	job, realName string,
	tags []string,
	fromISO, toISO string,
	size int,
	collectorsList []string,
	searchAfterByCollector map[string][]any,
) []collectorPage {
	pages := make([]collectorPage, len(collectorsList))
	var wg sync.WaitGroup
	for i, collector := range collectorsList {
		wg.Add(1)
		go func(index int, collector string) {
			defer wg.Done()
			page := collectorPage{collector: collector}
			indices, query, err := s.buildRawQueryForCollector(rc, job, collector, fromISO, toISO, size, searchAfterByCollector[collector], tags)
			if err != nil {
				page.err = err
				pages[index] = page
				return
			}
			searcher, err := s.searcherFor(realName)
			if err != nil {
				page.err = err
				pages[index] = page
				return
			}
			result, err := searcher.Search(ctx, indices, query, "")
			if err != nil {
				page.err = fmt.Errorf("TAP query failed: %w", err)
				pages[index] = page
				return
			}
			page.records, page.sorts = s.convertHits(result.Hits, realName)
			page.hasMore = int64(len(result.Hits)) < result.Total || len(result.Hits) >= size
			pages[index] = page
		}(i, collector)
	}
	wg.Wait()
	return pages
}

// buildRawQueryForCollector 构建单 collector 的 ES 查询（stage：since 已并入 from）。
func (s *Service) buildRawQueryForCollector(
	rc *jobs.ResolvedCluster,
	job, collector, fromISO, toISO string,
	size int,
	searchAfter []any,
	tags []string,
) ([]string, map[string]any, error) {
	if s.query == nil {
		return nil, nil, errors.New("query service unavailable")
	}
	parser := s.query.ParserService()
	fromTime, err := parser.ParseTime(fromISO)
	if err != nil {
		return nil, nil, fmt.Errorf("parse from time: %w", err)
	}
	toTime, err := parser.ParseTime(toISO)
	if err != nil {
		return nil, nil, fmt.Errorf("parse to time: %w", err)
	}
	indices, err := s.query.IndexService().ResolveIndices(collector, fromTime, toTime, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve indices: %w", err)
	}
	jobFilters, err := parser.BuildJobFilter(job)
	if err != nil {
		return nil, nil, err
	}
	req := &model.RawQueryRequest{Job: job, Size: size, Flatten: false}
	query := s.query.BuildRawQuery(req, fromTime, toTime, searchAfter, parser.ParseFields(monitorRawFields), realClusterName(rc), "", jobFilters)
	// condor：一次 `terms` 覆盖全部已授权 tag，等价于逐 tag 查询后归并且不越权。
	if rc.Type != "slurm" || rc.Meta == nil {
		query = appendTagTermsFilter(query, tags)
	}
	return indices, query, nil
}

// convertHits 把 ES 命中转为 raw 记录 dict（collector/time/data），并保留 hit sort。
func (s *Service) convertHits(hits []repository.SearchHit, clusterName string) ([]map[string]any, [][]any) {
	records := make([]map[string]any, 0, len(hits))
	sorts := make([][]any, 0, len(hits))
	for _, hit := range hits {
		record := service.FlattenHit(hit, clusterName, false, s.registry())
		records = append(records, map[string]any{
			"collector": record.Collector,
			"time":      record.Time,
			"data":      record.Data,
			"host":      record.Host,
			"cluster":   record.Cluster,
		})
		sorts = append(sorts, hit.Sort)
	}
	return records, sorts
}

// mergeRawPages 按 collectors 顺序归并分页结果并应用 budget；返回下一页 cursor 定位。
//
// cursor 定位语义对齐 Python tap_query_raw_by_cluster：budget 在中途耗尽时停在
// 当前 collector（携带 search_after）；恰好跨 collector 边界时指向下一个有数据的
// collector（search_after 为空）。
func mergeRawPages(pages []collectorPage, budget int) ([]map[string]any, string, []any, bool, error) {
	for _, page := range pages {
		if page.err != nil {
			return nil, "", nil, false, page.err
		}
	}
	records := make([]map[string]any, 0)
	for _, page := range pages {
		for j, record := range page.records {
			if len(records) >= budget {
				var searchAfter []any
				if j > 0 {
					searchAfter = page.sorts[j-1]
				}
				return records, page.collector, searchAfter, true, nil
			}
			records = append(records, record)
		}
	}
	for _, page := range pages {
		if page.hasMore && len(page.sorts) > 0 {
			return records, page.collector, page.sorts[len(page.sorts)-1], true, nil
		}
	}
	return records, "", nil, false, nil
}

// hasMonitorData 对齐 Python 的 `_has_monitor_data` 检查：任一采集器任一 output
// 的 timestamp 非空即有数据。
func hasMonitorData(monitorData map[string]any) bool {
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		for _, out := range def.Outputs {
			if entry, ok := monitorData[out.Key].(map[string]any); ok && truthy(entry["timestamp"]) {
				return true
			}
		}
	}
	return false
}

// effectiveTags 解析已授权 tag（condor 按 group_schedd_map，slurm 原样）。
func (s *Service) effectiveTags(rc *jobs.ResolvedCluster, groups []string) []string {
	if rc.Meta == nil {
		return append([]string(nil), rc.Tags...)
	}
	return cluster.ResolveTags(rc.Meta, rc.Entry, groups)
}

// clusterParam 对齐 Python 的 cluster_param：slurm 无 tag 后缀，condor 逗号拼接。
func (s *Service) clusterParam(rc *jobs.ResolvedCluster, tags []string) string {
	realName := realClusterName(rc)
	if rc.Type == "slurm" && rc.Meta != nil {
		return realName
	}
	parts := make([]string, 0, len(tags))
	for _, tag := range tags {
		ref := realName
		if tag != "" {
			ref += ":" + tag
		}
		parts = append(parts, ref)
	}
	return strings.Join(parts, ",")
}

// effectiveFrom 计算 ES 查询区间下界：since 可解析且晚于 from 时取 since（since 下推）。
func (s *Service) effectiveFrom(fromISO, since string) string {
	if strings.TrimSpace(since) == "" {
		return fromISO
	}
	parser := s.parser()
	fromTime, err := parser.ParseTime(fromISO)
	if err != nil {
		return fromISO
	}
	sinceTime, err := parser.ParseTime(since)
	if err != nil {
		return fromISO
	}
	if sinceTime.After(fromTime) {
		return since
	}
	return fromISO
}

// parser 返回解析服务（query 缺失时回退独立实例，保证纯函数路径可测）。
func (s *Service) parser() *service.ParserService {
	if s.query != nil && s.query.ParserService() != nil {
		return s.query.ParserService()
	}
	return service.NewParserService()
}

// registry 返回采集器注册中心（cfg 缺失时返回 nil，FlattenHit 对 nil 容错）。
func (s *Service) registry() *model.CollectorRegistry {
	if s.cfg == nil {
		return nil
	}
	return s.cfg.Registry
}

// registryCollectors 返回采集器注册顺序（对齐 CURRENT_COLLECTORS = tuple(COLLECTOR_REGISTRY)）。
func registryCollectors() []string {
	out := make([]string, 0, len(collectors.PluginOrder))
	out = append(out, collectors.PluginOrder...)
	return out
}

// realClusterName 取集群真实名（Manager 元数据 Name 优先，回退解析名）。
func realClusterName(rc *jobs.ResolvedCluster) string {
	if rc.Meta != nil && rc.Meta.Name != "" {
		return rc.Meta.Name
	}
	return rc.Name
}

// appendTagTermsFilter 在 bool.filter 追加 job_info.clusterTag.keyword 的过滤：
// 命中任一已授权 tag 或空 tag（采集端未回填），见 service.ClusterTagTermsFilter。
func appendTagTermsFilter(query map[string]any, tags []string) map[string]any {
	filter := service.ClusterTagTermsFilter(tags)
	queryBody, ok := query["query"].(map[string]any)
	if !ok {
		return query
	}
	boolQuery, ok := queryBody["bool"].(map[string]any)
	if !ok {
		return query
	}
	filters, _ := boolQuery["filter"].([]map[string]any)
	boolQuery["filter"] = append(filters, filter)
	return query
}

// rawScope 计算 cursor scope（对齐 tap/router.py 的 sha256(json.dumps([...]))，
// 内容与 Python 对齐：cluster_param/job/from/to/collectors/fields/flatten/full_range）。
func rawScope(clusterParam, job, from, to string, collectorsList []string) string {
	payload, err := json.Marshal([]any{clusterParam, job, from, to, collectorsList, monitorRawFields, false, false})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// positiveInt 对齐 Python `isinstance(limit,(int,float)) and limit > 0` 的整型化。
func positiveInt(limit any) (int, bool) {
	switch value := limit.(type) {
	case json.Number:
		f, err := value.Float64()
		if err != nil || f <= 0 {
			return 0, false
		}
		return int(f), true
	case float64:
		if value <= 0 {
			return 0, false
		}
		return int(value), true
	case int:
		if value <= 0 {
			return 0, false
		}
		return value, true
	case int64:
		if value <= 0 {
			return 0, false
		}
		return int(value), true
	}
	return 0, false
}

// isPositiveLimit 判定 limit 是否为合法正数。
func isPositiveLimit(limit any) bool {
	_, ok := positiveInt(limit)
	return ok
}

// indexOf 返回字符串切片中首个匹配下标，未命中返回 -1。
func indexOf(list []string, target string) int {
	for i, value := range list {
		if value == target {
			return i
		}
	}
	return -1
}

// success / noDataFound / requireFullRefresh 对齐 monitor_service 的三类返回。
func success(data any) Result {
	return Result{Status: "200", Msg: "Get job monitor data success", Data: data}
}

func noDataFound() Result {
	return Result{Status: "404", Msg: "The usage of job resources has not been collected yet", Data: nil}
}

func requireFullRefresh() Result {
	return Result{Status: "200", Msg: "Cursor expired, full refresh required", Data: map[string]any{"require_full_refresh": true}}
}

// collectorPage 是单 collector 的一次 ES 查询结果。
type collectorPage struct {
	collector string
	records   []map[string]any
	sorts     [][]any
	hasMore   bool
	err       error
}

// monitorCursor 是单层签名 cursor 负载（替代 Python 的双层 cursor）。
type monitorCursor struct {
	Window      *monitorCursorWindow `json:"window,omitempty"`
	Version     int                  `json:"v"`
	Scope       string               `json:"scope"`
	Collector   string               `json:"collector"`
	SearchAfter []any                `json:"sa,omitempty"`
	Expires     int64                `json:"exp"`
}

// monitorSigner HMAC-SHA256 签名器（镜像 internal/service/cursorSigner 的编码语义）。
type monitorSigner struct{ key []byte }

// newMonitorSigner 构造签名器；key 为空时随机生成（对齐 newCursorSigner）。
func newMonitorSigner(key string) monitorSigner {
	if key == "" {
		key = rand.Text()
	}
	return monitorSigner{key: []byte(key)}
}

// encode 输出 base64url(payload).base64url(hmac)。
func (s monitorSigner) encode(cursor monitorCursor) (string, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(data) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// decode 校验签名/版本/结构/过期；任一失败返回错误（调用方映射 require_full_refresh）。
func (s monitorSigner) decode(token string, now time.Time) (*monitorCursor, error) {
	if len(token) > 64<<10 {
		return nil, errors.New("cursor too large")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, errors.New("invalid cursor")
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid cursor")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid cursor signature")
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(data)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, errors.New("invalid cursor signature")
	}
	var cursor monitorCursor
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil || cursor.Version != 1 || cursor.Scope == "" || cursor.Collector == "" {
		return nil, errors.New("cursor does not match query")
	}
	if !now.Before(time.Unix(cursor.Expires, 0)) {
		return nil, errors.New("cursor expired")
	}
	return &cursor, nil
}
