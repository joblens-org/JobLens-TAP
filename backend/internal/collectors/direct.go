package collectors

import "strings"

// DirectTransform 从 summary 直接取标量值（对齐 base.py L54-73）。
// Source 例 "summary.cpuPercent" → 字段 "cpuPercent"（rsplit(".", 1) 取末段）；
// Scale 缺省 1；cpumem 的 job_mem 用 1024 把 KiB 换算为 bytes（cpumem.py L21）。
type DirectTransform struct {
	Source string
	Scale  float64
}

// field 取 Source 末段字段名（对齐 base.py L59）。
func (tr DirectTransform) field() string {
	if i := strings.LastIndex(tr.Source, "."); i >= 0 {
		return tr.Source[i+1:]
	}
	return tr.Source
}

func (tr DirectTransform) Init() map[string]any {
	return map[string]any{"timestamp": []any{}, "value": []any{}}
}

func (tr DirectTransform) Accumulate(acc map[string]any, t string, _, summary map[string]any) {
	acc["timestamp"] = append(acc["timestamp"].([]any), t)
	// 对齐 base.py L67-68：get 缺省 0；显式 None 保留 None；否则乘 scale
	var scaled any
	v, exists := summary[tr.field()]
	switch {
	case exists && v == nil:
		scaled = nil
	default:
		f, _ := toFloat(v) // 缺失时 v 为 nil → toFloat 失败 → 0（等价 get 缺省 0）
		scaled = f * tr.Scale
	}
	acc["value"] = append(acc["value"].([]any), scaled)
}

func (tr DirectTransform) Finalize(acc map[string]any) map[string]any {
	reverseAny(acc["timestamp"].([]any))
	reverseAny(acc["value"].([]any))
	return map[string]any{"timestamp": acc["timestamp"], "value": acc["value"]}
}

// registerCpumem 对齐 collectors/cpumem.py：outputs 与 fields 对齐 detail_fields.py。
func registerCpumem() {
	register(CollectorDef{
		ID:      "cpumem",
		Trigger: "cpumem_collector",
		Metric:  "cpu,mem",
		Section: "resources",
		Outputs: []OutputDef{
			{Key: "job_cpu", Name: "CPU Usage", Unit: "percent", Chart: "line", Fields: []string{"summary.cpuPercent"}},
			{Key: "job_mem", Name: "Memory Usage", Unit: "bytes", Chart: "line", Fields: []string{"summary.mem_rss_kb"}},
		},
		Transforms: map[string]Transform{
			"job_cpu": DirectTransform{Source: "summary.cpuPercent", Scale: 1},
			// TAP 的 RSS 为 KiB，接口声明 bytes，因此在适配边界统一换算（cpumem.py L20）。
			"job_mem": DirectTransform{Source: "summary.mem_rss_kb", Scale: 1024},
		},
	})
}
