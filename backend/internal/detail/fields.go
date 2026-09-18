package detail

// Fields output key -> raw 字段列表（移植 detail_fields.py 的 FIELDS，
// 字段顺序与 Python 一致，供分支字段并集与 raw 投影使用）。
var Fields = map[string][]string{
	"job_cpu": {"summary.cpuPercent"},
	"job_mem": {"summary.mem_rss_kb"},
	"job_net": {"summary.connections.send_rate", "summary.connections.recv_rate"},
	"job_io_latency": {
		"job_latency.read_hist", "job_latency.write_hist",
	},
	"job_io": {
		"job_total.rchar", "job_total.wchar", "job_total.syscr", "job_total.syscw",
		"job_total.rchar_speed", "job_total.wchar_speed",
		"files.path", "files.mount_point", "files.fs_type", "files.pos",
		"files.total.rchar", "files.total.wchar", "files.total.syscr", "files.total.syscw",
		"files.total.rchar_speed", "files.total.wchar_speed",
		"files.processes.pid", "files.processes.rchar", "files.processes.wchar",
		"files.processes.rchar_speed", "files.processes.wchar_speed",
		"processes.pid", "processes.source", "processes.alive", "processes.rchar",
		"processes.wchar", "processes.rchar_speed", "processes.wchar_speed",
	},
	"job_fsmeta": {
		"job_metadata_ops_total", "job_metadata_ops_rate",
		"job_ops.op_name", "job_ops.calls", "job_ops.calls_rate", "job_ops.errors",
		"job_ops.success", "job_ops.last_errno", "job_ops.total_latency_ns",
		"job_ops.max_latency_ns", "job_ops.latency_hist",
		"processes.pid", "processes.metadata_ops_total", "processes.metadata_ops_rate",
		"processes.ops.errors",
	},
	"job_gpu": {
		"summary.gpu_count", "summary.total_gpu_mem_bytes", "summary.avg_gpu_util",
		"summary.avg_sm_util", "summary.avg_mem_bw_util", "summary.avg_gpu_mem_bw_util",
		"summary.total_mem_used_bytes",
		"summary.devices.gpu_index", "summary.devices.gpu_name",
		"summary.devices.gpu_mem_total_bytes", "summary.devices.process_type",
		"summary.devices.gpu_util", "summary.devices.sm_util",
		"summary.devices.mem_bw_util", "summary.devices.mem_used_bytes",
		"summary.devices.gpu_mem_bw_util",
	},
}

// SelectionError 选中 outputs 不受支持或为空（对齐 detail_fields.SelectionError）。
type SelectionError struct {
	Outputs []string
}

func (e *SelectionError) Error() string { return "unsupported_or_empty_selection" }

// dataRootFields 把管线字段（相对 data 的路径，见 Fields）转成 ES _source 投影路径。
// 缺 data. 根会投影到不存在的顶层字段，记录失去 data 包裹 → invalid_raw_record。
func dataRootFields(fields []string) []string {
	if len(fields) == 0 {
		return nil
	}
	out := make([]string, len(fields))
	for i, field := range fields {
		out[i] = "data." + field
	}
	return out
}
