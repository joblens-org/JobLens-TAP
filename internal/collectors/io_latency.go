package collectors

// IoLatencyTransform 新 IO 时延直方图累加器：直方图保留采集器累积值供前端差分
// （对齐 base.py L190-209）。
type IoLatencyTransform struct{}

func (IoLatencyTransform) Init() map[string]any {
	return map[string]any{"timestamp": []any{}, "read_hist": []any{}, "write_hist": []any{}}
}

func (IoLatencyTransform) Accumulate(acc map[string]any, t string, data, _ map[string]any) {
	latency, _ := data["job_latency"].(map[string]any)
	appendAny(acc, "timestamp", t)
	// list(...) 浅拷贝（对齐 base.py L199-200），缺失时为空列表
	appendAny(acc, "read_hist", copyHist(latency["read_hist"]))
	appendAny(acc, "write_hist", copyHist(latency["write_hist"]))
}

func (IoLatencyTransform) Finalize(acc map[string]any) map[string]any {
	reverseAny(acc["timestamp"].([]any))
	reverseAny(acc["read_hist"].([]any))
	reverseAny(acc["write_hist"].([]any))
	return map[string]any{
		"timestamp": acc["timestamp"],
		"value":     map[string]any{"read_hist": acc["read_hist"], "write_hist": acc["write_hist"]},
	}
}

// copyHist 浅拷贝直方图列表，nil/类型不符时返回空列表。
func copyHist(v any) []any {
	src, _ := v.([]any)
	return append([]any{}, src...)
}
