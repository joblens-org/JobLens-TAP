"""TAP cursor / delta / 分页工具。

JobLens 不透明 cursor 编解码、since 增量过滤、TAP 分页元数据提取与封装。
纯函数，无 HTTP 依赖。
"""
from __future__ import annotations

import base64
import json as _json
import logging
from datetime import datetime, timezone
from typing import Any

logger = logging.getLogger(__name__)


def encode_joblens_cursor(tap_cursor: str | None) -> str:
    """将 TAP cursor 包装为 JobLens 拥有的不透明 cursor。

    使用 base64 编码内部 JSON，避免直接暴露 TAP 内部格式。
    客户端应将此值原样传给下次请求的 cursor 字段。

    Args:
        tap_cursor: TAP 返回的原始 cursor（可为 None）

    Returns:
        base64 编码的 JobLens cursor 字符串
    """
    payload: dict[str, Any] = {"v": 1, "tc": tap_cursor}
    return base64.urlsafe_b64encode(_json.dumps(payload).encode()).decode().rstrip("=")


def decode_joblens_cursor(cursor: str) -> dict[str, Any] | None:
    """解码 JobLens cursor。无效或过期时返回 None。

    解码失败（格式错误、版本不匹配、base64 损坏）一律返回 None，
    由调用方统一返回 require_full_refresh 信号。

    Args:
        cursor: 客户端传入的 cursor 字符串

    Returns:
        解码后的 payload 字典，含 "tc" (tap_cursor) 等字段；无效时返回 None
    """
    try:
        # 补齐 base64 padding
        padding = 4 - len(cursor) % 4
        if padding != 4:
            cursor += "=" * padding
        payload = _json.loads(base64.urlsafe_b64decode(cursor.encode()).decode())
        if not isinstance(payload, dict) or payload.get("v") != 1:
            return None
        return payload
    except Exception:
        return None


def _parse_iso_timestamp(ts: str) -> datetime | None:
    """安全解析 ISO 8601 时间戳字符串，始终返回 aware UTC datetime。

    确保所有解析结果可直接比较，避免 aware/naive datetime 混合比较的 TypeError。

    支持格式：
        "2026-05-03T09:00:00Z"       → UTC aware
        "2026-05-03T09:00:00+00:00"  → UTC aware
        "2026-05-03T09:00:00+08:00"  → 转换为 UTC aware
        "2024-01-15T10:00:00"        → 视为 UTC，返回 aware

    Args:
        ts: ISO 8601 格式的时间戳字符串

    Returns:
        aware UTC datetime 对象，无法解析时返回 None
    """
    if not ts or not isinstance(ts, str):
        return None
    try:
        s = ts.replace("Z", "+00:00")
        dt = datetime.fromisoformat(s)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone.utc)
        else:
            dt = dt.astimezone(timezone.utc)
        return dt
    except (ValueError, TypeError):
        return None


def _filter_timeseries_section(metric: dict[str, Any], since_dt: datetime) -> dict[str, Any]:
    """对单个 metric 字典应用 since 时间过滤。

    过滤 metric["timestamp"] 和 metric["value"] 中对应位置的数据点。
    不会修改传入的原始 metric 字典。

    Args:
        metric: 含 timestamp 和 value 的指标字典
        since_dt: 过滤起点时间

    Returns:
        过滤后的指标字典（新对象）
    """
    timestamps = metric.get("timestamp", [])
    if not timestamps:
        return dict(metric)

    indices: list[int] = []
    for i, ts in enumerate(timestamps):
        ts_dt = _parse_iso_timestamp(str(ts))
        if ts_dt is not None and ts_dt >= since_dt:
            indices.append(i)

    new_metric: dict[str, Any] = {}
    # 拷贝非 value/timestamp 的字段
    for k, v in metric.items():
        if k not in ("timestamp", "value"):
            new_metric[k] = v

    if indices:
        new_metric["timestamp"] = [timestamps[i] for i in indices]
        val = metric.get("value")
        if val is not None:
            if isinstance(val, list):
                new_metric["value"] = [val[i] for i in indices if i < len(val)]
            elif isinstance(val, dict):
                new_val: dict[str, Any] = {}
                for vk, vv in val.items():
                    if isinstance(vv, list):
                        new_val[vk] = [vv[i] for i in indices if i < len(vv)]
                    else:
                        new_val[vk] = vv
                new_metric["value"] = new_val
    else:
        new_metric["timestamp"] = []
        val = metric.get("value")
        if val is not None:
            if isinstance(val, list):
                new_metric["value"] = []
            elif isinstance(val, dict):
                new_val: dict[str, Any] = {}
                for vk, vv in val.items():
                    if isinstance(vv, list):
                        new_val[vk] = []
                    else:
                        new_val[vk] = vv
                new_metric["value"] = new_val

    return new_metric


def filter_monitor_data_by_since(
    monitor_data: dict[str, Any], since: str
) -> dict[str, Any]:
    """过滤监控数据，仅保留 since 之后（含）的数据点。

    递归处理 sections 嵌套结构。不会修改传入的原始字典。

    Args:
        monitor_data: adapt_raw_to_monitor_data 或 adapt_timeseries_to_sectioned_data
                      返回的监控数据字典
        since: ISO 8601 时间戳，如 "2024-01-15T11:00:00"

    Returns:
        过滤后的监控数据字典（新对象）
    """
    since_dt = _parse_iso_timestamp(since)
    if since_dt is None:
        # 无法解析 since 时不过滤，保留全部数据
        return monitor_data

    result: dict[str, Any] = {}
    for key, val in list(monitor_data.items()):
        if key == "sections":
            # 递归过滤嵌套 sections
            result["sections"] = {
                sk: filter_monitor_data_by_since(sv, since)
                for sk, sv in val.items()
            }
        elif isinstance(val, dict) and "timestamp" in val:
            result[key] = _filter_timeseries_section(val, since_dt)
        else:
            # 非指标字段（如 jobinfo）原样保留
            result[key] = val
    return result


def extract_tap_pagination(tap_resp: dict[str, Any]) -> dict[str, Any] | None:
    """从 TAP 原始响应中提取分页元数据。

    TAP 响应格式: {code, message, data, meta}
    meta.pagination 包含 {has_more, next_cursor}。

    Args:
        tap_resp: TAP /data/raw 响应的完整 JSON

    Returns:
        {"has_more": bool, "next_cursor": str|null} 或 None
    """
    meta = tap_resp.get("meta", {})
    if not isinstance(meta, dict):
        return None
    pagination = meta.get("pagination")
    if not isinstance(pagination, dict):
        return None
    return {
        "has_more": bool(pagination.get("has_more", False)),
        "next_cursor": pagination.get("next_cursor"),
    }


def build_paginated_response(
    monitor_data: dict[str, Any], tap_resp: dict[str, Any]
) -> dict[str, Any]:
    """在 monitor_data 中附加分页信息（只增不删）。

    仅当 TAP 返回的 meta.pagination 存在时才附加 pagination 字段，
    确保旧客户端完全无感。

    Args:
        monitor_data: 已构建的监控数据字典
        tap_resp: TAP 原始响应（用于提取 meta.pagination）

    Returns:
        附加了 pagination 的监控数据字典
    """
    tap_pagination = extract_tap_pagination(tap_resp)
    if tap_pagination is None:
        # TAP 无分页信息时，不附加 pagination 字段
        return monitor_data

    result = dict(monitor_data)
    result["pagination"] = {
        "has_more": tap_pagination["has_more"],
        "next_cursor": (
            encode_joblens_cursor(tap_pagination["next_cursor"])
            if tap_pagination["has_more"] and tap_pagination["next_cursor"]
            else None
        ),
    }
    return result
