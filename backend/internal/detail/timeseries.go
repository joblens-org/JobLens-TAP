package detail

import (
	"context"
	"fmt"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// AggregatedFetcher 聚合分支取数（生产为 service 单查询双 agg，测试可注入 fake）。
type AggregatedFetcher interface {
	FetchAggregated(ctx context.Context, plan BranchPlan, cluster, job string) ([]*RawPoint, error)
}

// ServiceAggregatedFetcher 基于 service.QueryService 的聚合分支取数：
// 单查询双 agg（min+max 同 date_histogram）→ 合成为 raw 形态记录。
type ServiceAggregatedFetcher struct {
	Query *service.QueryService
}

func (f *ServiceAggregatedFetcher) FetchAggregated(ctx context.Context, plan BranchPlan, cluster, job string) ([]*RawPoint, error) {
	if len(plan.AggregatedOutputs) == 0 || plan.IntervalMS <= 0 || cluster == "" || job == "" {
		return nil, newProtocolError("aggregated_plan_incomplete")
	}
	spec, ok := Aggregatable(plan.AggregatedOutputs[0])
	if !ok {
		return nil, newProtocolError("aggregated_plan_incomplete")
	}
	metrics := make([]string, 0, len(spec.Aliases))
	for _, pair := range spec.Aliases {
		metrics = append(metrics, pair[0])
	}
	req := &model.TimeSeriesRequest{
		Cluster:  cluster,
		Job:      job,
		Interval: fmt.Sprintf("%dms", plan.IntervalMS),
		Agg:      "min",
		By:       "host",
		From:     plan.FromTime,
		To:       plan.ToTime,
	}
	points, err := f.Query.ExecuteDualAggTimeSeriesQuery(ctx, cluster, req, metrics)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(points)*2)
	for _, point := range points {
		if point.Min != nil {
			records = append(records, map[string]any{
				"metric": point.Metric, "label": point.Label,
				"timestamp": point.Timestamp, "value": *point.Min,
			})
		}
		if point.Max != nil {
			records = append(records, map[string]any{
				"metric": point.Metric, "label": point.Label,
				"timestamp": point.Timestamp, "value": *point.Max,
			})
		}
	}
	return SynthesizeAggregated(spec, cluster, records), nil
}

func rawPointToRecord(p *RawPoint) model.Record {
	return model.Record{
		Collector: p.Collector,
		Time:      p.Time,
		Host:      p.Host,
		Cluster:   p.Cluster,
		Data:      p.Data,
	}
}
