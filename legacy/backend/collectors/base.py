"""采集器插件基础：类型定义 + 可复用 Transform 算法。

Transform 算法从 tap_client.py 的 _init_/_accumulate_/_finalize_ 函数逐字节迁入，
封装为可复用类。每个 output 声明用哪个 Transform + 参数，插件即完成数据塑形定义。
"""
from __future__ import annotations

from datetime import datetime
from typing import Any, Literal, Protocol, TypedDict

UnitType = Literal["percent", "bytes", "bytes_per_sec", "count"]
TransformType = Literal[
    "direct", "sum_connections", "files_stats", "gpu_summary",
    "new_io_stats", "io_latency", "fsmeta_stats",
]


class OutputDef(TypedDict):
    """单个输出指标定义（与旧 collector_registry.OutputDef 结构一致）。"""
    key: str
    name: str
    unit: UnitType
    chart: Literal["line"]
    transform: TransformType
    source: str


class CollectorDef(TypedDict):
    """单个采集器定义（与旧 collector_registry.CollectorDef 结构一致）。"""
    trigger: str
    metric: str
    section: str
    outputs: list[OutputDef]


# GPU device 列表字段名（复刻 tap_client._GPU_DEV_LIST_KEYS）
_GPU_DEV_LIST_KEYS = ("gpu_util", "sm_util", "mem_bw_util", "mem_used_bytes", "gpu_mem_bw_util")

_NEW_IO_TOTAL_KEYS = ("rchar", "wchar", "syscr", "syscw", "rchar_speed", "wchar_speed")
_NEW_IO_PROCESS_KEYS = ("rchar", "wchar", "rchar_speed", "wchar_speed")
_NEW_IO_JOB_PROCESS_KEYS = ("source", "alive", "rchar", "wchar", "rchar_speed", "wchar_speed")
_FSMETA_OP_KEYS = (
    "calls", "calls_rate", "errors", "success", "last_errno", "avg_latency_us", "max_latency_us",
)


class Transform(Protocol):
    """一个 output 从 TAP raw records 累积成时序的算法。"""
    def init(self) -> dict[str, Any]: ...
    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None: ...
    def finalize(self, acc: dict[str, Any]) -> dict[str, Any] | None: ...


class DirectTransform:
    """从 summary 直接取标量值（复刻 _init_direct/_accumulate_direct/_finalize_direct）。"""

    def __init__(self, source: str, *, scale: int = 1) -> None:
        # source 例 "summary.cpuPercent" → 字段 "cpuPercent"
        self._field = source.rsplit(".", 1)[-1]
        self._scale = scale

    def init(self) -> dict[str, Any]:
        return {"timestamp": [], "value": []}

    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None:
        acc["timestamp"].append(t)
        value = summary.get(self._field, 0)
        acc["value"].append(value * self._scale if value is not None else None)

    def finalize(self, acc: dict[str, Any]) -> dict[str, Any]:
        acc["timestamp"].reverse()
        acc["value"].reverse()
        return {"timestamp": acc["timestamp"], "value": acc["value"]}


class SumConnectionsTransform:
    """汇总 summary.connections[] 的字段（复刻 _*_sum_connections）。"""

    def __init__(self, fields: list[str]) -> None:
        self._fields = fields

    def init(self) -> dict[str, Any]:
        return {"timestamp": [], "fields": {}}

    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None:
        acc["timestamp"].append(t)
        conns = summary.get("connections", [])
        for f in self._fields:
            if f not in acc["fields"]:
                acc["fields"][f] = []
            acc["fields"][f].append(sum(c.get(f, 0) for c in conns))

    def finalize(self, acc: dict[str, Any]) -> dict[str, Any]:
        acc["timestamp"].reverse()
        value = {}
        for f, vals in acc["fields"].items():
            vals.reverse()
            value[f] = vals
        return {"timestamp": acc["timestamp"], "value": value}


class NewIoTransform:
    """新 IO 原始统计累加器；对象生命周期内持续追加并在 finalize 中统一转升序。"""

    def init(self) -> dict[str, Any]:
        return {
            "timestamp": [], "read_speed": [], "write_speed": [],
            "read_bytes_total": [], "write_bytes_total": [], "raw_syscr": [], "raw_syscw": [],
            "fileIO": {}, "fileMeta": {}, "processes": {},
        }

    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None:
        total = d.get("job_total", {})
        acc["timestamp"].append(t)
        acc["read_speed"].append(total.get("rchar_speed", 0))
        acc["write_speed"].append(total.get("wchar_speed", 0))
        acc["read_bytes_total"].append(total.get("rchar", 0))
        acc["write_bytes_total"].append(total.get("wchar", 0))
        acc["raw_syscr"].append(total.get("syscr", 0))
        acc["raw_syscw"].append(total.get("syscw", 0))

        for file_data in d.get("files", []):
            path = file_data.get("path", "")
            if not path:
                continue
            acc["fileMeta"][path] = {
                "mount_point": file_data.get("mount_point", ""),
                "fs_type": file_data.get("fs_type", ""),
                "size": file_data.get("pos", 0),
            }
            if path not in acc["fileIO"]:
                acc["fileIO"][path] = {}
            if "_total" not in acc["fileIO"][path]:
                acc["fileIO"][path]["_total"] = {"timestamp": [], **{k: [] for k in _NEW_IO_TOTAL_KEYS}}
            total_entry = acc["fileIO"][path]["_total"]
            total_entry["timestamp"].append(t)
            file_total = file_data.get("total", {})
            for key in _NEW_IO_TOTAL_KEYS:
                total_entry[key].append(file_total.get(key, 0))
            for proc in file_data.get("processes", []):
                pid = str(proc.get("pid", ""))
                if not pid:
                    continue
                if pid not in acc["fileIO"][path]:
                    acc["fileIO"][path][pid] = {"timestamp": [], **{k: [] for k in _NEW_IO_PROCESS_KEYS}}
                proc_entry = acc["fileIO"][path][pid]
                proc_entry["timestamp"].append(t)
                for key in _NEW_IO_PROCESS_KEYS:
                    proc_entry[key].append(proc.get(key, 0))

        for proc in d.get("processes", []):
            pid = str(proc.get("pid", ""))
            if not pid:
                continue
            if pid not in acc["processes"]:
                acc["processes"][pid] = {"timestamp": [], **{k: [] for k in _NEW_IO_JOB_PROCESS_KEYS}}
            proc_entry = acc["processes"][pid]
            proc_entry["timestamp"].append(t)
            for key in _NEW_IO_JOB_PROCESS_KEYS:
                proc_entry[key].append(proc.get(key, 0))

    def finalize(self, acc: dict[str, Any]) -> dict[str, Any]:
        for key in (
            "timestamp", "read_speed", "write_speed", "read_bytes_total",
            "write_bytes_total", "raw_syscr", "raw_syscw",
        ):
            acc[key].reverse()
        for path_data in acc["fileIO"].values():
            for entry in path_data.values():
                _reverse_entry_lists(entry)
        for proc_entry in acc["processes"].values():
            _reverse_entry_lists(proc_entry)
        return {
            "timestamp": acc["timestamp"],
            "value": {
                "read_speed": acc["read_speed"],
                "write_speed": acc["write_speed"],
                "read_bytes_total": acc["read_bytes_total"],
                "write_bytes_total": acc["write_bytes_total"],
                "read_iops": _iops_from_counters(acc["timestamp"], acc["raw_syscr"]),
                "write_iops": _iops_from_counters(acc["timestamp"], acc["raw_syscw"]),
                "paths": sorted(acc["fileIO"].keys()),
                "fileIO": acc["fileIO"],
                "fileMeta": acc["fileMeta"],
                "processes": acc["processes"],
            },
        }


class IoLatencyTransform:
    """新 IO 时延直方图累加器；直方图保留采集器累积值供前端差分。"""

    def init(self) -> dict[str, Any]:
        return {"timestamp": [], "read_hist": [], "write_hist": []}

    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None:
        latency = d.get("job_latency", {})
        acc["timestamp"].append(t)
        acc["read_hist"].append(list(latency.get("read_hist", [])))
        acc["write_hist"].append(list(latency.get("write_hist", [])))

    def finalize(self, acc: dict[str, Any]) -> dict[str, Any]:
        acc["timestamp"].reverse()
        acc["read_hist"].reverse()
        acc["write_hist"].reverse()
        return {
            "timestamp": acc["timestamp"],
            "value": {"read_hist": acc["read_hist"], "write_hist": acc["write_hist"]},
        }


class FsMetaTransform:
    """文件系统元数据操作累加器；按操作名和 pid 分组并在 finalize 中转升序。"""

    def init(self) -> dict[str, Any]:
        return {
            "timestamp": [], "ops_total": [], "ops_rate": [],
            "ops": {}, "latency_hist": {}, "processes": {},
        }

    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None:
        acc["timestamp"].append(t)
        acc["ops_total"].append(d.get("job_metadata_ops_total", 0))
        acc["ops_rate"].append(d.get("job_metadata_ops_rate", 0))
        for op in d.get("job_ops", []):
            op_name = op.get("op_name", "")
            if not op_name:
                continue
            if op_name not in acc["ops"]:
                acc["ops"][op_name] = {key: [] for key in _FSMETA_OP_KEYS}
            calls = op.get("calls", 0)
            op_entry = acc["ops"][op_name]
            op_entry["calls"].append(calls)
            op_entry["calls_rate"].append(op.get("calls_rate", 0))
            op_entry["errors"].append(op.get("errors", 0))
            op_entry["success"].append(op.get("success", 0))
            op_entry["last_errno"].append(op.get("last_errno", 0))
            op_entry["avg_latency_us"].append(op.get("total_latency_ns", 0) / calls / 1000.0 if calls else 0)
            op_entry["max_latency_us"].append(op.get("max_latency_ns", 0) / 1000.0)
            if "latency_hist" in op:
                acc["latency_hist"].setdefault(op_name, []).append(list(op.get("latency_hist", [])))

        for proc in d.get("processes", []):
            pid = str(proc.get("pid", ""))
            if not pid:
                continue
            if pid not in acc["processes"]:
                acc["processes"][pid] = {
                    "timestamp": [], "ops_total": [], "ops_rate": [], "errors": [],
                }
            proc_entry = acc["processes"][pid]
            proc_entry["timestamp"].append(t)
            proc_entry["ops_total"].append(proc.get("metadata_ops_total", 0))
            proc_entry["ops_rate"].append(proc.get("metadata_ops_rate", 0))
            proc_entry["errors"].append(sum(op.get("errors", 0) for op in proc.get("ops", [])))

    def finalize(self, acc: dict[str, Any]) -> dict[str, Any]:
        acc["timestamp"].reverse()
        acc["ops_total"].reverse()
        acc["ops_rate"].reverse()
        for op_entry in acc["ops"].values():
            _reverse_entry_lists(op_entry)
        for hists in acc["latency_hist"].values():
            hists.reverse()
        for proc_entry in acc["processes"].values():
            _reverse_entry_lists(proc_entry)
        return {
            "timestamp": acc["timestamp"],
            "value": {
                "ops_total": acc["ops_total"],
                "ops_rate": acc["ops_rate"],
                "ops": acc["ops"],
                "latency_hist": acc["latency_hist"],
                "processes": acc["processes"],
            },
        }


def _reverse_entry_lists(entry: dict[str, Any]) -> None:
    for value in entry.values():
        if isinstance(value, list):
            value.reverse()


def _iops_from_counters(timestamps: list[str], counters: list[float]) -> list[float]:
    iops: list[float] = [0.0]
    for index in range(1, len(counters)):
        previous_time = _parse_iso_timestamp(timestamps[index - 1])
        current_time = _parse_iso_timestamp(timestamps[index])
        if previous_time is None or current_time is None:
            iops.append(0.0)
            continue
        elapsed = (current_time - previous_time).total_seconds()
        delta = counters[index] - counters[index - 1]
        iops.append(delta / elapsed if elapsed > 0 and delta >= 0 else 0.0)
    return iops


def _parse_iso_timestamp(timestamp: str) -> datetime | None:
    try:
        return datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
    except ValueError:
        return None


class GpuSummaryTransform:
    """summary 标量 + devices[] 列表（复刻 _*_gpu_summary）。"""

    def init(self) -> dict[str, Any]:
        return {
            "timestamps": [], "gpu_count": None, "total_gpu_mem_bytes": None,
            "avg_gpu_util": [], "avg_sm_util": [], "avg_mem_bw_util": [],
            "avg_gpu_mem_bw_util": [], "total_mem_used_bytes": [], "devices": {},
        }

    def accumulate(self, acc: dict[str, Any], t: str, d: dict[str, Any], summary: dict[str, Any]) -> None:
        acc["timestamps"].append(t)
        if acc["gpu_count"] is None:
            acc["gpu_count"] = summary.get("gpu_count", 0)
        if acc["total_gpu_mem_bytes"] is None:
            acc["total_gpu_mem_bytes"] = summary.get("total_gpu_mem_bytes", 0)
        acc["avg_gpu_util"].append(summary.get("avg_gpu_util", 0))
        acc["avg_sm_util"].append(summary.get("avg_sm_util", 0))
        acc["avg_mem_bw_util"].append(summary.get("avg_mem_bw_util", 0))
        acc["avg_gpu_mem_bw_util"].append(summary.get("avg_gpu_mem_bw_util", 0))
        acc["total_mem_used_bytes"].append(summary.get("total_mem_used_bytes", 0))
        for dev in summary.get("devices", []):
            dev_key = f"GPU{dev.get('gpu_index', 0)}"
            if dev_key not in acc["devices"]:
                acc["devices"][dev_key] = {
                    "gpu_name": dev.get("gpu_name", ""),
                    "gpu_mem_total_bytes": dev.get("gpu_mem_total_bytes", 0),
                    "process_type": dev.get("process_type", ""),
                    **{k: [] for k in _GPU_DEV_LIST_KEYS},
                }
            dd = acc["devices"][dev_key]
            for k in _GPU_DEV_LIST_KEYS:
                dd[k].append(dev.get(k, 0))

    def finalize(self, acc: dict[str, Any]) -> dict[str, Any] | None:
        if not acc["timestamps"]:
            return None
        acc["timestamps"].reverse()
        for k in ("avg_gpu_util", "avg_sm_util", "avg_mem_bw_util",
                  "avg_gpu_mem_bw_util", "total_mem_used_bytes"):
            acc[k].reverse()
        for dev_data in acc["devices"].values():
            for k in _GPU_DEV_LIST_KEYS:
                dev_data[k].reverse()
        return {
            "timestamp": acc["timestamps"],
            "summary": {
                "gpu_count": acc["gpu_count"],
                "total_gpu_mem_bytes": acc["total_gpu_mem_bytes"],
                "avg_gpu_util": acc["avg_gpu_util"],
                "avg_sm_util": acc["avg_sm_util"],
                "avg_mem_bw_util": acc["avg_mem_bw_util"],
                "avg_gpu_mem_bw_util": acc["avg_gpu_mem_bw_util"],
                "total_mem_used_bytes": acc["total_mem_used_bytes"],
            },
            "devices": acc["devices"],
        }
