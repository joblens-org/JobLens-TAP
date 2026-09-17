"""作业查询服务：缓存 + 筛选 + 排序 + 分页 + 可见性判定。

condor/slurm restd 均不支持服务端分页排序，故在 service 层统一实现。
进程内 TTL 缓存以 (cluster, username, groups) 为 key 缓存汇聚后的全量作业。
"""
from __future__ import annotations

import logging
from functools import partial
import anyio
from typing import Optional

from ..clusters.resolver import ClusterConfig
from ..config import get_job_query_cache_ttl, get_visibility_cache_ttl
from ..db import get_db
from .job_query import (
    JobQueryCache,
    VisibilityCache,
    build_cache_key,
    compute_stats,
    filter_jobs,
    paginate,
    sort_jobs,
)
from ..schedulers import get_provider

logger = logging.getLogger(__name__)

_JOB_QUERY_CACHE = JobQueryCache(ttl_seconds=get_job_query_cache_ttl())

# 可见性正结果缓存：只在本地无记录、必须询问调度器时生效（见下方函数注释）。
_VISIBILITY_CACHE = VisibilityCache(positive_ttl_seconds=get_visibility_cache_ttl())


async def query_jobs(
    *,
    config: ClusterConfig,
    username: str,
    groups_list: list[str],
    cluster_name: str,
    page: int,
    limit: int,
    sort_by: str,
    sort_order: str,
    status: Optional[str],
    service_node: Optional[str],
    job_id: Optional[str],
    work_node: Optional[str],
    submit_time_start: Optional[str],
    submit_time_end: Optional[str],
    start_time_start: Optional[str],
    start_time_end: Optional[str],
    force_refresh: bool,
) -> dict[str, object]:
    """查询用户作业（缓存 + 服务端筛选/排序/分页）。

    返回 {"joblist", "total", "stats", "partial"?}。
    config.type 非法时抛 ValueError（端点转 500）。
    """
    if config.type not in ("condor", "slurm"):
        raise ValueError(f"Unsupported cluster type '{config.type}' for cluster '{cluster_name}'.")

    cache_key = build_cache_key(cluster_name, username, groups_list)
    cached = None if force_refresh else _JOB_QUERY_CACHE.get(cache_key)

    if cached is not None:
        all_jobs = cached["jobs"]
        partial = cached["partial"]
    else:
        result = await get_provider(config).get_user_jobs(config, username, groups_list)
        jobs_value = result.get("jobs", [])
        all_jobs = jobs_value if isinstance(jobs_value, list) else []
        partial = bool(result.get("partial", False))
        _JOB_QUERY_CACHE.set(cache_key, {"jobs": all_jobs, "partial": partial})

    filtered = filter_jobs(
        all_jobs,
        status=status,
        service_node=service_node,
        user_group=None,
        job_id=job_id,
        work_node=work_node,
        submit_time_start=submit_time_start,
        submit_time_end=submit_time_end,
        start_time_start=start_time_start,
        start_time_end=start_time_end,
    )
    stats = compute_stats(filtered)
    ordered = sort_jobs(filtered, sort_by=sort_by, sort_order=sort_order)
    paginated_jobs = paginate(ordered, page=page, limit=limit)

    logger.info("Get user %s %s/%s jobs (page %s)", username, len(filtered), len(all_jobs), page)

    response_data: dict[str, object] = {
        "joblist": paginated_jobs,
        "total": len(filtered),
        "stats": stats,
    }
    if partial:
        response_data["partial"] = True
    return response_data


async def job_visible_to_user(
    config: ClusterConfig,
    username: str,
    jobid: str,
    cluster_name: str | None,
    user_groups_list: list[str],
    user_groups_str: str | None,
) -> bool:
    """作业对用户可见 = 调度器中存在 或 有历史监控记录。

    先查本地历史记录并短路：判定是「或」，命中记录时调度器的答案无法改变
    结果，因此可免去一次同步 RESTD 往返（实测 ~640 ms/请求，占 1h 窗口墙钟
    54.5%）。仅当本地无记录时才询问调度器，并对该支路做短 TTL 正缓存 +
    单飞，见 ``VisibilityCache``。
    """
    if config.type not in ("condor", "slurm"):
        raise ValueError(f"Unsupported cluster type '{config.type}'")
    db = get_db()
    record = await anyio.to_thread.run_sync(partial(
        db.get_record_by_username_and_job_id,
        username, jobid, cluster_name=cluster_name, user_groups=user_groups_str,
    ))
    if record is not None:
        return True
    cache_key = (
        f"{cluster_name or ''}|{username}|{jobid}|"
        f"{','.join(sorted(user_groups_list))}"
    )

    async def _load_from_scheduler() -> bool:
        return bool(
            await get_provider(config).job_exists(
                config, username, jobid, user_groups_list
            )
        )

    return await _VISIBILITY_CACHE.lookup(cache_key, _load_from_scheduler)


async def job_exists(
    config: ClusterConfig, username: str, jobid: str, user_groups_list: list[str]
) -> list[dict[str, object]]:
    """检查作业是否存在（委托 provider）。"""
    if config.type not in ("condor", "slurm"):
        raise ValueError(f"Unsupported cluster type '{config.type}'")
    return await get_provider(config).job_exists(config, username, jobid, user_groups_list)
