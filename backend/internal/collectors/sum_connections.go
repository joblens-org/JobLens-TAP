package collectors

// SumConnectionsTransform 汇总 summary.connections[] 的字段
// （对齐 base.py L76-99，net 采集器求 send_rate/recv_rate 之和）。
type SumConnectionsTransform struct {
	Fields []string
}

func (tr SumConnectionsTransform) Init() map[string]any {
	return map[string]any{"timestamp": []any{}, "fields": map[string]any{}}
}

func (tr SumConnectionsTransform) Accumulate(acc map[string]any, t string, _, summary map[string]any) {
	acc["timestamp"] = append(acc["timestamp"].([]any), t)
	conns, _ := summary["connections"].([]any)
	fields := acc["fields"].(map[string]any)
	for _, f := range tr.Fields {
		// 对齐 base.py L89-91：字段列表惰性创建；逐连接 get 缺省 0 求和
		total := 0.0
		for _, c := range conns {
			if cm, ok := c.(map[string]any); ok {
				total += numOr(cm, f, 0)
			}
		}
		list, _ := fields[f].([]any)
		fields[f] = append(list, total)
	}
}

func (tr SumConnectionsTransform) Finalize(acc map[string]any) map[string]any {
	reverseAny(acc["timestamp"].([]any))
	value := map[string]any{}
	for f, vals := range acc["fields"].(map[string]any) {
		reverseAny(vals.([]any))
		value[f] = vals
	}
	return map[string]any{"timestamp": acc["timestamp"], "value": value}
}

// registerNet 对齐 collectors/net.py。
func registerNet() {
	register(CollectorDef{
		ID:      "net",
		Trigger: "net_collector",
		Metric:  "net",
		Section: "network",
		Outputs: []OutputDef{
			{Key: "job_net", Name: "Network Speed", Unit: "bytes_per_sec", Chart: "line", Fields: []string{
				"summary.connections.send_rate", "summary.connections.recv_rate",
			}},
		},
		Transforms: map[string]Transform{
			"job_net": SumConnectionsTransform{Fields: []string{"send_rate", "recv_rate"}},
		},
	})
}
