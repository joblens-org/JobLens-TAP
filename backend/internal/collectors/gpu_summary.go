package collectors

import "fmt"

// gpuDevListKeys 是设备级时序键（对齐 base.py L37）。
var gpuDevListKeys = []string{"gpu_util", "sm_util", "mem_bw_util", "mem_used_bytes", "gpu_mem_bw_util"}

// GpuSummaryTransform 汇总 summary 标量与 devices[] 列表
// （对齐 base.py L306-362）；无时间点时 Finalize 返回 nil。
type GpuSummaryTransform struct{}

func (GpuSummaryTransform) Init() map[string]any {
	return map[string]any{
		"timestamps": []any{}, "gpu_count": nil, "total_gpu_mem_bytes": nil,
		"avg_gpu_util": []any{}, "avg_sm_util": []any{}, "avg_mem_bw_util": []any{},
		"avg_gpu_mem_bw_util": []any{}, "total_mem_used_bytes": []any{}, "devices": map[string]any{},
	}
}

func (GpuSummaryTransform) Accumulate(acc map[string]any, t string, _, summary map[string]any) {
	appendAny(acc, "timestamps", t)
	// gpu_count / total_gpu_mem_bytes 仅在仍为 None 时赋值一次（对齐 base.py L318-321）；
	// summary 缺键时 get 缺省 0（int，非 None，赋值后即锁定）
	lockOnce(acc, summary, "gpu_count", 0)
	lockOnce(acc, summary, "total_gpu_mem_bytes", 0)
	for _, key := range []string{
		"avg_gpu_util", "avg_sm_util", "avg_mem_bw_util", "avg_gpu_mem_bw_util", "total_mem_used_bytes",
	} {
		appendOr(acc, key, summary, key, 0)
	}

	devices := acc["devices"].(map[string]any)
	devs, _ := summary["devices"].([]any)
	for _, d := range devs {
		dev, ok := d.(map[string]any)
		if !ok {
			continue
		}
		// 设备键 "GPU{gpu_index}"（对齐 base.py L328）
		devKey := fmt.Sprintf("GPU%d", int(numOr(dev, "gpu_index", 0)))
		dd, ok := devices[devKey].(map[string]any)
		if !ok {
			dd = map[string]any{
				"gpu_name": strOr(dev, "gpu_name", ""),
				// 固定字段只在首次出现时记录（对齐 base.py L330-335）
				"gpu_mem_total_bytes": numOrAny(dev, "gpu_mem_total_bytes", 0),
				"process_type":        strOr(dev, "process_type", ""),
			}
			for _, k := range gpuDevListKeys {
				dd[k] = []any{}
			}
			devices[devKey] = dd
		}
		for _, k := range gpuDevListKeys {
			appendOr(dd, k, dev, k, 0)
		}
	}
}

func (GpuSummaryTransform) Finalize(acc map[string]any) map[string]any {
	// 无任何时间点 → nil（对齐 base.py L340-342，必须保留的语义）
	if len(acc["timestamps"].([]any)) == 0 {
		return nil
	}
	reverseAny(acc["timestamps"].([]any))
	for _, k := range []string{
		"avg_gpu_util", "avg_sm_util", "avg_mem_bw_util", "avg_gpu_mem_bw_util", "total_mem_used_bytes",
	} {
		reverseAny(acc[k].([]any))
	}
	for _, d := range acc["devices"].(map[string]any) {
		dd := d.(map[string]any)
		for _, k := range gpuDevListKeys {
			reverseAny(dd[k].([]any))
		}
	}
	return map[string]any{
		// 存储键 "timestamps" 复数、输出键 "timestamp" 单数（对齐 base.py L351）
		"timestamp": acc["timestamps"],
		"summary": map[string]any{
			"gpu_count":            acc["gpu_count"],
			"total_gpu_mem_bytes":  acc["total_gpu_mem_bytes"],
			"avg_gpu_util":         acc["avg_gpu_util"],
			"avg_sm_util":          acc["avg_sm_util"],
			"avg_mem_bw_util":      acc["avg_mem_bw_util"],
			"avg_gpu_mem_bw_util":  acc["avg_gpu_mem_bw_util"],
			"total_mem_used_bytes": acc["total_mem_used_bytes"],
		},
		"devices": acc["devices"],
	}
}

// lockOnce 对仍为 nil 的标量键赋一次 summary 值（缺失用 def；显式 nil 不锁定）。
func lockOnce(acc, summary map[string]any, key string, def any) {
	if acc[key] != nil {
		return
	}
	v := numOrAny(summary, key, def)
	if v != nil {
		acc[key] = v
	}
}

// registerGpu 对齐 collectors/gpu.py（fields 对齐 detail_fields.py job_gpu）。
func registerGpu() {
	register(CollectorDef{
		ID:      "gpu",
		Trigger: "gpu_collector",
		Metric:  "gpu",
		Section: "gpu",
		Outputs: []OutputDef{
			{Key: "job_gpu", Name: "GPU Monitoring", Unit: "percent", Chart: "line", Fields: []string{
				"summary.gpu_count", "summary.total_gpu_mem_bytes", "summary.avg_gpu_util",
				"summary.avg_sm_util", "summary.avg_mem_bw_util", "summary.avg_gpu_mem_bw_util",
				"summary.total_mem_used_bytes",
				"summary.devices.gpu_index", "summary.devices.gpu_name",
				"summary.devices.gpu_mem_total_bytes", "summary.devices.process_type",
				"summary.devices.gpu_util", "summary.devices.sm_util",
				"summary.devices.mem_bw_util", "summary.devices.mem_used_bytes",
				"summary.devices.gpu_mem_bw_util",
			}},
		},
		Transforms: map[string]Transform{
			"job_gpu": GpuSummaryTransform{},
		},
	})
}
