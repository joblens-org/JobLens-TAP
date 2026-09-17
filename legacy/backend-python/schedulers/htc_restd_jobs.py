from __future__ import annotations

"""
HTCondor RESTD 作业查询适配器。

通过 htcondor-restd HTTP 服务替代 condor_q 命令行，
保持与 htc_jobs.py 完全相同的对外函数签名。
"""
import asyncio
import logging
from datetime import datetime
from typing import List, Optional
from zoneinfo import ZoneInfo

import httpx

from ..clusters.resolver import ClusterConfig, resolve_tags
from ..config import get_htcondor_restd_base_url

logger = logging.getLogger(__name__)

RESTD_TIMEOUT = 10  # 与命令行 sub_command 超时保持一致（秒）


def _safe_int(s) -> int:
    """安全整数转换，失败返回 0。"""
    try:
        return int(s)
    except (ValueError, TypeError):
        return 0


def _convert_job_status(jobstatus: int) -> str:
    """将 HTCondor jobstatus 数字转换为字符串状态。"""
    if jobstatus == 1:
        return "IDLE"
    if jobstatus == 2:
        return "RUNNING"
    if jobstatus == 5:
        return "HOLDING"
    return "OTHER"


def _ts_to_shanghai(ts) -> str:
    """将时间戳转换为上海时区格式字符串。

    Args:
        ts: 时间戳（可以是 int、str 或 None）

    Returns:
        格式为 "YYYY-MM-DD HH:MM:SS" 的字符串，无效输入返回空字符串
    """
    if not ts:
        return ""
    ts_int = _safe_int(ts)
    if ts_int == 0:
        return ""
    date_time = datetime.fromtimestamp(ts_int, ZoneInfo("Asia/Shanghai"))
    return date_time.strftime("%Y-%m-%d %H:%M:%S")


def _escape_classad_str(value: str) -> str:
    """转义 ClassAd constraint 中的字符串值，返回带引号的形式。"""
    escaped = value.replace('"', '\\"')
    return f'"{escaped}"'


def _map_job_classad(classad: dict[str, object], schedd: str) -> dict[str, object]:
    """将 restd ClassAd（小写字段）映射为 JobLens 作业字典（13 键）。"""
    jobstatus_num = _safe_int(classad.get("jobstatus"))
    job_status = _convert_job_status(jobstatus_num)

    # 仅 RUNNING/HOLDING 有 jobStartTime
    if job_status in ("RUNNING", "HOLDING"):
        job_start_time = _ts_to_shanghai(classad.get("jobstartdate"))
    else:
        job_start_time = ""

    # 仅 RUNNING 有 JobNodeList（remotehost）
    if job_status == "RUNNING":
        job_node_list = str(classad.get("remotehost") or "")
    else:
        job_node_list = ""

    # HOLDING 时取 hold_reason
    hold_reason = ""
    if job_status == "HOLDING":
        hold_reason = str(classad.get("holdreason") or "")

    hep_job_type = str(classad.get("hepjob_jobtype") or "")

    return {
        "jobId": f"{_safe_int(classad.get('clusterid'))}.{classad.get('procid', 0)}",
        "jobType": hep_job_type,
        "jobSubmitTime": _ts_to_shanghai(classad.get("qdate")),
        "jobStatus": job_status,
        "jobStartTime": job_start_time,
        "JobNodeList": job_node_list,
        "jobrunos": str(classad.get("hepjob_requestos") or ""),
        "jobtimelimit": "24:00:00",
        "hold_reason": hold_reason,
        "owner": str(classad.get("owner") or ""),
        "HepJob_RealGroup": str(classad.get("hepjob_realgroup") or ""),
        "HepJob_JobType": hep_job_type,
        "schedd": schedd,
    }


def _map_exist_classad(classad: dict[str, object]) -> dict[str, object]:
    """将 restd ClassAd 映射为 job_is_exist 的 6 键 dict（复刻 htc_jobs.py:405-410）。"""
    jobstatus_num = _safe_int(classad.get("jobstatus"))
    job_status = _convert_job_status(jobstatus_num)

    if job_status in ("RUNNING", "HOLDING"):
        job_start_time = _ts_to_shanghai(classad.get("jobstartdate"))
    else:
        job_start_time = ""

    if job_status == "RUNNING":
        job_node_list = str(classad.get("remotehost") or "")
    else:
        job_node_list = ""

    return {
        "jobId": f"{_safe_int(classad.get('clusterid'))}.{classad.get('procid', 0)}",
        "jobSubmitTime": _ts_to_shanghai(classad.get("qdate")),
        "jobStatus": job_status,
        "jobStartTime": job_start_time,
        "JobNodeList": job_node_list,
        "owner": str(classad.get("owner") or ""),
    }


async def get_user_jobs(username: str, schedd: str, pool: str) -> list[dict[str, object]]:
    """在单个 schedd 上查询用户的所有作业（htcondor-restd HTTP 实现）。"""
    params: dict[str, str] = {
        "pool": pool,
        "constraint": f"Owner=={_escape_classad_str(username)}",
        "projection": "Owner,ClusterId,ProcId,HepJob_RealGroup,Qdate,JobStatus,JobStartDate,RemoteHost,HepJob_JobType,HepJob_RequestOS,HoldReason",
    }
    jobs_raw = await _restd_get_jobs(schedd, params)
    result = []
    for job in jobs_raw:
        classad = job.get("classad", {})
        if isinstance(classad, dict):
            result.append(_map_job_classad(classad, schedd))
    logger.info("[htc-restd] get_user_jobs schedd=%s username=%s count=%s", schedd, username, len(result))
    return result


async def job_is_exist(username: str, jobid: str, schedd: str, pool: str) -> list[dict[str, object]]:
    """在单个 schedd 上检查指定作业是否存在（htcondor-restd HTTP 实现）。HTTP 错误直接 raise。"""
    # 强制整数校验 cluster_id/proc_id，防止 ClassAd constraint 注入（CWE-943）
    parts = jobid.split(".")
    if len(parts) != 2:
        raise ValueError(f"Invalid jobid format: {jobid!r}, expected '<cluster>.<proc>'")
    try:
        cluster_id = int(parts[0])
        proc_id = int(parts[1])
    except ValueError as exc:
        raise ValueError(f"Invalid jobid format: {jobid!r}, cluster/proc must be integers") from exc
    logger.info("[htc-restd] job_is_exist ClusterId=%s ProcId=%s schedd=%s", cluster_id, proc_id, schedd)
    params: dict[str, str] = {
        "pool": pool,
        "constraint": (
            f"Owner=={_escape_classad_str(username)}"
            f" && ClusterId=={cluster_id}"
            f" && ProcId=={proc_id}"
        ),
        "projection": "Owner,ClusterId,ProcId,Qdate,JobStatus,JobStartDate,RemoteHost",
    }
    jobs_raw = await _restd_get_jobs(schedd, params)
    result = []
    for job in jobs_raw:
        classad = job.get("classad", {})
        if isinstance(classad, dict):
            result.append(_map_exist_classad(classad))
    logger.info("[htc-restd] job_is_exist finished user=%s jobid=%s result=%s", username, jobid, result)
    return result


async def job_is_exist_multi(
    username: str,
    jobid: str,
    schedds: List[str],
    pool: str,
) -> list[dict[str, object]]:
    """并发在多个 schedd 上查询 job 是否存在。返回合并后的 job 列表（等价命令行 htc_jobs.py:420-437）。"""

    async def query_one(schedd: str) -> list[dict[str, object]]:
        try:
            return await job_is_exist(username, jobid, schedd, pool)
        except Exception as e:
            logger.warning("[htc-restd] job_is_exist failed on %s: %s", schedd, e)
            return []

    results = await asyncio.gather(*[query_one(s) for s in schedds], return_exceptions=True)
    all_jobs: list[dict[str, object]] = []
    for res in results:
        if isinstance(res, list):
            all_jobs.extend(res)
    return all_jobs


async def get_user_jobs_multi(
    username: str,
    schedds: List[str],
    pool: str,
) -> dict[str, object]:
    """并发查询多个 schedd 上的用户作业。返回 {"jobs": [...], "partial": bool, "errors": [...]}。"""

    async def query_one(schedd: str) -> dict[str, object]:
        try:
            jobs = await get_user_jobs(username=username, schedd=schedd, pool=pool)
            return {"schedd": schedd, "jobs": jobs, "error": None}
        except Exception as e:
            logger.error("Query jobs failed on schedd %s: %s", schedd, e)
            return {"schedd": schedd, "jobs": [], "error": str(e)}

    results = await asyncio.gather(*[query_one(s) for s in schedds])

    all_jobs: list[dict[str, object]] = []
    errors: list[dict[str, str]] = []
    partial = False

    for res in results:
        error_value = res.get("error")
        if error_value:
            errors.append({"schedd": str(res.get("schedd", "")), "error": str(error_value)})
            partial = True
        jobs_value = res.get("jobs")
        if isinstance(jobs_value, list):
            for job in jobs_value:
                if isinstance(job, dict):
                    all_jobs.append({str(k): v for k, v in job.items()})

    # 按提交时间倒序排序（复刻 htc_jobs.py:303）
    all_jobs.sort(key=lambda x: str(x.get("jobSubmitTime", "")), reverse=True)

    return {
        "jobs": all_jobs,
        "partial": partial,
        "errors": errors,
    }


async def _restd_get_jobs(schedd: str, params: dict[str, str]) -> list[dict[str, object]]:
    """GET /v1/jobs/{schedd}，返回 job 对象列表。HTTP 错误直接 raise。"""
    base_url = get_htcondor_restd_base_url()
    url = f"{base_url}/v1/jobs/{schedd}"
    async with httpx.AsyncClient(timeout=RESTD_TIMEOUT) as client:
        resp = await client.get(url, params=params)
        resp.raise_for_status()
        return resp.json()


async def _restd_get_job(schedd: str, clusterid: str, procid: str, params: dict[str, str]) -> dict[str, object] | None:
    """GET /v1/jobs/{schedd}/{clusterid}/{procid}。404 返回 None，其他错误 raise。"""
    base_url = get_htcondor_restd_base_url()
    url = f"{base_url}/v1/jobs/{schedd}/{clusterid}/{procid}"
    async with httpx.AsyncClient(timeout=RESTD_TIMEOUT) as client:
        try:
            resp = await client.get(url, params=params)
            if resp.status_code == 404:
                return None
            resp.raise_for_status()
            return resp.json()
        except httpx.HTTPStatusError:
            raise


async def get_user_jobs_by_cluster(
    config: ClusterConfig,
    username: str,
    user_groups: Optional[List[str]] = None,
) -> dict[str, object]:
    """按集群配置查询用户作业（htcondor-restd HTTP 实现）。"""
    if not config.pool:
        raise ValueError("pool is required for htcondor restd cluster query.")
    group_names = user_groups or []
    tags = resolve_tags(config, group_names)
    return await get_user_jobs_multi(
        username=username,
        schedds=tags,
        pool=config.pool,
    )


async def job_is_exist_by_cluster(
    config: ClusterConfig,
    username: str,
    jobid: str,
    user_groups: Optional[List[str]] = None,
) -> list[dict[str, object]]:
    """按集群配置检查作业是否存在（htcondor-restd HTTP 实现）。"""
    if not config.pool:
        raise ValueError("pool is required for htcondor restd job_is_exist query.")
    group_names = user_groups or []
    tags = resolve_tags(config, group_names)
    return await job_is_exist_multi(username, jobid, tags, config.pool)


async def find_condorjob_slot_multi(
    schedds: List[str],
    jobid: str,
    pool: str,
) -> tuple[str, str, str] | None:
    """并发在多个 schedd 上查找 job slot（htcondor-restd HTTP 实现）。"""
    clusterid, procid = jobid.split(".")
    params: dict[str, str] = {
        "pool": pool,
        "projection": "ClusterId,ProcId,JobStatus,RemoteHost",
    }

    async def query_one(schedd: str) -> tuple[str, str, str] | None:
        try:
            job = await _restd_get_job(schedd, clusterid, procid, params)
            if job is None:
                return None
            classad = job.get("classad", {})
            if not isinstance(classad, dict):
                return None
            remotehost = str(classad.get("remotehost") or "")
            if not remotehost:
                return None
            slot, host = remotehost.split("@", 1)
            logger.debug(
                "[htc-restd] find_condorjob_slot_multi: job=%s schedd=%s slot=%s host=%s",
                jobid, schedd, slot, host,
            )
            return (slot, host, schedd)
        except Exception as e:
            logger.warning(
                "[htc-restd] find_condorjob_slot_multi failed on %s for job %s: %s",
                schedd, jobid, e,
            )
            return None

    results = await asyncio.gather(*[query_one(s) for s in schedds], return_exceptions=True)
    for res in results:
        if isinstance(res, tuple):
            return res
    return None
