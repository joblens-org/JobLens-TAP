"""
Slurm 作业查询模块（slurmrestd HTTP 版）。

通过 slurmrestd 只读 REST API 替代 squeue 命令行，
保持与 slurm_jobs.py 完全相同的对外函数签名。

设计要点：
- restd 的 /slurm/v0.0.44/jobs 返回全量作业，客户端按 user_name 过滤
- restd 的 /slurm/ 端点不支持 -M/--cluster（只连 slurm.conf 配的那一个 slurmctld）
  多集群场景需为每个 tag 部署独立 restd 实例，通过 SLURM_RESTD_URL_<TAG> 映射
- 时间字段在 restd JSON 中为 Unix 时间戳（秒），需转为 Asia/Shanghai 字符串
- job_state 为数组（如 ["RUNNING"]），取首元素做状态映射
"""
from __future__ import annotations

import asyncio
import logging
import os
from datetime import datetime
from typing import List, Optional
from zoneinfo import ZoneInfo

import httpx

from ..clusters.resolver import ClusterConfig, resolve_tags
from ..config import get_slurm_restd_base_url

logger = logging.getLogger(__name__)

RESTD_TIMEOUT = 10
API_VERSION = os.environ.get("SLURM_API_VERSION", "v0.0.44")


def _safe_int(s) -> int:
    try:
        return int(s)
    except (ValueError, TypeError):
        return 0


def _ts_to_shanghai(ts) -> str:
    """Unix 时间戳转上海时区字符串，0/无效返回空串。"""
    ts_int = _safe_int(ts)
    if ts_int == 0:
        return ""
    return datetime.fromtimestamp(ts_int, ZoneInfo("Asia/Shanghai")).strftime("%Y-%m-%d %H:%M:%S")


def _map_job_state(states: list[str]) -> str:
    """restd job_state 数组映射为 JobLens 状态（与 slurm_jobs._build_job_dict 一致）。"""
    state = states[0] if states else ""
    if state == "PENDING":
        return "IDLE"
    if state == "RUNNING":
        return "RUNNING"
    if state in ("SUSPENDED", "COMPLETING"):
        return "HOLDING"
    return "OTHER"


def _build_job_dict(job: dict) -> dict:
    """将 restd job 对象映射为 JobLens 作业字典（与 slurm_jobs._build_job_dict 同结构）。"""
    states = job.get("job_state") or []
    job_status = _map_job_state(states)
    submit_time = _ts_to_shanghai(job.get("submit_time"))
    start_time = _ts_to_shanghai(job.get("start_time")) if job_status == "RUNNING" else ""
    node_list = job.get("nodes") or ""
    partition = job.get("partition") or ""
    job_name = job.get("name") or ""
    owner = job.get("user_name") or ""
    account = job.get("account") or ""
    job_id = str(job.get("job_id") or "")

    return {
        "jobId": job_id,
        "jobType": job_name,
        "jobSubmitTime": submit_time,
        "jobStatus": job_status,
        "jobStartTime": start_time,
        "JobNodeList": node_list,
        "jobrunos": partition,
        "jobtimelimit": "24:00:00",
        "hold_reason": "",
        "owner": owner,
        "HepJob_RealGroup": account,
        "HepJob_JobType": job_name,
    }


def _restd_url_for_tag(tag: Optional[str]) -> str:
    """按 tag 解析对应 restd 实例 URL。

    多集群场景：为每个 tag 配置环境变量 SLURM_RESTD_URL_<TAG>（大写）指向该集群的 restd。
    未配置则回退到默认 base url（单集群场景）。
    """
    if tag:
        env_key = f"SLURM_RESTD_URL_{tag.upper()}"
        url = os.environ.get(env_key)
        if url:
            return url.rstrip("/")
    return get_slurm_restd_base_url()


async def _restd_get_jobs_by_user(base_url: str, username: str) -> list[dict]:
    """GET /slurm/<ver>/jobs 并在客户端按 user_name 过滤。"""
    async with httpx.AsyncClient(timeout=RESTD_TIMEOUT) as client:
        resp = await client.get(f"{base_url}/slurm/{API_VERSION}/jobs")
        resp.raise_for_status()
        data = resp.json()
    jobs = data.get("jobs") or []
    return [j for j in jobs if j.get("user_name") == username]


async def _restd_get_job(base_url: str, jobid: str) -> Optional[dict]:
    """GET /slurm/<ver>/job/<id>，404 返回 None。"""
    async with httpx.AsyncClient(timeout=RESTD_TIMEOUT) as client:
        resp = await client.get(f"{base_url}/slurm/{API_VERSION}/job/{jobid}")
        if resp.status_code == 404:
            return None
        resp.raise_for_status()
        data = resp.json()
    jobs = data.get("jobs") or []
    return jobs[0] if jobs else None


async def get_user_jobs(
    username: str,
    slurm_cluster: Optional[str] = (None),
    slurm_conf_path: Optional[str] = None,
) -> list[dict]:
    """查询用户作业（restd 版，签名与 slurm_jobs.get_user_jobs 一致）。"""
    base_url = _restd_url_for_tag(slurm_cluster)
    logger.info("[slurm-restd] get_user_jobs: user=%s tag=%s url=%s", username, slurm_cluster, base_url)
    try:
        jobs = await _restd_get_jobs_by_user(base_url, username)
    except Exception as e:
        logger.error("[slurm-restd] get_user_jobs failed: %s", e)
        raise
    result = [_build_job_dict(j) for j in jobs]
    logger.info("[slurm-restd] Get user %s's %d jobs", username, len(result))
    return result


async def job_is_exist(
    username: str,
    jobid: str,
    slurm_cluster: Optional[str] = None,
    slurm_conf_path: Optional[str] = None,
) -> list[dict]:
    """检查作业是否存在（restd 版，签名与 slurm_jobs.job_is_exist 一致）。"""
    base_url = _restd_url_for_tag(slurm_cluster)
    logger.info("[slurm-restd] job_is_exist: jobid=%s tag=%s url=%s", jobid, slurm_cluster, base_url)
    try:
        job = await _restd_get_job(base_url, jobid)
    except Exception as e:
        logger.error("[slurm-restd] job_is_exist failed: %s", e)
        raise
    if job is None:
        return []
    logger.info("[slurm-restd] job %s exists", jobid)
    return [_build_job_dict(job)]


def get_job_node(
    jobid: str,
    slurm_cluster: Optional[str] = None,
    slurm_conf_path: Optional[str] = None,
) -> Optional[str]:
    """获取作业运行的节点名（同步，restd 版）。"""
    base_url = _restd_url_for_tag(slurm_cluster)
    try:
        with httpx.Client(timeout=RESTD_TIMEOUT) as client:
            resp = client.get(f"{base_url}/slurm/{API_VERSION}/job/{jobid}")
            if resp.status_code == 404:
                return None
            resp.raise_for_status()
            data = resp.json()
    except Exception as e:
        logger.error("[slurm-restd] get_job_node failed: %s", e)
        return None
    jobs = data.get("jobs") or []
    if not jobs:
        return None
    nodes = (jobs[0].get("nodes") or "").split(",")
    node = nodes[0].strip() if nodes else ""
    if node and node != "N/A":
        return node
    return None


async def get_user_jobs_by_cluster(
    config: ClusterConfig,
    username: str,
    user_groups: Optional[List[str]] = None,
) -> dict:
    """按集群配置并发查询用户作业（restd 版）。"""
    tags = resolve_tags(config, user_groups)

    async def query_one(tag: str):
        try:
            jobs = await get_user_jobs(username=username, slurm_cluster=tag, slurm_conf_path=config.slurm_conf)
            return {"tag": tag, "jobs": jobs, "error": None}
        except Exception as e:
            logger.warning("[slurm-restd] query failed on tag '%s': %s", tag, e)
            return {"tag": tag, "jobs": [], "error": str(e)}

    results = await asyncio.gather(*[query_one(t) for t in tags])
    all_jobs: list[dict] = []
    errors = []
    partial = False
    for res in results:
        if res["error"]:
            errors.append({"tag": res["tag"], "error": res["error"]})
            partial = True
        all_jobs.extend(res["jobs"])
    return {"jobs": all_jobs, "partial": partial, "errors": errors}


async def job_is_exist_by_cluster(
    config: ClusterConfig,
    username: str,
    jobid: str,
    user_groups: Optional[List[str]] = None,
) -> list[dict]:
    """按集群配置检查作业是否存在（restd 版）。"""
    tags = resolve_tags(config, user_groups)

    async def query_one(tag: str):
        try:
            return await job_is_exist(username=username, jobid=jobid, slurm_cluster=tag, slurm_conf_path=config.slurm_conf)
        except Exception as e:
            logger.warning("[slurm-restd] job_is_exist failed on tag '%s': %s", tag, e)
            return []

    results = await asyncio.gather(*[query_one(t) for t in tags])
    all_jobs: list[dict] = []
    for res in results:
        all_jobs.extend(res)
    return all_jobs
