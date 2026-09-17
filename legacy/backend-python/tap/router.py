"""TAP 多 tag 路由 — 按集群 tag 分发查询并合并结果。

condor 多 schedd / slurm 单集群的 tag 路由逻辑；调用 tap/client.py 的
单次 HTTP 查询函数，合并 per-tag 响应。
"""
from __future__ import annotations

import logging
import json
import time
from hashlib import sha256
from pydantic import BaseModel, ConfigDict, Field, ValidationError
from .collector_selection import selected_collectors
from .presence import PresenceEnvelope, PresenceError
from .monitoring_time import monitoring_time
from typing import Any, Dict, List, Optional

from ..clusters.resolver import ClusterConfig, resolve_tags
from .client import (
    tap_query_raw,
    tap_query_summary,
    tap_query_timeseries,
)

logger = logging.getLogger(__name__)


class RawCollectorCursor(BaseModel):
    model_config = ConfigDict(frozen=True, extra="forbid")
    scope: str
    collector: str
    cursor: str = ""
    expires: float = Field(default_factory=lambda: time.time() + 300)


def _merge_timeseries_responses(responses: List[Dict[str, Any]]) -> Dict[str, Any]:
    """
    合并多个 per-tag timeseries 响应为一个。
    v1.1 新格式: data.records[] 每条是 {metric, label, timestamp, value}
    """
    merged_records = []
    merged_stats = {}
    for resp in responses:
        data = resp.get("data", {})
        merged_records.extend(data.get("records", []))
        stats = data.get("stats", {})
        for metric_name, stat in stats.items():
            if metric_name not in merged_stats:
                merged_stats[metric_name] = dict(stat)
            else:
                for k, v in stat.items():
                    if k.startswith("global_max") or k.endswith("_max"):
                        merged_stats[metric_name][k] = max(
                            merged_stats[metric_name].get(k, v), v
                        )
    return {
        "code": 0,
        "message": "success",
        "data": {
            "records": merged_records,
            "stats": merged_stats,
        },
    }


def tap_query_timeseries_by_cluster(
    config: ClusterConfig,
    cluster_name: str,
    job: str,
    metric: str,
    interval: str,
    from_time: str,
    to_time: str | None = None,
    by: str | None = None,
    agg: str = "avg",
    user_groups: Optional[List[str]] = None,
) -> Dict[str, Any]:
    tags = resolve_tags(config, user_groups)
    responses = []
    # Slurm 集群直接用 cluster_name（不加 tag 后缀），与 TAP 数据存储格式一致
    if config.type == "slurm":
        tags = tags[:1]  # Slurm 只查一次，所有 tag 共享同一 cluster_name
    for tag in tags:
        try:
            resp = tap_query_timeseries(
                cluster=cluster_name if config.type == "slurm" else f"{cluster_name}:{tag}",
                job=job,
                metric=metric,
                interval=interval,
                from_time=from_time,
                to_time=to_time,
                by=by,
                agg=agg,
            )
            if resp.get("code") == 0:
                responses.append(resp)
        except Exception as e:
            logger.warning(f"TAP timeseries query failed on tag '{tag}': {e}")
    return _merge_timeseries_responses(responses)


def tap_query_raw_by_cluster(
    config: ClusterConfig,
    cluster_name: str,
    job: str,
    from_time: str | None = None,
    to_time: str | None = None,
    collector: str | None = None,
    fields: str | None = None,
    size: int = 10000,
    full_range: bool = False,
    cursor: str | None = None,
    flatten: bool = True,
    user_groups: Optional[List[str]] = None,
) -> Dict[str, Any]:
    tags = resolve_tags(config, user_groups)
    # Slurm 集群直接用 cluster_name（不加 tag 后缀），与 TAP 数据存储格式一致
    if config.type == "slurm":
        cluster_param = cluster_name
    else:
        cluster_param = ",".join(f"{cluster_name}:{tag}" for tag in tags)
    collectors = selected_collectors(collector)
    scope = sha256(json.dumps([cluster_param, job, from_time, to_time, collectors, fields, flatten, full_range]).encode()).hexdigest()
    start = 0
    upstream_cursor = ""
    if cursor:
        try:
            decoded = RawCollectorCursor.model_validate_json(cursor)
        except ValidationError:
            return {"code": 400, "message": "cursor expired; refresh required"}
        if decoded.scope != scope or decoded.collector not in collectors or decoded.expires <= time.time():
            return {"code": 400, "message": "cursor scope changed; refresh required"}
        start = collectors.index(decoded.collector)
        upstream_cursor = decoded.cursor
    records = []
    next_cursor = ""
    budget = min(size, 10000)
    for index in range(start, len(collectors)):
        name = collectors[index]
        response = tap_query_raw(
            cluster=cluster_param, job=job, from_time=from_time, to_time=to_time,
            collector=name, fields=fields, size=budget - len(records),
            full_range=full_range, cursor=upstream_cursor, flatten=flatten,
        )
        if response.get("code") != 0:
            return response
        data = response.get("data") or {}
        rows = data.get("records") or []
        if any(row.get("collector") not in collectors or row.get("collector") != name for row in rows):
            return {"code": 502, "message": "TAP collector mismatch"}
        records.extend(rows)
        pagination = data.get("pagination") or (response.get("meta") or {}).get("pagination") or {}
        if pagination.get("has_more"):
            upstream = pagination.get("next_cursor")
            if not upstream or upstream == upstream_cursor:
                return {"code": 502, "message": "TAP pagination cursor missing or stalled"}
            next_cursor = RawCollectorCursor(scope=scope, collector=name, cursor=upstream).model_dump_json()
            break
        upstream_cursor = ""
        if len(records) >= budget and index + 1 < len(collectors):
            next_cursor = RawCollectorCursor(scope=scope, collector=collectors[index + 1]).model_dump_json()
            break
    pagination = {"has_more": bool(next_cursor), "next_cursor": next_cursor, "returned": len(records)}
    return {"code": 0, "message": "success", "data": {"records": records, "pagination": pagination},
            "meta": {"pagination": pagination}}


def tap_query_summary_by_cluster(
    config: ClusterConfig,
    cluster_name: str,
    job: str,
    collectors: str | None = None,
    user_groups: Optional[List[str]] = None,
) -> Dict[str, Any]:
    # /data/summary 仅支持单集群，直接用 cluster_name 查询全部 tag 数据
    return tap_query_summary(
        cluster=cluster_name,
        job=job,
        collectors=collectors,
    )


def tap_check_job_by_cluster(
    config: ClusterConfig,
    job: str,
    user_groups: Optional[List[str]] = None,
    cluster_name: str | None = None
) -> Dict[str, Any]:
    """按 tag 路由检查作业监控数据是否存在，合并多 tag 结果。"""
    tags = resolve_tags(config, user_groups)
    exists = False
    new_io_ready = bool(tags)
    max_count = 0
    for tag in dict.fromkeys(tags[:1] if config.type == "slurm" else tags):
        try:
            counts: dict[str, int] = {}
            for collector in selected_collectors(None):
                response = tap_query_raw(
                    cluster=(cluster_name or config.name) if config.type == "slurm" else f"{cluster_name or config.name}:{tag}",
                    job=job, collector=collector, size=1, full_range=True,
                    flatten=False, fields="data.job_id",
                )
                if response.get("code") != 0:
                    return response
                parsed = PresenceEnvelope.model_validate(response)
                counts[collector] = parsed.count_for(collector)
            new_io_ready = new_io_ready and counts.get("new_io_usage", 0) > 0
            count = sum(counts.values())
            exists = exists or count > 0
            max_count = max(max_count, count)
        except (ValidationError, PresenceError):
            return {"code": 502, "message": "invalid collector presence response"}
        except Exception as e:
            logger.warning(f"TAP check-job failed on tag '{tag}': {e}")
            return {"code": 502, "message": "collector presence query failed"}
    return {
        "code": 0,
        "message": "success",
        "data": {
            "exists": exists,
            "new_io_ready": new_io_ready,
            "count": max_count,
            "job_id": job,
            "time": monitoring_time(
                cluster_name or config.name, job,
                [None] if config.type == "slurm" else list(dict.fromkeys(tags)),
            ) if exists else {},
        },
    }
