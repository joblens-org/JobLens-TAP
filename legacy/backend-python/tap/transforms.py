"""TAP 响应适配层 — TAP 原始响应 → 前端监控数据格式。

由采集器插件（backend/collectors）驱动 transform 与 section 派生。
raw 路径见 adapt_raw_to_monitor_data，timeseries 路径见
adapt_timeseries_to_sectioned_data。
"""
from __future__ import annotations

import logging
from typing import Any

from ..collectors import COLLECTOR_REGISTRY
from ..collectors.base import CollectorDef

logger = logging.getLogger(__name__)


def _extract_timeseries_metric(records: list[dict[str, Any]], metric_name: str) -> list[dict[str, Any]]:
    """从 TAP timeseries records 列表中提取指定 metric 的所有记录。"""
    return [r for r in records if r.get("metric") == metric_name]


def adapt_raw_to_monitor_data(raw_resp: dict[str, Any]) -> dict[str, Any]:
    """将 TAP /data/raw 响应转换为前端格式，遍历采集器插件驱动。

    返回: {job_cpu, job_mem, job_io, job_net, [job_gpu]}
    """
    from ..collectors import registry

    records = (raw_resp.get("data") or {}).get("records") or []

    output_specs: dict[tuple[str, str], dict[str, Any]] = {}
    for collector_id, collector_def in COLLECTOR_REGISTRY.items():
        plugin = registry.by_id(collector_id)
        if plugin is None:
            continue
        for output in collector_def["outputs"]:
            key = output["key"]
            transform = plugin.transforms.get(key)
            if transform is None:
                continue
            output_specs[(collector_id, key)] = {
                "key": key,
                "transform": transform,
                "accumulator": transform.init(),
            }

    for r in records:
        col = r.get("collector", "")
        collector_def = COLLECTOR_REGISTRY.get(col)
        if not collector_def:
            continue
        t = r.get("time", "")
        d = r.get("data", {})
        summary = d.get("summary", {})
        for output in collector_def["outputs"]:
            key = output["key"]
            spec = output_specs.get((col, key))
            if spec is None:
                continue
            spec["transform"].accumulate(spec["accumulator"], t, d, summary)

    result: dict[str, Any] = {}
    for spec in output_specs.values():
        output_data = spec["transform"].finalize(spec["accumulator"])
        if output_data is not None:
            key = spec["key"]
            if key not in result or output_data.get("timestamp"):
                result[key] = output_data
    return result


def _valid_sections() -> set[str]:
    from ..collectors import registry
    return registry.valid_sections()


def _section_to_collector(section: str) -> CollectorDef | None:
    from ..collectors import registry
    return registry.by_section(section)


def _extract_section_from_raw(raw_monitor: dict[str, Any], section: str) -> dict[str, Any] | None:
    """从 raw monitor data 中提取单个 section 的字段子集（registry 驱动）。"""
    from ..collectors import registry
    keys = registry.section_output_keys(section)
    result = {}
    for key in keys:
        if key in raw_monitor:
            result[key] = raw_monitor[key]
    return result if result else None


def build_sectioned_from_raw(raw_monitor: dict[str, Any], sections: list[str]) -> dict[str, Any]:
    """将 raw monitor data 按 sections 分组，返回含 data.sections 和旧顶层字段的兼容格式。

    原则：只增不删。旧顶层字段（job_cpu 等）全部保留，同时新增 data.sections。

    Args:
        raw_monitor: adapt_raw_to_monitor_data 的完整输出
        sections: 请求的 section 名称列表

    Returns:
        兼容格式的字典，同时包含旧顶层字段和 data.sections
    """
    sectioned = {}
    for s in sections:
        if s not in _valid_sections():
            continue
        data = _extract_section_from_raw(raw_monitor, s)
        if data is not None:
            sectioned[s] = data

    # 构建兼容响应：保留所有旧顶层字段 + 新增 data.sections
    result = {**raw_monitor}  # 保留所有旧字段
    if sectioned:
        result["sections"] = sectioned
    return result


def _build_section_from_timeseries(
    records: list[dict[str, Any]], section: str, interval: str | None = None
) -> dict[str, Any] | None:
    """从 timeseries records 构建单个 section 的数据结构。

    按 COLLECTOR_REGISTRY 的 section → metric 映射提取数据,
    每个 section 的输出结构与 raw 路径保持一致。

    Args:
        records: TAP timeseries 返回的 records 列表，每条含 {metric, label, timestamp, value}
        section: section 名称
        interval: 时间聚合间隔（仅用于文档）

    Returns:
        该 section 对应的 monitor data 字典，无数据时返回 None
    """
    collector_def = _section_to_collector(section)
    if collector_def is None:
        return None
    metric = collector_def["metric"]

    if section == "resources":
        metric_names = [m.strip() for m in metric.split(",")]
        cpu_records = _extract_timeseries_metric(records, metric_names[0])
        mem_records = _extract_timeseries_metric(records, metric_names[1])

        cpu_timestamps = [r["timestamp"] for r in cpu_records if "timestamp" in r]
        cpu_values = [r["value"] for r in cpu_records if "value" in r]
        cpu_hosts = list(dict.fromkeys(
            r["label"] for r in cpu_records if r.get("label")
        ))

        mem_timestamps = [r["timestamp"] for r in mem_records if "timestamp" in r]
        # 聚合后的 mem 仍为 KiB；与 raw 路径一致输出字节，并保留空桶。
        mem_values = [
            r["value"] * 1024 if r["value"] is not None else None
            for r in mem_records if "value" in r
        ]

        if not cpu_timestamps and not mem_timestamps:
            return None

        return {
            "job_cpu": {
                "timestamp": cpu_timestamps,
                "value": cpu_values,
                "hostname": cpu_hosts,
                "jobinfo": [],
            },
            "job_mem": {
                "timestamp": mem_timestamps,
                "value": mem_values,
            },
        }

    elif section == "fileio":
        metric_names = [m.strip() for m in metric.split(",")]
        read_records = _extract_timeseries_metric(records, metric_names[0])
        write_records = _extract_timeseries_metric(records, metric_names[1])
        io_timestamps = [r["timestamp"] for r in read_records if "timestamp" in r]
        read_values = [r["value"] for r in read_records if "value" in r]
        write_values = [r["value"] for r in write_records if "value" in r]

        if not io_timestamps and not read_values and not write_values:
            return None

        return {
            "job_io": {
                "timestamp": io_timestamps,
                "value": {
                    "read_speed": read_values,
                    "write_speed": write_values,
                    "paths": [],
                    "fileIO": {},
                    "fileMeta": {},
                    "processes": {},
                },
            },
        }

    elif section == "fsmetadata":
        fsmeta_records = _extract_timeseries_metric(records, metric)
        timestamps = [r["timestamp"] for r in fsmeta_records if "timestamp" in r]
        values = [r["value"] for r in fsmeta_records if "value" in r]

        if not timestamps and not values:
            return None

        return {
            "job_fsmeta": {
                "timestamp": timestamps,
                "value": {
                    "ops_rate": values,
                    "ops_total": [],
                    "ops": {},
                    "latency_hist": {},
                    "processes": {},
                },
            },
        }

    elif section == "network":
        net_records = _extract_timeseries_metric(records, metric)
        net_timestamps = []
        net_send = []
        net_recv = []
        for r in net_records:
            ts = r.get("timestamp")
            if ts:
                net_timestamps.append(ts)
            val = r.get("value")
            if isinstance(val, dict):
                net_send.append(val.get("send_rate", 0))
                net_recv.append(val.get("recv_rate", 0))
            elif isinstance(val, (int, float)):
                label = str(r.get("label", "")).lower()
                if "send" in label:
                    net_send.append(val)
                elif "recv" in label:
                    net_recv.append(val)

        if not net_timestamps and not net_send and not net_recv:
            return None

        return {
            "job_net": {
                "timestamp": net_timestamps,
                "value": {"send_rate": net_send, "recv_rate": net_recv},
            },
        }

    elif section == "gpu":
        gpu_records = [r for r in records if r.get("metric", "").startswith("gpu_")]
        if not gpu_records:
            return None

        timestamps = list(dict.fromkeys(
            r["timestamp"] for r in gpu_records if "timestamp" in r
        ))
        return {
            "job_gpu": {
                "timestamp": timestamps,
                "_note": (
                    "Timeseries GPU data is limited. "
                    "Use raw query (omit interval) for full GPU summary/devices details."
                ),
                "_records": gpu_records,
            },
        }

    return None


def adapt_timeseries_to_sectioned_data(
    tap_resp: dict[str, Any],
    sections: list[str],
    interval: str | None = None,
) -> dict[str, Any]:
    """将 TAP timeseries 响应按 sections 分组，返回含 data.sections 和旧顶层字段的兼容格式。

    原则：只增不删。旧顶层字段（job_cpu 等）从 timeseries 数据构建并保留，
    同时新增 data.sections 供新前端使用。

    Args:
        tap_resp: TAP /data/timeseries 的合并后响应
        sections: 请求的 section 名称列表
        interval: 时间聚合间隔

    Returns:
        兼容格式字典，同时包含旧顶层字段和 data.sections。
        无数据时返回空字典 {}。
    """
    data = tap_resp.get("data") or {}
    records = data.get("records") or []

    sectioned = {}
    merged_top = {}

    for s in sections:
        if s not in _valid_sections():
            continue
        section_data = _build_section_from_timeseries(records, s, interval)
        if section_data is not None:
            sectioned[s] = section_data
            # 同时合并到顶层兼容字段
            merged_top.update(section_data)

    if not sectioned:
        return {}

    # 构建响应：旧顶层字段 + data.sections
    result = {**merged_top}
    result["sections"] = sectioned
    return result


def get_section_metrics(sections: list[str]) -> str:
    """将 section 名称列表转换为 TAP timeseries metric 字符串（逗号分隔）。

    按 COLLECTOR_REGISTRY 的 section → metric 映射查找。

    Args:
        sections: section 名称列表

    Returns:
        逗号分隔的 metric 字符串，如 "cpu,mem,io_bytes"
    """
    metrics = []
    for s in sections:
        collector_def = _section_to_collector(s)
        if collector_def:
            metrics.append(collector_def["metric"])
    return ",".join(metrics)
