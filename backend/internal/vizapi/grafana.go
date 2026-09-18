// grafana.go Grafana SimpleJSON 适配层（Phase 3 Task 10.2，可选，独立开关，默认关）。
//
// 背景与契约：
//   - 权威：docs/superpowers/plans/2026-09-18-joblens-go-merge.md §3.1
//     （Grafana SimpleJSON/Infinity 接入 TAP：把 /data/timeseries 映射为
//     {target, datapoints:[[value, ts], ...]}；仅暴露注册表可聚合指标；
//     不改动 TAP 原始端点）。注意：docs/contracts/tap-data-plane.md 中并无
//     §3.1，该节号来自上游方案文档；本文件以方案 §3.1 + TAP 数据面 §4 的
//     「可聚合别名」集合（声明 summary_agg 的 alias）为准。
//
// 三个端点（挂根组，前缀 /grafana，与 TAP /data 组、前端 /api/v2 组隔离）：
//
//	GET  /grafana/        连通性自检，返回最小 JSON
//	POST /grafana/query   SimpleJSON 查询：复用 /data/timeseries 同一 service 查询路径
//	POST /grafana/search  返回注册中心可聚合指标别名（声明 summary_agg）
//
// 开关：JOBLENS_GRAFANA_ENABLED 默认关；仅 "1"/"true"/"yes"（strip+lower）
// 视为开启（对齐 internal/config 的 legacyBool 词表）。关闭时
// RegisterGrafanaRoutes 不注册任何路由，TAP/前端面完全不受影响。
//
// 红线：本适配层不注册、不覆盖、不修改任何 TAP 端点（/data/*、/schema、
// /health、/ready），也不加入 TAP 路由组；它只是一个可选的、旁路只读视图。
package vizapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// 适配层常量。
const (
	grafanaDefaultInterval = "1m"  // range/interval 缺省时的回退间隔（对齐 TAP_DEFAULT_INTERVAL 语义）
	grafanaMaxGridPoints   = 10000 // 空桶补齐生成的数据点上限，防止超大 range 拖垮进程
)

// GrafanaDeps Grafana 适配路由依赖（T11 装配用）。
//
// 挂载位置选择：根组（rg = r.Group("")），即路径为 /grafana/*。
// 理由：这是独立的第三方特性开关，既不属于 TAP 数据面 /data 组，也不属于
// 前端 /api/v2 组；挂根组可保持路径与方案 §3.1 完全一致，且便于前置网关
// 单独放行/屏蔽，不会触碰 TAP 路由注册块。
type GrafanaDeps struct {
	Config *config.Config
	// Query 是 TAP 时序查询服务；nil 且 Querier 也为 nil 时查询端点返回 500。
	Query *service.QueryService
	// Querier 是查询路径接缝（测试可注入 fake）；nil 时由 Query 构造默认实现。
	Querier GrafanaSeriesQuerier
}

// GrafanaSeriesQuerier 抽象「一次时序查询」，默认实现复用 /data/timeseries
// 的同一 service 查询路径（不自行访问 ES）。测试通过该接缝注入确定性结果。
type GrafanaSeriesQuerier interface {
	// QuerySeries 执行一次单集群多指标时序查询。
	QuerySeries(ctx context.Context, req *model.TimeSeriesRequest) (*model.TimeSeriesResponse, error)
}

// RegisterGrafanaRoutes 注册 Grafana SimpleJSON 路由（调用方挂到根组）。
//
// 自门控：JOBLENS_GRAFANA_ENABLED 未开启时直接返回，不注册任何路由
// （T11 可无条件调用，无需自行判断开关）。开启时才注册 3 条只读路由。
func RegisterGrafanaRoutes(rg *gin.RouterGroup, deps GrafanaDeps) {
	if !GrafanaEnabled() {
		return
	}
	newGrafanaHandler(deps).register(rg)
}

// GrafanaEnabled 读取开关 JOBLENS_GRAFANA_ENABLED（默认关）。
// 词表对齐 internal/config/legacyBool：strip + lower 后属于 {"1","true","yes"}
// 为 true，其余（含空、0、false、no、非法词）一律 false，不报错。
func GrafanaEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("JOBLENS_GRAFANA_ENABLED"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// grafanaTimeRange SimpleJSON range（Grafana 传 RFC3339 绝对时间）。
type grafanaTimeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// grafanaQueryTarget SimpleJSON target（target 即指标别名；cluster/job 为本
// 适配层对 target 的扩展字段，缺省时回落到请求顶层同名字段）。
type grafanaQueryTarget struct {
	Target   string `json:"target"`
	Cluster  string `json:"cluster,omitempty"`
	Job      string `json:"job,omitempty"`
	Interval string `json:"interval,omitempty"`
}

// grafanaQueryRequest SimpleJSON 查询请求（仅取本适配层需要的字段）。
type grafanaQueryRequest struct {
	Range    grafanaTimeRange     `json:"range"`
	Interval string               `json:"interval"`
	Targets  []grafanaQueryTarget `json:"targets"`
	Cluster  string               `json:"cluster"`
	Job      string               `json:"job"`
}

// grafanaSeries 单个 target 的 SimpleJSON 响应序列。
// Datapoints 为 [value, timestamp_ms]：value 为 float64 或缺失桶的 null。
type grafanaSeries struct {
	Target     string   `json:"target"`
	Datapoints [][2]any `json:"datapoints"`
}

// grafanaHandler 持有适配层依赖与查询接缝。
type grafanaHandler struct {
	deps    GrafanaDeps
	querier GrafanaSeriesQuerier
}

// newGrafanaHandler 构造 handler：缺省查询接缝由 deps.Query 装配。
func newGrafanaHandler(deps GrafanaDeps) *grafanaHandler {
	querier := deps.Querier
	if querier == nil && deps.Query != nil {
		querier = grafanaServiceQuerier{q: deps.Query}
	}
	return &grafanaHandler{deps: deps, querier: querier}
}

// register 注册 3 条 /grafana 路由（只读，不改动 TAP/前端面）。
func (h *grafanaHandler) register(rg *gin.RouterGroup) {
	rg.GET("/grafana/", h.connectivity)
	rg.POST("/grafana/query", h.query)
	rg.POST("/grafana/search", h.search)
}

// connectivity GET /grafana/：SimpleJSON 连通性自检，返回最小 JSON。
func (h *grafanaHandler) connectivity(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"service": "joblens-tap",
		"adapter": "grafana-simplejson",
	})
}

// query POST /grafana/query：SimpleJSON 查询。
//
// 语义：每个 target 映射为一次 /data/timeseries 等价查询（同一 service 路径），
// 仅允许注册中心声明 summary_agg 的可聚合别名；非可聚合/未知 target 返回
// 明确的 400 错误（而非静默空数据，契约 §4 字段承诺范围）。
func (h *grafanaHandler) query(c *gin.Context) {
	var req grafanaQueryRequest
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil {
		writeGrafanaError(c, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if len(req.Targets) == 0 {
		writeGrafanaError(c, http.StatusBadRequest, "targets is required")
		return
	}

	aggregatable := h.aggregatableMetrics()
	series := make([]grafanaSeries, 0, len(req.Targets))
	for _, target := range req.Targets {
		metric := strings.TrimSpace(target.Target)
		if metric == "" {
			writeGrafanaError(c, http.StatusBadRequest, "target is required")
			return
		}
		if _, ok := aggregatable[metric]; !ok {
			writeGrafanaError(c, http.StatusBadRequest,
				"metric "+metric+" is not aggregatable; use /grafana/search for the supported set")
			return
		}

		cluster := firstNonEmpty(target.Cluster, req.Cluster)
		job := firstNonEmpty(target.Job, req.Job)
		if cluster == "" || job == "" {
			writeGrafanaError(c, http.StatusBadRequest,
				"cluster and job are required (top-level or per-target)")
			return
		}
		interval := firstNonEmpty(target.Interval, req.Interval, h.defaultInterval())

		tsReq := &model.TimeSeriesRequest{
			Cluster:  cluster,
			Job:      job,
			Metric:   metric,
			Interval: interval,
			From:     req.Range.From,
			To:       req.Range.To,
			Agg:      "avg",
		}

		if h.querier == nil {
			writeGrafanaError(c, http.StatusInternalServerError, "timeseries query path unavailable")
			return
		}
		resp, err := h.querier.QuerySeries(c.Request.Context(), tsReq)
		if err != nil {
			writeGrafanaQueryError(c, err)
			return
		}
		series = append(series, h.buildSeries(metric, resp))
	}
	c.JSON(http.StatusOK, series)
}

// search POST /grafana/search：返回可聚合指标别名列表（声明 summary_agg）。
func (h *grafanaHandler) search(c *gin.Context) {
	aliases := h.registrySummaryAliases()
	if aliases == nil {
		writeGrafanaError(c, http.StatusInternalServerError, "collector registry unavailable")
		return
	}
	names := make([]string, 0, len(aliases))
	for _, fa := range aliases {
		names = append(names, fa.Alias)
	}
	c.JSON(http.StatusOK, names)
}

// aggregatableMetrics 构造可聚合别名集合（声明 summary_agg 的 alias）。
func (h *grafanaHandler) aggregatableMetrics() map[string]struct{} {
	aliases := h.registrySummaryAliases()
	set := make(map[string]struct{}, len(aliases))
	for _, fa := range aliases {
		set[fa.Alias] = struct{}{}
	}
	return set
}

// registrySummaryAliases 读取注册中心的可聚合别名；注册中心缺失时返回 nil
// （调用方据此区分「空集合」与「注册中心不可用」）。
func (h *grafanaHandler) registrySummaryAliases() []model.FieldAlias {
	if h.deps.Config == nil || h.deps.Config.Registry == nil {
		return nil
	}
	return h.deps.Config.Registry.SummaryAliases()
}

// defaultInterval range/interval 均缺省时的回退间隔。
func (h *grafanaHandler) defaultInterval() string {
	if h.deps.Config != nil && strings.TrimSpace(h.deps.Config.DefaultInterval) != "" {
		return strings.TrimSpace(h.deps.Config.DefaultInterval)
	}
	return grafanaDefaultInterval
}

// buildSeries 把一次时序查询结果映射为 SimpleJSON 序列：
// datapoints = [[value, ts_ms], ...]，按时间升序，缺失桶补 null。
func (h *grafanaHandler) buildSeries(metric string, resp *model.TimeSeriesResponse) grafanaSeries {
	series := grafanaSeries{Target: metric, Datapoints: [][2]any{}}
	if resp == nil {
		return series
	}

	// 1) 归集已有数据点：timestamp_ms → value（仅取本次 metric）。
	values := make(map[int64]float64, len(resp.Records))
	for _, rec := range resp.Records {
		if rec.Metric != metric {
			continue
		}
		ms, err := parseGrafanaTimestamp(rec.Timestamp)
		if err != nil {
			continue
		}
		values[ms] = rec.Value
	}

	// 2) 依据 timerange + interval 生成期望桶网格，缺失桶补 null。
	grid := grafanaBucketGrid(resp.TimeRange, resp.Interval, h.intervalParser())
	if len(grid) == 0 {
		// 无有效网格时退化为「仅已有数据点」，按时间升序。
		msList := make([]int64, 0, len(values))
		for ms := range values {
			msList = append(msList, ms)
		}
		sortInt64(msList)
		for _, ms := range msList {
			series.Datapoints = append(series.Datapoints, [2]any{values[ms], ms})
		}
		return series
	}

	for _, ms := range grid {
		if value, ok := values[ms]; ok {
			series.Datapoints = append(series.Datapoints, [2]any{value, ms})
		} else {
			series.Datapoints = append(series.Datapoints, [2]any{nil, ms})
		}
	}
	return series
}

// intervalParser 返回区间解析函数；优先复用 service.ParserService（与
// /data/timeseries 同一解析语义），不可用时返回 nil。
func (h *grafanaHandler) intervalParser() func(string) (time.Duration, error) {
	if h.deps.Query == nil {
		return nil
	}
	return h.deps.Query.ParserService().ParseInterval
}

// grafanaBucketGrid 生成期望桶时间戳（毫秒、升序）。
// 起始桶对齐到 interval 边界（对齐 ES date_histogram fixed_interval 语义），
// 直到不超过 to。解析失败或超出上限时返回 nil（调用方退化为已有数据点）。
func grafanaBucketGrid(tr *model.TimeRange, interval string, parseInterval func(string) (time.Duration, error)) []int64 {
	if tr == nil || tr.From == "" || tr.To == "" || parseInterval == nil {
		return nil
	}
	step, err := parseInterval(interval)
	if err != nil || step <= 0 {
		return nil
	}
	from, err := time.Parse(time.RFC3339, tr.From)
	if err != nil {
		return nil
	}
	to, err := time.Parse(time.RFC3339, tr.To)
	if err != nil {
		return nil
	}
	start := from.Truncate(step)
	grid := make([]int64, 0, 64)
	for ts := start; !ts.After(to); ts = ts.Add(step) {
		if len(grid) >= grafanaMaxGridPoints {
			return nil
		}
		grid = append(grid, ts.UnixMilli())
	}
	return grid
}

// parseGrafanaTimestamp 解析 ES date_histogram 的 key_as_string（RFC3339 系列）。
func parseGrafanaTimestamp(value string) (int64, error) {
	if value == "" {
		return 0, errors.New("empty timestamp")
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UnixMilli(), nil
		}
	}
	return 0, errors.New("invalid timestamp: " + value)
}

// sortInt64 原地升序排序（小规模，避免引入额外依赖）。
func sortInt64(v []int64) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// firstNonEmpty 返回首个去空白后非空的值。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// writeGrafanaError 写 SimpleJSON 错误体 {"error": "..."}（带 HTTP 状态码）。
func writeGrafanaError(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"error": message})
}

// writeGrafanaQueryError 映射查询错误：service.QueryError 透传其状态码，
// 其余（网络/ES 失败）统一 502，保证 Grafana 侧看到明确错误而非空数据。
func writeGrafanaQueryError(c *gin.Context, err error) {
	var qe *service.QueryError
	if errors.As(err, &qe) {
		writeGrafanaError(c, qe.Status, qe.Msg)
		return
	}
	writeGrafanaError(c, http.StatusBadGateway, "timeseries query failed: "+err.Error())
}

// grafanaServiceQuerier 是 GrafanaSeriesQuerier 的生产实现：
// 逐字复用 internal/handler.TimeSeriesHandler.Query 的同一 service 路径
// （集群解析 → 单集群约束 → metric 解析 → ExecuteMultiMetricTimeSeriesQuery），
// 不重新实现任何 ES 访问。
type grafanaServiceQuerier struct {
	q *service.QueryService
}

// QuerySeries 执行一次单集群时序查询，校验失败回 400 类查询错误。
func (g grafanaServiceQuerier) QuerySeries(ctx context.Context, req *model.TimeSeriesRequest) (*model.TimeSeriesResponse, error) {
	if g.q == nil {
		return nil, errors.New("query service unavailable")
	}
	clusterIDs, err := g.q.IndexService().ParseClusterParam(req.Cluster)
	if err != nil {
		return nil, service.NewQueryError(service.StatusBadRequest, service.ErrKindInvalidRequest,
			"invalid cluster parameter: %v", err)
	}
	if len(clusterIDs) == 0 {
		return nil, service.NewQueryError(service.StatusBadRequest, service.ErrKindInvalidRequest,
			"invalid cluster parameter")
	}
	if len(clusterIDs) > 1 {
		return nil, service.NewQueryError(service.StatusBadRequest, service.ErrKindInvalidRequest,
			"timeseries query only supports single cluster, please specify one cluster")
	}
	metrics := g.q.ParseMetrics(req.Metric)
	if len(metrics) == 0 {
		return nil, service.NewQueryError(service.StatusBadRequest, service.ErrKindInvalidRequest,
			"metric parameter is required")
	}
	if req.To == "" {
		req.To = "now"
	}
	if req.Agg == "" {
		req.Agg = "avg"
	}
	return g.q.ExecuteMultiMetricTimeSeriesQuery(ctx, clusterIDs[0], req, metrics)
}
