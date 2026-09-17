"""监控数据查询服务：TAP 3 路径分派（timeseries / raw-sectioned / raw）。

按 sections/interval/since/cursor/limit 组合分派：
- sections + interval → timeseries 聚合路径
- sections（无 interval）→ raw 查询 + section 过滤
- 默认 → raw 全量（旧格式兼容）
委托 tap 包查询与适配，应用 delta since 过滤与分页封装。
返回含 status/msg/data 的领域结果，由端点直接作为响应体。
"""
from __future__ import annotations

import logging

from ..tap.cursor import (
    build_paginated_response,
    decode_joblens_cursor,
    filter_monitor_data_by_since,
)
from ..tap.router import tap_query_raw_by_cluster, tap_query_timeseries_by_cluster
from ..tap.transforms import (
    adapt_raw_to_monitor_data,
    adapt_timeseries_to_sectioned_data,
    build_sectioned_from_raw,
    get_section_metrics,
)
from ..clusters.resolver import ClusterConfig
from ..collectors import COLLECTOR_REGISTRY

logger = logging.getLogger(__name__)


def _is_tap_cursor_error(tap_resp: dict[str, object]) -> bool:
    """检测 TAP 错误是否由无效/过期 cursor 引起。"""
    message = str(tap_resp.get("message", "")).lower()
    return "cursor" in message


async def get_monitor_data(
    *,
    config: ClusterConfig,
    cluster_name: str,
    jobid: str,
    start_time: str,
    end_time: str | None,
    sections: list[str] | None,
    interval: str | None,
    since: str | None,
    cursor: str | None,
    limit: object,
    user_groups_list: list[str],
) -> dict[str, object]:
    """按参数组合分派到 timeseries / raw-sectioned / raw 路径，返回 {status,msg,data}。"""
    tap_cursor: str | None = None
    has_pagination = bool(
        cursor is not None
        or (limit is not None and isinstance(limit, (int, float)) and limit > 0)
    )

    if cursor:
        decoded = decode_joblens_cursor(cursor)
        if decoded is None:
            return {
                "status": "200",
                "msg": "Cursor expired, full refresh required",
                "data": {"require_full_refresh": True},
            }
        tap_cursor = decoded.get("tc")

    size = int(limit) if limit is not None and isinstance(limit, (int, float)) and limit > 0 else 10000

    # ===== 路径 1：sections + interval → 时序聚合路径 =====
    if sections and interval:
        logger.info(
            f"Query TAP timeseries for job {jobid}, cluster: {cluster_name}, "
            f"sections: {sections}, interval: {interval}, "
            f"time: {start_time} ~ {end_time}"
        )

        metrics = get_section_metrics(sections)
        timeseries_resp = tap_query_timeseries_by_cluster(
            config=config,
            cluster_name=cluster_name,
            job=jobid,
            metric=metrics,
            interval=interval,
            from_time=start_time,
            to_time=end_time,
            user_groups=user_groups_list,
        )

        if timeseries_resp.get("code") != 0:
            return {
                "status": "500",
                "msg": timeseries_resp.get("message", "TAP timeseries query failed"),
                "data": None,
            }

        monitor_data = adapt_timeseries_to_sectioned_data(
            timeseries_resp, sections, interval
        )

        if not monitor_data or not monitor_data.get("sections"):
            logger.debug(f"No timeseries data found for job {jobid}")
            return {
                "status": "404",
                "msg": "The usage of job resources has not been collected yet",
                "data": None,
            }

        if since:
            monitor_data = filter_monitor_data_by_since(monitor_data, since)

        return {
            "status": "200",
            "msg": "Get job monitor data success",
            "data": monitor_data,
        }

    # ===== 路径 2：sections 但无 interval → raw 查询 + section 过滤 =====
    if sections:
        logger.info(
            f"Query TAP raw (sectioned) for job {jobid}, cluster: {cluster_name}, "
            f"sections: {sections}, time: {start_time} ~ {end_time}"
        )

        tap_resp = tap_query_raw_by_cluster(
            config=config,
            cluster_name=cluster_name,
            job=jobid,
            from_time=start_time,
            to_time=end_time,
            flatten=False,
            fields=(
                "data.summary,data.job_total,data.job_latency,"
                "data.files,data.processes,data.job_ops,data.job_metadata_ops_total,"
                "data.job_metadata_ops_rate"
            ),
            size=size,
            cursor=tap_cursor or "",
            user_groups=user_groups_list,
        )

        if tap_resp.get("code") != 0:
            if cursor and _is_tap_cursor_error(tap_resp):
                return {
                    "status": "200",
                    "msg": "Cursor expired, full refresh required",
                    "data": {"require_full_refresh": True},
                }
            return {
                "status": "500",
                "msg": tap_resp.get("message", "TAP query failed"),
                "data": None,
            }

        raw_monitor = adapt_raw_to_monitor_data(tap_resp)
        monitor_data = build_sectioned_from_raw(raw_monitor, sections)

        if since:
            monitor_data = filter_monitor_data_by_since(monitor_data, since)

        if has_pagination:
            monitor_data = build_paginated_response(monitor_data, tap_resp)

        _has_monitor_data = any(
            monitor_data.get(out["key"], {}).get("timestamp")
            for cd in COLLECTOR_REGISTRY.values()
            for out in cd["outputs"]
        )
        if not _has_monitor_data:
            logger.debug(f"No monitor data found for job {jobid}")
            return {
                "status": "404",
                "msg": "The usage of job resources has not been collected yet",
                "data": None,
            }

        return {
            "status": "200",
            "msg": "Get job monitor data success",
            "data": monitor_data,
        }

    # ===== 路径 3（默认）：旧格式请求，行为完全不变（无新字段时） =====
    logger.info(f"Query TAP raw for job {jobid}, cluster: {cluster_name}, "
                f"time: {start_time} ~ {end_time}")

    tap_resp = tap_query_raw_by_cluster(
        config=config,
        cluster_name=cluster_name,
        job=jobid,
        from_time=start_time,
        to_time=end_time,
        flatten=False,
        fields=(
            "data.summary,data.job_total,data.job_latency,"
            "data.files,data.processes,data.job_ops,data.job_metadata_ops_total,"
            "data.job_metadata_ops_rate"
        ),
        size=size,
        cursor=tap_cursor or "",
        user_groups=user_groups_list,
    )

    if tap_resp.get("code") != 0:
        if cursor and _is_tap_cursor_error(tap_resp):
            return {
                "status": "200",
                "msg": "Cursor expired, full refresh required",
                "data": {"require_full_refresh": True},
            }
        return {
            "status": "500",
            "msg": tap_resp.get("message", "TAP query failed"),
            "data": None,
        }

    monitor_data = adapt_raw_to_monitor_data(tap_resp)

    if since:
        monitor_data = filter_monitor_data_by_since(monitor_data, since)

    if has_pagination:
        monitor_data = build_paginated_response(monitor_data, tap_resp)

    _has_monitor_data = any(
        monitor_data.get(out["key"], {}).get("timestamp")
        for cd in COLLECTOR_REGISTRY.values()
        for out in cd["outputs"]
    )
    if not _has_monitor_data:
        logger.debug(f"No monitor data found for job {jobid}")
        return {
            "status": "404",
            "msg": "The usage of job resources has not been collected yet",
            "data": None,
        }

    return {
        "status": "200",
        "msg": "Get job monitor data success",
        "data": monitor_data,
    }
