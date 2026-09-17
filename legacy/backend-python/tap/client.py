"""TAP HTTP 客户端 — 纯 HTTP 调用层。

封装对 JobLens-TAP 微服务的直接 HTTP 调用（GET/POST），不含多 tag 路由与
数据格式转换。多 tag 路由见 tap/router.py，响应适配见 tap/transforms.py。
"""
from __future__ import annotations

import logging
from typing import Any, Dict

import requests

from ..config import get_tap_base_url, get_tap_timeout

logger = logging.getLogger(__name__)


def _get_tap_config() -> tuple[str, int]:
    """获取 TAP 服务配置（base_url, timeout）。"""
    base_url = get_tap_base_url()
    timeout = get_tap_timeout()
    return base_url, timeout


def _tap_get(endpoint: str, params: Dict[str, Any] | None = None) -> Dict[str, Any]:
    """
    GET 调用 TAP 服务，返回原始 JSON。
    TAP 响应格式: {code, message, data, meta}
    """
    import time
    base_url, timeout = _get_tap_config()
    url = f"{base_url}{endpoint}"
    logger.debug("TAP GET request: endpoint=%s", endpoint)
    start_time = time.perf_counter()
    try:
        resp = requests.get(url, params=params, timeout=timeout)
        resp.raise_for_status()
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        data = resp.json()
        code = data.get("code", "N/A")
        logger.debug("TAP GET succeeded: endpoint=%s code=%s duration_ms=%s", endpoint, code, duration_ms)
        return data
    except requests.RequestException as e:
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        logger.error(
            "TAP GET failed: endpoint=%s duration_ms=%s error_type=%s",
            endpoint,
            duration_ms,
            type(e).__name__,
        )
        raise


def _tap_post(endpoint: str, json_data: Dict[str, Any] | None = None) -> Dict[str, Any]:
    """
    POST 调用 TAP 服务，返回原始 JSON。
    """
    import time
    base_url, timeout = _get_tap_config()
    url = f"{base_url}{endpoint}"
    logger.debug("TAP POST request: endpoint=%s", endpoint)
    start_time = time.perf_counter()
    try:
        resp = requests.post(url, json=json_data, timeout=timeout)
        resp.raise_for_status()
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        data = resp.json()
        code = data.get("code", "N/A")
        logger.debug("TAP POST succeeded: endpoint=%s code=%s duration_ms=%s", endpoint, code, duration_ms)
        return data
    except requests.RequestException as e:
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        logger.error(
            "TAP POST failed: endpoint=%s duration_ms=%s error_type=%s",
            endpoint,
            duration_ms,
            type(e).__name__,
        )
        raise


def tap_health() -> Dict[str, Any]:
    """健康检查。"""
    return _tap_get("/health")


def tap_ready() -> Dict[str, Any]:
    """就绪探针（ES 连接状态）。"""
    return _tap_get("/ready")


def tap_query_timeseries(
    cluster: str,
    job: str,
    metric: str,
    interval: str,
    from_time: str,
    to_time: str | None = None,
    by: str | None = None,
    agg: str = "avg",
) -> Dict[str, Any]:
    """
    查询时序聚合数据。
    多 metric 用逗号分隔，如 "cpu,mem"。
    """
    params = {
        "cluster": cluster,
        "job": job,
        "metric": metric,
        "interval": interval,
        "from": from_time,
        "agg": agg,
    }
    if to_time:
        params["to"] = to_time
    if by:
        params["by"] = by
    return _tap_get("/data/timeseries", params)


def tap_query_raw(
    cluster: str,
    job: str,
    from_time: str | None = None,
    to_time: str | None = None,
    collector: str | None = None,
    fields: str | None = None,
    size: int = 10000,
    full_range: bool = False,
    cursor: str | None = None,
    flatten: bool = True,
) -> Dict[str, Any]:
    """查询原始采样数据。

    full_range=True 时自动发现 Job 完整时间范围并返回全部数据，此时 from_time 可选。
    cursor 用于分页（从上一页 pagination.next_cursor 获取）。
    flatten=True（默认）扁平化嵌套结构，False 保留原始嵌套。
    """
    if size > 10000:
        size = 10000
    params = {
        "cluster": cluster,
        "job": job,
        "size": size,
        "flatten": str(flatten).lower(),
    }
    if full_range:
        params["full_range"] = "true"
        if from_time:
            params["from"] = from_time
    elif from_time is not None:
        params["from"] = from_time
    if to_time:
        params["to"] = to_time
    if collector:
        params["collector"] = collector
    if fields:
        params["fields"] = fields
    if cursor:
        params["cursor"] = cursor
    return _tap_get("/data/raw", params)


def tap_query_summary(
    cluster: str,
    job: str,
    collectors: str | None = None,
) -> Dict[str, Any]:
    """查询任务摘要。"""
    params = {"cluster": cluster, "job": job}
    if collectors:
        params["collectors"] = collectors
    return _tap_get("/data/summary", params)


def tap_trigger_collect(
    cluster_name: str,
    cluster_tag: str,
    job_id: str,
    collector: str,
) -> Dict[str, Any]:
    """触发作业 Metrics 采集。"""
    return _tap_post("/collect", {
        "cluster_name": cluster_name,
        "cluster_tag": cluster_tag,
        "job_id": job_id,
        "collector": collector,
    })


def tap_check_job(
    cluster_name: str,
    job_id: str,
    cluster_tag: str | None = None,
) -> Dict[str, Any]:
    """
    检查指定集群中是否存在某个 Job 的监控数据。
    使用 ES _count API 做轻量级查询，不返回文档体。

    v1.1 新增端点，替代 tap_query_summary 判断作业是否被监控。
    """
    params = {"cluster_name": cluster_name, "job_id": job_id}
    if cluster_tag:
        params["cluster_tag"] = cluster_tag
    return _tap_get("/data/check-job", params)
