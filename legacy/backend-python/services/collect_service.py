"""采集触发服务：幂等检查 + per-tag 触发 TAP 采集。

触发前检查新 IO 采集是否就绪（幂等），仅历史 CPU 数据不能阻止迁移。否则按 tag 顺序迭代触发，
collectors 参数一次覆盖所有可触发采集器类型（旧 io 不触发）。返回含 status/msg/data 的领域结果。
"""
from __future__ import annotations

import logging

from ..clusters import resolver as cluster_resolver
from ..tap.client import tap_trigger_collect
from ..tap.router import tap_check_job_by_cluster
from ..collectors import trigger_string
from ..api.status import PluginStatus

logger = logging.getLogger(__name__)


def trigger_collect(cluster_name: str, jobid: object, user_groups: list[str]) -> dict[str, object]:
    """触发作业 Metrics 采集（幂等）。返回 {status,msg,data}。"""
    config = cluster_resolver.get_cluster_config(cluster_name)

    try:
        check_resp = tap_check_job_by_cluster(
            config=config,
            job=str(jobid),
            user_groups=user_groups,
            cluster_name=cluster_name,
        )
        if check_resp.get("code") == 0 and check_resp.get("data", {}).get("new_io_ready") is True:
            return {
                "status": PluginStatus.SUCCESS,
                "msg": "already monitoring, collection not re-triggered",
                "data": {
                    "already_monitoring": True,
                    "job_id": jobid,
                    "time_diff": check_resp.get("data", {}).get("time", {}).get("duration_sec"),
                },
            }
    except Exception as check_err:
        logger.warning(
            f"Pre-check tap_check_job_by_cluster failed for job {jobid}, "
            f"falling through to trigger collection: {check_err}"
        )

    tags = cluster_resolver.resolve_tags(config, user_groups)
    collectors = trigger_string()
    success_count = 0
    total_count = len(tags)
    last_error = None
    last_response = None

    for tag in tags:
        try:
            tap_resp = tap_trigger_collect(
                cluster_name=cluster_name,
                cluster_tag=tag,
                job_id=str(jobid),
                collector=collectors,
            )
            last_response = tap_resp
            data_block = tap_resp.get("data", {})
            if data_block.get("status") == "failed":
                last_error = data_block.get("message", "collection failed")
            else:
                success_count += 1
        except Exception as e:
            last_error = str(e)
            logger.error(f"TAP collect failed for {collectors} on tag {tag}: {e}")

    if success_count == 0:
        return {
            "status": PluginStatus.JOB_ADD_ERROR,
            "msg": f"collection failed: {last_error}",
            "data": last_response,
        }

    return {
        "status": PluginStatus.SUCCESS,
        "msg": f"collection triggered ({success_count}/{total_count})",
        "data": last_response.get("data") if last_response else None,
    }
