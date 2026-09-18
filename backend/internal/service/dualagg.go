package service

import (
	"context"
	"fmt"
	"time"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
)

// DualAggPoint 双 agg 聚合点：同一 date_histogram 桶的 min/max 两方向
// （detail 聚合分支单查询双 agg 的输出单元）。
type DualAggPoint struct {
	Metric    string
	Label     string
	Timestamp string
	Min       *float64
	Max       *float64
}

// BuildDualAggTimeSeriesQuery 单查询双 agg：同一 date_histogram 下每个 metric
// 同时挂 min 与 max 两个子聚合（替代两次单 agg 查询）。
func (s *QueryService) BuildDualAggTimeSeriesQuery(req *model.TimeSeriesRequest, from, to time.Time, metrics []string, collector, clusterName, clusterTag string, jobFilters []map[string]any) map[string]any {
	filters := []map[string]any{
		{"term": map[string]any{"job_info.cluster_name.keyword": clusterName}},
		{"range": map[string]any{"@timestamp": map[string]any{
			"gte": from.Format(time.RFC3339),
			"lte": to.Format(time.RFC3339),
		}}},
	}
	if clusterTag != "" {
		filters = append(filters, map[string]any{
			"term": map[string]any{"job_info.clusterTag.keyword": clusterTag},
		})
	}
	filters = append(filters, jobFilters...)

	dateHistAgg := map[string]any{
		"field":          "@timestamp",
		"fixed_interval": req.Interval,
		"min_doc_count":  0,
		"extended_bounds": map[string]any{
			"min": from.Format(time.RFC3339),
			"max": to.Format(time.RFC3339),
		},
	}
	metricAggs := map[string]any{}
	for _, metric := range metrics {
		esField, ok := s.cfg.Registry.GetESField(metric)
		if !ok {
			esField = metric
		}
		metricAggs["min_"+metric] = s.buildMetricAggWithNested(metric, "min", esField)
		metricAggs["max_"+metric] = s.buildMetricAggWithNested(metric, "max", esField)
	}
	var aggregations map[string]any
	if req.By != "" {
		aggregations = map[string]any{
			"group_by_" + req.By: map[string]any{
				"terms": map[string]any{
					"field": getGroupByField(req.By),
					"size":  groupByTermsSize,
				},
				"aggs": map[string]any{
					"timeseries": map[string]any{
						"date_histogram": dateHistAgg,
						"aggs":           metricAggs,
					},
				},
			},
		}
	} else {
		aggregations = map[string]any{
			"timeseries": map[string]any{
				"date_histogram": dateHistAgg,
				"aggs":           metricAggs,
			},
		}
	}
	return map[string]any{
		"query": map[string]any{"bool": map[string]any{"filter": filters}},
		"size":  0,
		"aggs":  aggregations,
	}
}

// ExecuteDualAggTimeSeriesQuery 执行单查询双 agg 并解析为聚合点（按 collector 分组，
// 每 collector 恰好一次 _search）。
func (s *QueryService) ExecuteDualAggTimeSeriesQuery(ctx context.Context, clusterName string, req *model.TimeSeriesRequest, metrics []string) ([]DualAggPoint, error) {
	cn, ct := config.ParseClusterFilter(req.Cluster)
	esClient, clusterInfo, err := s.esManager.GetClientForCluster(cn)
	if err != nil {
		return nil, err
	}
	if ct == "" && len(clusterInfo.Tags) == 1 {
		ct = clusterInfo.Tags[0]
	}
	cn = clusterInfo.Name

	jobFilters, err := s.parserSvc.BuildJobFilter(req.Job)
	if err != nil {
		return nil, fmt.Errorf("invalid job id: %w", err)
	}
	from, err := s.parserSvc.ParseTime(req.From)
	if err != nil {
		return nil, fmt.Errorf("parse from time: %w", err)
	}
	to, err := s.parserSvc.ParseTime(req.To)
	if err != nil {
		return nil, fmt.Errorf("parse to time: %w", err)
	}
	routing := ""
	if ct != "" {
		routing = ct
	}
	var points []DualAggPoint
	for collector, collectorMetrics := range GroupMetricsByCollector(metrics, s.cfg.Registry) {
		query := s.BuildDualAggTimeSeriesQuery(req, from, to, collectorMetrics, collector, cn, ct, jobFilters)
		indices, err := s.indexSvc.ResolveIndices(collector, from, to, s.cfg.DefaultCollectors)
		if err != nil {
			return nil, fmt.Errorf("resolve indices: %w", err)
		}
		qctx, cancel := s.queryCtx(ctx)
		result, err := esClient.Search(qctx, indices, query, routing)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("execute search: %w", err)
		}
		points = append(points, ParseDualAggPoints(result.Aggregations, collectorMetrics, req.By)...)
	}
	return points, nil
}

// ParseDualAggPoints 解析双 agg 响应为聚合点（by=host 时按 terms 桶展开）。
func ParseDualAggPoints(aggs map[string]any, metrics []string, by string) []DualAggPoint {
	var out []DualAggPoint
	if by != "" {
		group, _ := aggs["group_by_"+by].(map[string]any)
		buckets, _ := group["buckets"].([]any)
		for _, raw := range buckets {
			bucket, _ := raw.(map[string]any)
			label, _ := bucket["key"].(string)
			if ts, ok := bucket["timeseries"].(map[string]any); ok {
				out = append(out, collectDualBuckets(ts, metrics, label)...)
			}
		}
		return out
	}
	if ts, ok := aggs["timeseries"].(map[string]any); ok {
		out = append(out, collectDualBuckets(ts, metrics, "")...)
	}
	return out
}

func collectDualBuckets(timeseries map[string]any, metrics []string, label string) []DualAggPoint {
	buckets, _ := timeseries["buckets"].([]any)
	var out []DualAggPoint
	for _, raw := range buckets {
		bucket, _ := raw.(map[string]any)
		timestamp, _ := bucket["key_as_string"].(string)
		if timestamp == "" {
			if ms, ok := bucket["key"].(float64); ok {
				timestamp = time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339Nano)
			}
		}
		for _, metric := range metrics {
			point := DualAggPoint{Metric: metric, Label: label, Timestamp: timestamp}
			if value, ok := dualAggValue(bucket["min_"+metric]); ok {
				point.Min = &value
			}
			if value, ok := dualAggValue(bucket["max_"+metric]); ok {
				point.Max = &value
			}
			out = append(out, point)
		}
	}
	return out
}

// dualAggValue 兼容非 nested（{"value": x}）与 nested（{"metric": {"value": x}}）两种形态。
func dualAggValue(raw any) (float64, bool) {
	dict, ok := raw.(map[string]any)
	if !ok {
		return 0, false
	}
	if value, ok := dict["value"].(float64); ok {
		return value, true
	}
	if metric, ok := dict["metric"].(map[string]any); ok {
		if value, ok := metric["value"].(float64); ok {
			return value, true
		}
	}
	return 0, false
}
