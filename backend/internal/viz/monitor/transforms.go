// transforms.go timeseries 多 tag 归并与 raw 记录适配。
//
// 移植权威：legacy/backend/tap/router.py 的 _merge_timeseries_responses，
// 以及 tap/transforms.adapt_raw_to_monitor_data（Go 端复用
// internal/detail.AdaptRawToMonitorData，二者为同一实现）。
//
// 路径合并要点（计划 Task 4 第 1 条）：timeseries 路径原先逐 tag 串行发起 TAP
// HTTP，这里改为一次进程内编排 —— 各 tag 并发完成 ES 聚合后，用与
// _merge_timeseries_responses 完全一致的语义归并 records/stats。
package monitor

import (
	"strings"

	"github.com/joblens/tap/internal/model"
)

// timeseriesResult 是单个 tag 的 timeseries 结果（对齐 TAP data.records/stats）。
type timeseriesResult struct {
	Records []map[string]any
	Stats   map[string]map[string]any
}

// mergeTimeseriesResults 对齐 _merge_timeseries_responses：
//   - records 直接按 tag 顺序拼接；
//   - stats 首见 metric 完整保留首个 stat，其后仅对 `global_max*` / `*_max`
//     键取最大值（其余键保持首值）。
func mergeTimeseriesResults(results []timeseriesResult) timeseriesResult {
	mergedRecords := []map[string]any{}
	mergedStats := map[string]map[string]any{}
	for _, result := range results {
		mergedRecords = append(mergedRecords, result.Records...)
		for metric, stat := range result.Stats {
			existing, ok := mergedStats[metric]
			if !ok {
				mergedStats[metric] = copyAnyMap(stat)
				continue
			}
			for key, value := range stat {
				if strings.HasPrefix(key, "global_max") || strings.HasSuffix(key, "_max") {
					existing[key] = maxNumeric(existing[key], value)
				}
			}
		}
	}
	return timeseriesResult{Records: mergedRecords, Stats: mergedStats}
}

// timeseriesResponseToResult 把 Go 时序响应转换为 TAP data 形态
// （records 每条 {metric,label,timestamp,value}；stats 每条 {global_max,global_avg}）。
func timeseriesResponseToResult(resp *model.TimeSeriesResponse) timeseriesResult {
	if resp == nil {
		return timeseriesResult{Records: []map[string]any{}, Stats: map[string]map[string]any{}}
	}
	records := make([]map[string]any, 0, len(resp.Records))
	for _, record := range resp.Records {
		records = append(records, map[string]any{
			"metric":    record.Metric,
			"label":     record.Label,
			"timestamp": record.Timestamp,
			"value":     record.Value,
		})
	}
	stats := map[string]map[string]any{}
	for metric, stat := range resp.Stats {
		if stat == nil {
			continue
		}
		stats[metric] = map[string]any{
			"global_max": stat.GlobalMax,
			"global_avg": stat.GlobalAvg,
		}
	}
	return timeseriesResult{Records: records, Stats: stats}
}

// copyAnyMap 浅拷贝 map（对齐 Python `dict(stat)`）。
func copyAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// maxNumeric 对齐 Python max(a, b)：仅数值可比较，非数值回退 b。
func maxNumeric(a, b any) any {
	fa, okA := toFloatValue(a)
	fb, okB := toFloatValue(b)
	if okA && okB {
		if fa >= fb {
			return fa
		}
		return fb
	}
	return b
}
