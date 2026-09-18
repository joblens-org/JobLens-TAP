package detail

import (
	"github.com/joblens/tap/internal/collectors"
)

// AdaptRawToMonitorData 将 raw 记录适配为前端 monitor data 格式
// （对齐 tap/transforms.adapt_raw_to_monitor_data：由采集器插件驱动 transform）。
// 返回 output key -> 每组 transform 的 finalize 结果。
func AdaptRawToMonitorData(records []map[string]any) map[string]map[string]any {
	type adaptSpec struct {
		key       string
		transform collectors.Transform
		acc       map[string]any
	}
	outputSpecs := map[string]*adaptSpec{}
	var order []string
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		for _, out := range def.Outputs {
			transform, ok := def.Transforms[out.Key]
			if !ok {
				continue
			}
			key := id + "\x1f" + out.Key
			outputSpecs[key] = &adaptSpec{key: out.Key, transform: transform, acc: transform.Init()}
			order = append(order, key)
		}
	}
	for _, record := range records {
		collectorID, _ := record["collector"].(string)
		def, ok := collectors.Registry[collectorID]
		if !ok {
			continue
		}
		timeValue, _ := record["time"].(string)
		data, _ := record["data"].(map[string]any)
		summary, _ := data["summary"].(map[string]any)
		for _, out := range def.Outputs {
			spec := outputSpecs[collectorID+"\x1f"+out.Key]
			if spec == nil {
				continue
			}
			spec.transform.Accumulate(spec.acc, timeValue, data, summary)
		}
	}
	result := map[string]map[string]any{}
	for _, key := range order {
		spec := outputSpecs[key]
		outputData := spec.transform.Finalize(spec.acc)
		if outputData == nil {
			continue
		}
		if _, exists := result[spec.key]; !exists || pythonTruthy(outputData["timestamp"]) {
			result[spec.key] = outputData
		}
	}
	return result
}

// RawPointToMap RawPoint 的 dict 形式（对齐 model_dump）。
func RawPointToMap(p *RawPoint) map[string]any {
	return map[string]any{
		"collector": p.Collector,
		"time":      p.Time,
		"data":      p.Data,
		"host":      p.Host,
		"cluster":   p.Cluster,
	}
}

func pythonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	}
	return true
}
