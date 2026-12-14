package vizapi

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
)

var errProfileMetricsUnavailable = errors.New("profile metrics unavailable")

type profileMetricAuthorizer interface {
	AuthorizeJob(context.Context, jobs.JobAccessRequest) (*jobs.AuthorizedJobScope, error)
}

// profileMetrics 只读已持久化的作业级指标。调用方已经用实时调度器确定唯一
// 运行中的 schedd；这里再用属主授权取得该 tag 的生命周期，不能用多 tag 的包络。
func profileMetrics(ctx context.Context, deps ProfileStreamDeps, user, cluster, jobID, schedd string, groups []string, seconds int, attemptStart time.Time) (map[string]any, error) {
	if user == "" || cluster == "" || !captureNativeID.MatchString(jobID) || schedd == "" {
		return nil, jobs.ErrJobNotVisible
	}
	if seconds < 1 || seconds > 86400 {
		return nil, jobs.ErrInvalidJobWindow
	}
	authorizer, ok := deps.Jobs.(profileMetricAuthorizer)
	if !ok || deps.ESManager == nil || deps.Config == nil || deps.Config.Registry == nil {
		return nil, errProfileMetricsUnavailable
	}
	scope, err := authorizer.AuthorizeJob(ctx, jobs.JobAccessRequest{
		ClusterName: cluster, Username: user, JobID: jobID, Groups: groups, LiveOnly: true,
	})
	if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
		return nil, jobs.ErrJobNotVisible
	}
	if err != nil || scope == nil {
		return nil, errProfileMetricsUnavailable
	}
	bounds, ok := scope.TagBounds()[schedd]
	if !ok || scope.Historical() || scope.JobID() != jobID || scope.Username() != user ||
		scope.ResolvedCluster().Type != "condor" || bounds.SubmittedAt.IsZero() || bounds.VerifiedUntil.IsZero() {
		return nil, jobs.ErrJobNotVisible
	}
	to := bounds.VerifiedUntil.UTC()
	from := to.Add(-time.Duration(seconds) * time.Second)
	if bounds.SubmittedAt.After(from) {
		from = bounds.SubmittedAt.UTC()
	}
	// 同号重排不改变提交时间；旧尝试的 ES 样本不能充当当前运行的背景。
	if attemptStart.After(from) {
		from = attemptStart.UTC()
	}
	if from.After(to) {
		return nil, jobs.ErrInvalidJobWindow
	}

	client, meta, err := deps.ESManager.GetClientForCluster(scope.ClusterName())
	if err != nil || client == nil || meta == nil || meta.Name != scope.ClusterName() {
		return nil, errProfileMetricsUnavailable
	}
	lower, upper := from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)
	// 通用 ClusterTagFilter 兼容空 tag，这里要求严格匹配。只取数值聚合，不取命中文档。
	filters := []any{
		service.ClusterNameFilterClause(meta.Name), service.NativeJobIDFilterClause(jobID),
		map[string]any{"term": map[string]any{"job_info.clusterTag.keyword": schedd}},
		map[string]any{"term": map[string]any{"job_info.sub_attr.owner.keyword": user}},
		map[string]any{"range": map[string]any{"@timestamp": map[string]any{"gte": lower, "lte": upper}}},
	}
	index := service.NewIndexService(deps.Config, deps.Cluster)
	metrics := make(map[string]any)
	populated := 0
	for _, family := range []struct {
		collector string
		fields    map[string]string
	}{
		{"cpumem", map[string]string{"cpu_percent": "cpu", "rss_bytes": "mem"}},
		{"new_io_usage", map[string]string{"io_read_bytes_per_second": "io_read_speed", "io_write_bytes_per_second": "io_write_speed"}},
	} {
		indices, err := index.ResolveIndices(family.collector, from, to, nil)
		if err != nil {
			return nil, errProfileMetricsUnavailable
		}
		aggs := make(map[string]any)
		for name, alias := range family.fields {
			field, ok := deps.Config.Registry.GetESField(alias)
			if !ok {
				return nil, errProfileMetricsUnavailable
			}
			aggs[name] = map[string]any{"stats": map[string]any{"field": field}}
		}
		query := map[string]any{"size": 0, "timeout": "5s", "query": map[string]any{"bool": map[string]any{"filter": filters}}, "aggs": aggs}
		// 传入响应上限也让 ES 读路径拒绝超时或分片失败的部分响应。
		result, err := client.Search(ctx, indices, query, "", 64<<10)
		if err != nil || result == nil {
			return nil, errProfileMetricsUnavailable
		}
		for name := range family.fields {
			stats, _ := result.Aggregations[name].(map[string]any)
			count, ok := stats["count"].(float64)
			if !ok || count < 0 || count != math.Trunc(count) || count > float64(result.Total) {
				return nil, errProfileMetricsUnavailable
			}
			values := map[string]any{"samples": int64(count)}
			metrics[name] = values
			if count == 0 {
				continue
			}
			avg, hasAvg := stats["avg"].(float64)
			peak, hasPeak := stats["max"].(float64)
			if !hasAvg || !hasPeak || avg < 0 || peak < 0 {
				return nil, errProfileMetricsUnavailable
			}
			if name == "rss_bytes" {
				avg *= 1024
				peak *= 1024
			}
			if math.IsInf(avg, 0) || math.IsInf(peak, 0) {
				return nil, errProfileMetricsUnavailable
			}
			values["avg"], values["max"] = avg, peak
			populated++
		}
	}
	status := "ok"
	if populated == 0 {
		status = "no_data"
	} else if populated < len(metrics) {
		status = "partial"
	}
	return map[string]any{"status": status, "from": lower, "to": upper, "metrics": metrics}, nil
}
