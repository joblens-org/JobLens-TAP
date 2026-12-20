package collectors

// fsmetaOpKeys 是 fs 元数据操作序列的键表（对齐 base.py L42-44）。
var fsmetaOpKeys = []string{
	"calls", "calls_rate", "errors", "success", "last_errno", "avg_latency_us", "max_latency_us",
}

// FsMetaTransform 文件系统元数据操作累加器：按操作名与 pid 分组，
// finalize 转升序（对齐 base.py L212-276）。
type FsMetaTransform struct{}

func (FsMetaTransform) Init() map[string]any {
	return map[string]any{
		"timestamp": []any{}, "ops_total": []any{}, "ops_rate": []any{},
		"ops": map[string]any{}, "latency_hist": map[string]any{}, "processes": map[string]any{},
	}
}

func (FsMetaTransform) Accumulate(acc map[string]any, t string, data, _ map[string]any) {
	appendAny(acc, "timestamp", t)
	appendOr(acc, "ops_total", data, "job_metadata_ops_total", 0)
	appendOr(acc, "ops_rate", data, "job_metadata_ops_rate", 0)

	ops := acc["ops"].(map[string]any)
	latencyHist := acc["latency_hist"].(map[string]any)
	jobOps, _ := data["job_ops"].([]any)
	for _, o := range jobOps {
		op, ok := o.(map[string]any)
		if !ok {
			continue
		}
		opName, _ := op["op_name"].(string)
		if opName == "" {
			continue // 对齐 base.py L227-228
		}
		entry, ok := ops[opName].(map[string]any)
		if !ok {
			entry = map[string]any{}
			for _, k := range fsmetaOpKeys {
				entry[k] = []any{}
			}
			ops[opName] = entry
		}
		calls := numOr(op, "calls", 0)
		appendOr(entry, "calls", op, "calls", 0)
		appendOr(entry, "calls_rate", op, "calls_rate", 0)
		appendOr(entry, "errors", op, "errors", 0)
		appendOr(entry, "success", op, "success", 0)
		appendOr(entry, "last_errno", op, "last_errno", 0)
		// avg = total_latency_ns / calls / 1000.0，calls 为 0 时记 0（对齐 base.py L238）
		avg := 0.0
		if calls != 0 {
			avg = numOr(op, "total_latency_ns", 0) / calls / 1000.0
		}
		appendAny(entry, "avg_latency_us", avg)
		appendAny(entry, "max_latency_us", numOr(op, "max_latency_ns", 0)/1000.0)
		// 只有记录带 latency_hist 键时才追加（对齐 base.py L240-241），
		// 因此该序列可与 timestamp 不同长
		if _, has := op["latency_hist"]; has {
			hists, _ := latencyHist[opName].([]any)
			hists = append(hists, copyHist(op["latency_hist"]))
			latencyHist[opName] = hists
		}
	}

	processes := acc["processes"].(map[string]any)
	procs, _ := data["processes"].([]any)
	for _, p := range procs {
		proc, ok := p.(map[string]any)
		if !ok {
			continue
		}
		pid := pythonStr(numOrAny(proc, "pid", ""))
		if pid == "" {
			continue // 对齐 base.py L245-246
		}
		entry, ok := processes[pid].(map[string]any)
		if !ok {
			entry = map[string]any{
				"timestamp": []any{}, "ops_total": []any{}, "ops_rate": []any{}, "errors": []any{},
			}
			processes[pid] = entry
		}
		appendAny(entry, "timestamp", t)
		appendOr(entry, "ops_total", proc, "metadata_ops_total", 0)
		appendOr(entry, "ops_rate", proc, "metadata_ops_rate", 0)
		// errors = 该进程各操作 errors 之和（对齐 base.py L255）
		errSum := 0.0
		procOps, _ := proc["ops"].([]any)
		for _, po := range procOps {
			if pom, ok := po.(map[string]any); ok {
				errSum += numOr(pom, "errors", 0)
			}
		}
		appendAny(entry, "errors", errSum)
	}
}

func (FsMetaTransform) Finalize(acc map[string]any) map[string]any {
	reverseAny(acc["timestamp"].([]any))
	reverseAny(acc["ops_total"].([]any))
	reverseAny(acc["ops_rate"].([]any))
	for _, entry := range acc["ops"].(map[string]any) {
		reverseEntryLists(entry.(map[string]any))
	}
	for _, hists := range acc["latency_hist"].(map[string]any) {
		reverseAny(hists.([]any))
	}
	for _, entry := range acc["processes"].(map[string]any) {
		reverseEntryLists(entry.(map[string]any))
	}
	return map[string]any{
		"timestamp": acc["timestamp"],
		"value": map[string]any{
			"ops_total":    acc["ops_total"],
			"ops_rate":     acc["ops_rate"],
			"ops":          acc["ops"],
			"latency_hist": acc["latency_hist"],
			"processes":    acc["processes"],
		},
	}
}

// registerFsMeta 对齐 collectors/fsmetadata.py（fields 对齐 detail_fields.py job_fsmeta）。
func registerFsMeta() {
	register(CollectorDef{
		ID:      "fs_metadata",
		Trigger: "fs_metadata_collector",
		Metric:  "fsmeta_ops_rate",
		Section: "fsmetadata",
		Outputs: []OutputDef{
			{Key: "job_fsmeta", Name: "Filesystem Metadata Operations", Unit: "count", Chart: "line", Fields: []string{
				"job_metadata_ops_total", "job_metadata_ops_rate",
				"job_ops.op_name", "job_ops.calls", "job_ops.calls_rate", "job_ops.errors",
				"job_ops.success", "job_ops.last_errno", "job_ops.total_latency_ns",
				"job_ops.max_latency_ns", "job_ops.latency_hist",
				"processes.pid", "processes.metadata_ops_total", "processes.metadata_ops_rate",
				"processes.ops.errors",
			}},
		},
		Transforms: map[string]Transform{
			"job_fsmeta": FsMetaTransform{},
		},
	})
}
