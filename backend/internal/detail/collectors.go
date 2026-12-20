package detail

import (
	"math"
	"sort"
	"strings"

	"github.com/joblens/tap/internal/collectors"
)

// AggregatableSpec 可聚合 output 的描述（对齐 detail_timeseries.AggregatableOutput）。
type AggregatableSpec struct {
	Collector string
	// Aliases TAP 别名 -> 合成的 summary 字段（cpumem）或连接字段（net）。
	Aliases [][2]string
}

// AggregatableOutputs 可聚合 output 表（scalar_source=timeseries 时启用）。
var AggregatableOutputs = map[string]AggregatableSpec{
	"job_cpu": {Collector: "cpumem", Aliases: [][2]string{{"cpu", "cpuPercent"}}},
	"job_mem": {Collector: "cpumem", Aliases: [][2]string{{"mem", "mem_rss_kb"}}},
	"job_net": {Collector: "net", Aliases: [][2]string{
		{"net_send_rate", "send_rate"}, {"net_recv_rate", "recv_rate"},
	}},
}

// Aggregatable 查询 output 是否可走 ES 端聚合。
func Aggregatable(output string) (AggregatableSpec, bool) {
	spec, ok := AggregatableOutputs[output]
	return spec, ok
}

type collectorGroup struct {
	collector string
	outputs   []string
}

// chartCollectors 按 registry 反查 output 的 collector 归属（顺序对齐 PluginOrder）。
func chartCollectors(outputs map[string]string) []collectorGroup {
	var groups []collectorGroup
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		var selected []string
		for _, out := range def.Outputs {
			if _, ok := outputs[out.Key]; ok {
				selected = append(selected, out.Key)
			}
		}
		if len(selected) > 0 {
			groups = append(groups, collectorGroup{collector: id, outputs: selected})
		}
	}
	return groups
}

// PlanBranches 把 charts 规划为去重后的上游分支序列（对齐 detail_collectors.plan_branches）。
// 分支 key = (collector, from, to)：同采集器同窗口的图合并为一个分支，
// 字段取并集只查询一次，记录按 ChartIDs 扇出到各图。
// 输出顺序按 PluginOrder，同 collector 内按 (fields, from, to, chart_ids) 排序。
func PlanBranches(charts []ChartRequest, since, scalarSource string, lookbackSeconds int) ([]BranchPlan, error) {
	type mergedEntry struct {
		fields   map[string]bool
		chartIDs []string
	}
	merged := map[string]*mergedEntry{}
	var aggregated []BranchPlan
	for _, chart := range charts {
		if scalarSource == "timeseries" {
			plan, err := aggregatedBranch(chart, since, lookbackSeconds)
			if err != nil {
				return nil, err
			}
			if plan != nil {
				aggregated = append(aggregated, *plan)
				continue
			}
		}
		lower, err := Instant(chart.From)
		if err != nil {
			return nil, err
		}
		if since != "" {
			sinceEpoch, err := Instant(since)
			if err != nil {
				return nil, err
			}
			lower = math.Max(lower, sinceEpoch-float64(lookbackSeconds))
		}
		fromTime := isoFormatUTC(lower)
		for _, group := range chartCollectors(chart.Outputs) {
			fields := map[string]bool{}
			for _, output := range group.outputs {
				for _, field := range Fields[output] {
					fields[field] = true
				}
			}
			key := group.collector + "\x1f" + fromTime + "\x1f" + chart.To
			entry := merged[key]
			if entry == nil {
				entry = &mergedEntry{fields: map[string]bool{}}
				merged[key] = entry
			}
			for f := range fields {
				entry.fields[f] = true
			}
			entry.chartIDs = append(entry.chartIDs, chart.ChartID)
		}
	}
	var plans []BranchPlan
	for _, collectorID := range collectors.PluginOrder {
		type sortEntry struct {
			collector string
			fields    []string
			fromTime  string
			toTime    string
			chartIDs  []string
		}
		var entries []sortEntry
		for key, entry := range merged {
			parts := strings.Split(key, "\x1f")
			if parts[0] != collectorID {
				continue
			}
			entries = append(entries, sortEntry{
				collector: collectorID,
				fields:    sortedKeysBool(entry.fields),
				fromTime:  parts[1],
				toTime:    parts[2],
				chartIDs:  entry.chartIDs,
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			if c := compareStringSlices(entries[i].fields, entries[j].fields); c != 0 {
				return c < 0
			}
			if entries[i].fromTime != entries[j].fromTime {
				return entries[i].fromTime < entries[j].fromTime
			}
			if entries[i].toTime != entries[j].toTime {
				return entries[i].toTime < entries[j].toTime
			}
			return compareStringSlices(entries[i].chartIDs, entries[j].chartIDs) < 0
		})
		for _, e := range entries {
			plans = append(plans, BranchPlan{
				BranchID:  e.collector + "@" + e.fromTime + "/" + e.toTime,
				Collector: e.collector,
				Fields:    e.fields,
				FromTime:  e.fromTime,
				ToTime:    e.toTime,
				ChartIDs:  e.chartIDs,
			})
		}
	}
	plans = append(plans, aggregated...)
	return plans, nil
}

// aggregatedBranch 可聚合图（标量、单采集器、非 raw 模式、有桶宽）的聚合分支描述符。
func aggregatedBranch(chart ChartRequest, since string, lookbackSeconds int) (*BranchPlan, error) {
	if chart.Mode == "raw" || chart.BucketWidthMS == nil || *chart.BucketWidthMS <= 0 {
		return nil, nil
	}
	collectorSet := map[string]bool{}
	for output := range chart.Outputs {
		spec, ok := Aggregatable(output)
		if !ok {
			return nil, nil
		}
		collectorSet[spec.Collector] = true
	}
	if len(collectorSet) != 1 {
		return nil, nil
	}
	lower, err := Instant(chart.From)
	if err != nil {
		return nil, err
	}
	if since != "" {
		sinceEpoch, err := Instant(since)
		if err != nil {
			return nil, err
		}
		lower = math.Max(lower, sinceEpoch-float64(lookbackSeconds))
	}
	var collectorID string
	for id := range collectorSet {
		collectorID = id
	}
	outputs := make([]string, 0, len(chart.Outputs))
	for output := range chart.Outputs {
		outputs = append(outputs, output)
	}
	sort.Strings(outputs)
	return &BranchPlan{
		BranchID:          collectorID + "@" + isoFormatUTC(lower) + "/" + chart.To,
		Collector:         collectorID,
		FromTime:          isoFormatUTC(lower),
		ToTime:            chart.To,
		ChartIDs:          []string{chart.ChartID},
		Source:            "timeseries",
		AggregatedOutputs: outputs,
		IntervalMS:        *chart.BucketWidthMS,
	}, nil
}

// SynthesizeAggregated 把聚合点合成为 raw 形态记录（对齐 detail_timeseries._synthesize）。
// 两方向均为 0 的桶按缺失丢弃（空桶近似，真实 0 同样丢弃）。
func SynthesizeAggregated(spec AggregatableSpec, cluster string, records []map[string]any) []*RawPoint {
	type group struct {
		label     string
		timestamp string
		values    map[string]float64
	}
	grouped := map[string]*group{}
	var order []string
	for _, record := range records {
		metric := stringField(record, "metric")
		label := stringField(record, "label")
		timestamp := stringField(record, "timestamp")
		value, ok := pythonNumber(record["value"])
		if timestamp == "" || !ok {
			continue
		}
		key := label + "\x1f" + timestamp
		entry := grouped[key]
		if entry == nil {
			entry = &group{label: label, timestamp: timestamp, values: map[string]float64{}}
			grouped[key] = entry
			order = append(order, key)
		}
		entry.values[metric] = value
	}
	var out []*RawPoint
	for _, key := range order {
		entry := grouped[key]
		if len(entry.values) == 0 {
			continue
		}
		allZero := true
		for _, value := range entry.values {
			if value != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			continue
		}
		var summary map[string]any
		if spec.Collector == "net" {
			connections := map[string]any{}
			for _, pair := range spec.Aliases {
				if value, ok := entry.values[pair[0]]; ok {
					connections[pair[1]] = value
				}
			}
			summary = map[string]any{"connections": []any{connections}}
		} else {
			summary = map[string]any{}
			for _, pair := range spec.Aliases {
				if value, ok := entry.values[pair[0]]; ok {
					summary[pair[1]] = value
				}
			}
		}
		out = append(out, &RawPoint{
			Collector: spec.Collector,
			Time:      entry.timestamp,
			Host:      entry.label,
			Cluster:   cluster,
			Data:      map[string]any{"summary": summary},
		})
	}
	return out
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// pythonNumber 对齐 isinstance(v, (int, float))（bool 亦视为数值）。
func pythonNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func compareStringSlices(a, b []string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}
