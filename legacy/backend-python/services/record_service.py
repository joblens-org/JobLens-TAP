"""监控历史记录服务：幂等添加、是否已记录、用户记录列表。

作业停止后仍可回看历史。admin 可代查/代记他人作业（owner 取 tgt_username）。
"""
from __future__ import annotations

import logging

from ..db import get_db

logger = logging.getLogger(__name__)


def add_monitor_record(
    *,
    username: str,
    is_admin: bool,
    job_info: dict[str, object],
    tgt_username: str,
    cluster_name: str,
    user_groups_list: list[str],
) -> dict[str, object]:
    """幂等添加监控记录。已存在返回 {"created": False}，否则新增返回 {"created": True}。"""
    db = get_db()
    user_groups_str = ",".join(user_groups_list) if user_groups_list else None

    owner = tgt_username if (is_admin and tgt_username) else username
    job_id = str(job_info["jobId"])
    record_exist = db.get_record_by_username_and_job_id(
        owner, job_id, cluster_name=cluster_name, user_groups=user_groups_str
    )
    if record_exist:
        logger.info("User %s's job %s has been recorded", owner, job_id)
        return {"created": False}

    job_info["cluster_name"] = cluster_name
    job_info["user_groups"] = user_groups_str if user_groups_str else ""
    # Slurm PENDING 作业没有节点信息，nodeIp 允许为空
    if "nodeIp" not in job_info:
        job_info["nodeIp"] = ""
    record_id = db.add_record(job_info)
    logger.info("Record added for %s's job:%s, record_id:%s", owner, job_id, record_id)
    return {"created": True, "record_id": record_id}


def is_job_recorded(
    username: str, job_id: str, cluster_name: str, user_groups: str | None
) -> bool:
    """作业是否已有监控历史记录（按 owner 过滤，防跨用户枚举）。"""
    db = get_db()
    records = db.get_record_by_job_id(
        job_id, owner=username, cluster_name=cluster_name, user_groups=user_groups
    )
    return bool(records)


def get_user_records(
    username: str, is_admin: bool, tgt_username: str, user_groups: str | None
) -> list[dict[str, object]]:
    """获取用户监控记录列表。admin 可代查 tgt_username。"""
    query_user = tgt_username if (is_admin and tgt_username) else username
    db = get_db()
    records = db.get_user_records(query_user, user_groups=user_groups)
    logger.info("Retrieve %s records for user %s", len(records), query_user)
    return records
