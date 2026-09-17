from typing import Final


FIELDS: Final[dict[str, tuple[str, ...]]] = {
    "job_cpu": ("summary.cpuPercent",),
    "job_mem": ("summary.mem_rss_kb",),
    "job_net": ("summary.connections.send_rate", "summary.connections.recv_rate"),
    "job_io_latency": ("job_latency.read_hist", "job_latency.write_hist"),
    "job_io": (
        *("job_total." + key for key in ("rchar", "wchar", "syscr", "syscw", "rchar_speed", "wchar_speed")),
        *("files." + key for key in ("path", "mount_point", "fs_type", "pos")),
        *("files.total." + key for key in ("rchar", "wchar", "syscr", "syscw", "rchar_speed", "wchar_speed")),
        *("files.processes." + key for key in ("pid", "rchar", "wchar", "rchar_speed", "wchar_speed")),
        *("processes." + key for key in ("pid", "source", "alive", "rchar", "wchar", "rchar_speed", "wchar_speed")),
    ),
    "job_fsmeta": (
        "job_metadata_ops_total", "job_metadata_ops_rate",
        *("job_ops." + key for key in ("op_name", "calls", "calls_rate", "errors", "success", "last_errno", "total_latency_ns", "max_latency_ns", "latency_hist")),
        *("processes." + key for key in ("pid", "metadata_ops_total", "metadata_ops_rate", "ops.errors")),
    ),
    "job_gpu": (
        *("summary." + key for key in ("gpu_count", "total_gpu_mem_bytes", "avg_gpu_util", "avg_sm_util", "avg_mem_bw_util", "avg_gpu_mem_bw_util", "total_mem_used_bytes")),
        *("summary.devices." + key for key in ("gpu_index", "gpu_name", "gpu_mem_total_bytes", "process_type", "gpu_util", "sm_util", "mem_bw_util", "mem_used_bytes", "gpu_mem_bw_util")),
    ),
}


class SelectionError(ValueError):
    def __init__(self, outputs: tuple[str, ...]) -> None:
        self.outputs = outputs
        super().__init__("unsupported_or_empty_selection")
