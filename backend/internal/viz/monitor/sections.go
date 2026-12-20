// sections.go 监控数据 section 派生与变换。
//
// 移植权威：legacy/backend/tap/transforms.py 的 section 相关纯函数
// （_valid_sections / _section_to_collector / _extract_section_from_raw /
// build_sectioned_from_raw / _build_section_from_timeseries /
// adapt_timeseries_to_sectioned_data / get_section_metrics）。
//
// 采集器定义复用 internal/collectors.Registry（与 Python COLLECTOR_REGISTRY 同构）。
// 偏差记录：internal/collectors 在 T4 的红线内不可改动，其 CollectorDef 未携带
// Python 的 metric 字段，故各 section 的 timeseries metric 串以本地表
// sectionMetricTable 维护（新增采集器时需同步此表；已在包文档标注漂移风险）。
package monitor

import (
	"strconv"
	"strings"

	"github.com/joblens/tap/internal/collectors"
)

// sectionMetricTable section -> TAP timeseries metric 串（对齐 Python 各插件类的
// `metric` 属性；见 legacy/backend/collectors/{cpumem,net,new_io_usage,fsmetadata,gpu}.py）。
var sectionMetricTable = map[string]string{
	"resources":  "cpu,mem",
	"network":    "net",
	"gpu":        "gpu",
	"fileio":     "io_read_speed,io_write_speed",
	"fsmetadata": "fsmeta_ops_rate",
}

// validSectionsSet 返回全部合法 section（对齐 registry.valid_sections）。
func validSectionsSet() map[string]bool {
	out := map[string]bool{}
	for _, id := range collectors.PluginOrder {
		if def, ok := collectors.Registry[id]; ok {
			out[def.Section] = true
		}
	}
	return out
}

// sectionToCollector 返回首个命中该 section 的采集器定义（对齐 registry.by_section
// 的 `reversed(_plugins.values())` 取首命中；Go 端按注册逆序保证与 Python 同序）。
func sectionToCollector(section string) (collectors.CollectorDef, bool) {
	for i := len(collectors.PluginOrder) - 1; i >= 0; i-- {
		def, ok := collectors.Registry[collectors.PluginOrder[i]]
		if ok && def.Section == section {
			return def, true
		}
	}
	return collectors.CollectorDef{}, false
}

// sectionOutputKeys 返回该 section 下全部 output key（对齐 registry.section_output_keys，
// 遍历全部插件、按注册顺序拼接）。
func sectionOutputKeys(section string) []string {
	var keys []string
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok || def.Section != section {
			continue
		}
		for _, out := range def.Outputs {
			keys = append(keys, out.Key)
		}
	}
	return keys
}

// sectionMetrics 对齐 transforms.get_section_metrics：把 section 列表映射为逗号分隔
// 的 metric 串，未知 section 跳过。
func sectionMetrics(sections []string) string {
	var metrics []string
	for _, section := range sections {
		if metric := sectionMetricTable[section]; metric != "" {
			metrics = append(metrics, metric)
		}
	}
	return strings.Join(metrics, ",")
}

// extractSectionFromRaw 从 raw monitor data 提取单 section 的字段子集
// （对齐 transforms._extract_section_from_raw）。无字段时返回 nil。
func extractSectionFromRaw(rawMonitor map[string]any, section string) map[string]any {
	result := map[string]any{}
	for _, key := range sectionOutputKeys(section) {
		if value, ok := rawMonitor[key]; ok {
			result[key] = value
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// buildSectionedFromRaw 对齐 transforms.build_sectioned_from_raw：
// 「只增不删」——保留全部旧顶层字段，合法 section 命中时追加 sections 子对象。
func buildSectionedFromRaw(rawMonitor map[string]any, sections []string) map[string]any {
	valid := validSectionsSet()
	sectioned := map[string]any{}
	for _, section := range sections {
		if !valid[section] {
			continue
		}
		if data := extractSectionFromRaw(rawMonitor, section); data != nil {
			sectioned[section] = data
		}
	}
	result := make(map[string]any, len(rawMonitor)+1)
	for key, value := range rawMonitor {
		result[key] = value
	}
	if len(sectioned) > 0 {
		result["sections"] = sectioned
	}
	return result
}

// extractTimeseriesMetric 提取指定 metric 的全部 timeseries 记录
// （对齐 transforms._extract_timeseries_metric）。
func extractTimeseriesMetric(records []map[string]any, metricName string) []map[string]any {
	var out []map[string]any
	for _, record := range records {
		if name, _ := record["metric"].(string); name == metricName {
			out = append(out, record)
		}
	}
	return out
}

// hasKey 判断记录是否含指定键（对齐 Python 的 `"k" in r`，值可为 null）。
func hasKey(record map[string]any, key string) bool {
	_, ok := record[key]
	return ok
}

// truthy 对齐 Python 真值判定（用于 label.get / timestamp 存在性判断）。
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case float64:
		return v != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	}
	return true
}

// toFloatValue 对齐 Python 的数值乘法消费：仅接受 int/float（bool 除外）。
func toFloatValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float32:
		return float64(v), true
	}
	return 0, false
}

// buildSectionFromTimeseries 对齐 transforms._build_section_from_timeseries：
// 由 timeseries records 构建单 section 结构，无数据返回 nil。
func buildSectionFromTimeseries(records []map[string]any, section, _ string) map[string]any {
	if _, ok := sectionToCollector(section); !ok {
		return nil
	}
	metric := sectionMetricTable[section]

	switch section {
	case "resources":
		names := splitMetric(metric)
		if len(names) < 2 {
			return nil
		}
		cpuRecords := extractTimeseriesMetric(records, names[0])
		memRecords := extractTimeseriesMetric(records, names[1])

		cpuTimestamps := collectField(cpuRecords, "timestamp")
		cpuValues := collectField(cpuRecords, "value")
		cpuHosts := uniqueLabels(cpuRecords)

		memTimestamps := collectField(memRecords, "timestamp")
		memValues := make([]any, 0, len(memRecords))
		for _, record := range memRecords {
			if !hasKey(record, "value") {
				continue
			}
			value := record["value"]
			if value == nil {
				memValues = append(memValues, nil)
				continue
			}
			if f, ok := toFloatValue(value); ok {
				memValues = append(memValues, f*1024)
			} else {
				memValues = append(memValues, value)
			}
		}

		if len(cpuTimestamps) == 0 && len(memTimestamps) == 0 {
			return nil
		}
		return map[string]any{
			"job_cpu": map[string]any{
				"timestamp": cpuTimestamps,
				"value":     cpuValues,
				"hostname":  cpuHosts,
				"jobinfo":   []any{},
			},
			"job_mem": map[string]any{
				"timestamp": memTimestamps,
				"value":     memValues,
			},
		}

	case "fileio":
		names := splitMetric(metric)
		if len(names) < 2 {
			return nil
		}
		readRecords := extractTimeseriesMetric(records, names[0])
		writeRecords := extractTimeseriesMetric(records, names[1])
		ioTimestamps := collectField(readRecords, "timestamp")
		readValues := collectField(readRecords, "value")
		writeValues := collectField(writeRecords, "value")

		if len(ioTimestamps) == 0 && len(readValues) == 0 && len(writeValues) == 0 {
			return nil
		}
		return map[string]any{
			"job_io": map[string]any{
				"timestamp": ioTimestamps,
				"value": map[string]any{
					"read_speed":  readValues,
					"write_speed": writeValues,
					"paths":       []any{},
					"fileIO":      map[string]any{},
					"fileMeta":    map[string]any{},
					"processes":   map[string]any{},
				},
			},
		}

	case "fsmetadata":
		fsmetaRecords := extractTimeseriesMetric(records, metric)
		timestamps := collectField(fsmetaRecords, "timestamp")
		values := collectField(fsmetaRecords, "value")
		if len(timestamps) == 0 && len(values) == 0 {
			return nil
		}
		return map[string]any{
			"job_fsmeta": map[string]any{
				"timestamp": timestamps,
				"value": map[string]any{
					"ops_rate":     values,
					"ops_total":    []any{},
					"ops":          map[string]any{},
					"latency_hist": map[string]any{},
					"processes":    map[string]any{},
				},
			},
		}

	case "network":
		netRecords := extractTimeseriesMetric(records, metric)
		netTimestamps := []any{}
		netSend := []any{}
		netRecv := []any{}
		for _, record := range netRecords {
			if ts := record["timestamp"]; truthy(ts) {
				netTimestamps = append(netTimestamps, ts)
			}
			switch value := record["value"].(type) {
			case map[string]any:
				netSend = append(netSend, mapFloatOrZero(value, "send_rate"))
				netRecv = append(netRecv, mapFloatOrZero(value, "recv_rate"))
			default:
				if f, ok := toFloatValue(value); ok {
					label, _ := record["label"].(string)
					lower := strings.ToLower(label)
					if strings.Contains(lower, "send") {
						netSend = append(netSend, f)
					} else if strings.Contains(lower, "recv") {
						netRecv = append(netRecv, f)
					}
				}
			}
		}
		if len(netTimestamps) == 0 && len(netSend) == 0 && len(netRecv) == 0 {
			return nil
		}
		return map[string]any{
			"job_net": map[string]any{
				"timestamp": netTimestamps,
				"value": map[string]any{
					"send_rate": netSend,
					"recv_rate": netRecv,
				},
			},
		}

	case "gpu":
		var gpuRecords []map[string]any
		for _, record := range records {
			name, _ := record["metric"].(string)
			if strings.HasPrefix(name, "gpu_") {
				gpuRecords = append(gpuRecords, record)
			}
		}
		if len(gpuRecords) == 0 {
			return nil
		}
		timestamps := uniqueField(gpuRecords, "timestamp")
		return map[string]any{
			"job_gpu": map[string]any{
				"timestamp": timestamps,
				"_note": "Timeseries GPU data is limited. " +
					"Use raw query (omit interval) for full GPU summary/devices details.",
				"_records": gpuRecords,
			},
		}
	}
	return nil
}

// adaptTimeseriesToSectionedData 对齐 transforms.adapt_timeseries_to_sectioned_data：
// 「只增不删」——旧顶层字段（job_cpu 等）与 sections 子对象同时输出；无数据返回空 map。
func adaptTimeseriesToSectionedData(records []map[string]any, sections []string, interval string) map[string]any {
	valid := validSectionsSet()
	sectioned := map[string]any{}
	mergedTop := map[string]any{}
	for _, section := range sections {
		if !valid[section] {
			continue
		}
		sectionData := buildSectionFromTimeseries(records, section, interval)
		if sectionData == nil {
			continue
		}
		sectioned[section] = sectionData
		for key, value := range sectionData {
			mergedTop[key] = value
		}
	}
	if len(sectioned) == 0 {
		return map[string]any{}
	}
	result := make(map[string]any, len(mergedTop)+1)
	for key, value := range mergedTop {
		result[key] = value
	}
	result["sections"] = sectioned
	return result
}

// splitMetric 拆分逗号分隔的 metric 串并去除空白项。
func splitMetric(metric string) []string {
	parts := strings.Split(metric, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// collectField 收集记录中存在的字段值（对齐 `[r[k] for r in rs if k in r]`）。
func collectField(records []map[string]any, key string) []any {
	out := []any{}
	for _, record := range records {
		if value, ok := record[key]; ok {
			out = append(out, value)
		}
	}
	return out
}

// uniqueLabels 去重保留首次出现的非空 label（对齐 dict.fromkeys(r["label"] ...)）。
func uniqueLabels(records []map[string]any) []any {
	seen := map[string]struct{}{}
	out := []any{}
	for _, record := range records {
		label, _ := record["label"].(string)
		if label == "" {
			continue
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	return out
}

// uniqueField 去重保留首次出现的字段值（对齐 dict.fromkeys，字段存在即可，含 null）。
func uniqueField(records []map[string]any, key string) []any {
	seen := map[string]struct{}{}
	out := []any{}
	for _, record := range records {
		value, ok := record[key]
		if !ok {
			continue
		}
		fingerprint := ""
		if s, ok := value.(string); ok {
			fingerprint = s
		} else {
			fingerprint = stringify(value)
		}
		if _, exists := seen[fingerprint]; exists {
			continue
		}
		seen[fingerprint] = struct{}{}
		out = append(out, value)
	}
	return out
}

// mapFloatOrZero 读取 dict 数值字段，缺失/非数值回退 0（对齐 val.get("send_rate", 0)）。
func mapFloatOrZero(m map[string]any, key string) any {
	if f, ok := toFloatValue(m[key]); ok {
		return f
	}
	return float64(0)
}

// stringify 为去重指纹生成稳定字符串（仅内部使用，不影响输出值）。
func stringify(value any) string {
	if value == nil {
		return "\x00nil"
	}
	if s, ok := value.(string); ok {
		return s
	}
	if f, ok := toFloatValue(value); ok {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return ""
}
