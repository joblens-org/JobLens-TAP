"""
Slurm 作业查询模块（独立版，无 FastINK 依赖）。

提供 squeue 命令封装、多 tag 并发查询等功能。
"""
import asyncio
import logging
import os
import subprocess
from datetime import datetime
from shlex import quote
from typing import List, Optional

from zoneinfo import ZoneInfo

from ..clusters.resolver import ClusterConfig, resolve_tags

logger = logging.getLogger(__name__)


async def _run_command(cmd: str, env: dict, timeout: int = 10) -> bytes:
    """异步执行 shell 命令并返回 stdout。"""
    import time
    start_time = time.perf_counter()
    proc = await asyncio.create_subprocess_shell(
        cmd,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
        env=env,
    )
    try:
        stdout, stderr = await asyncio.wait_for(proc.communicate(), timeout=timeout)
    except asyncio.TimeoutError:
        proc.kill()
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        logger.error("Slurm subprocess timeout: duration_ms=%s cmd=%s", duration_ms, cmd[:100])
        raise TimeoutError(f"Command timed out after {timeout}s: {cmd}")
    duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
    if proc.returncode != 0:
        logger.error("Slurm subprocess failed: exit_code=%s duration_ms=%s stderr=%s",
                     proc.returncode, duration_ms, stderr.decode().strip()[:200])
        raise RuntimeError(stderr.decode().strip())
    logger.debug("Slurm subprocess completed: exit_code=0 duration_ms=%s", duration_ms)
    return stdout


def _parse_slurm_time(time_str: str) -> str:
    """解析 Slurm 时间格式（ISO 8601）为中文时区格式。"""
    if not time_str or time_str.strip() == "N/A":
        return ""
    try:
        dt = datetime.strptime(time_str.strip(), "%Y-%m-%dT%H:%M:%S")
        dt = dt.replace(tzinfo=ZoneInfo("Asia/Shanghai"))
        return dt.strftime("%Y-%m-%d %H:%M:%S")
    except Exception:
        return ""


def _build_job_dict(cols: List[str]) -> dict:
    """将 squeue 输出列构建为作业字典。"""
    owner = cols[0]
    job_id = cols[1]
    HepJob_RealGroup = cols[2] if len(cols) > 2 else ""
    submit_time = _parse_slurm_time(cols[3]) if len(cols) > 3 else ""
    state = cols[4] if len(cols) > 4 else ""
    start_time = _parse_slurm_time(cols[5]) if len(cols) > 5 else ""
    node_list = cols[6] if len(cols) > 6 else ""
    job_name = cols[7] if len(cols) > 7 else ""
    partition = cols[8] if len(cols) > 8 else ""

    if state == "PENDING":
        job_status = "IDLE"
        start_time = ""
        node_list = ""
    elif state == "RUNNING":
        job_status = "RUNNING"
    elif state in ("SUSPENDED", "COMPLETING"):
        job_status = "HOLDING"
    else:
        job_status = "OTHER"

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
        "HepJob_RealGroup": HepJob_RealGroup,
        "HepJob_JobType": job_name,
    }


def _build_squeue_command(base_cmd: str, slurm_cluster: Optional[str] = None) -> str:
    """构建 squeue 命令（支持 --cluster 参数）。"""
    if slurm_cluster:
        return f"{base_cmd} --cluster={quote(slurm_cluster)}"
    return base_cmd


async def get_user_jobs(
    username,
    slurm_cluster: Optional[str] = None,
    slurm_conf_path: Optional[str] = None,
):
    """查询用户在 Slurm 集群上的所有作业。"""
    job_list: List[dict] = []
    fmt = "%u|%i|%a|%V|%T|%S|%N|%j|%P"
    base_cmd = (
        f"squeue -u {quote(username)} "
        f"--format='{fmt}' --noheader"
    )
    command = _build_squeue_command(base_cmd, slurm_cluster)
    logger.info(f"[slurm] command: {command}")

    env = os.environ.copy()
    if slurm_conf_path:
        env["SLURM_CONF"] = slurm_conf_path

    try:
        stdout = await _run_command(command, env=env, timeout=10)
    except Exception as e:
        logger.error(f"Error occurred while querying slurm jobs: {e}")
        raise

    text = stdout.decode().strip()
    if not text:
        return job_list

    for line in text.split("\n"):
        line = line.strip()
        if not line:
            continue
        cols = line.split("|")
        if len(cols) < 5:
            continue
        job_list.append(_build_job_dict(cols))

    logger.info(f"[slurm] Get user {username}'s {len(job_list)} jobs")
    return job_list


async def job_is_exist(
    username,
    jobid,
    slurm_cluster: Optional[str] = None,
    slurm_conf_path: Optional[str] = None,
):
    """检查指定作业是否在 Slurm 集群中存在。"""
    job_list: List[dict] = []
    fmt = "%u|%i|%a|%V|%T|%S|%N|%j|%P"
    base_cmd = (
        f"squeue -j {quote(jobid)} "
        f"--format='{fmt}' --noheader"
    )
    command = _build_squeue_command(base_cmd, slurm_cluster)
    logger.info(f"[slurm] job_is_exist command: {command}")

    env = os.environ.copy()
    if slurm_conf_path:
        env["SLURM_CONF"] = slurm_conf_path

    try:
        stdout = await _run_command(command, env=env, timeout=10)
    except Exception as e:
        logger.error(f"Error occurred while querying slurm job: {e}")
        raise

    text = stdout.decode().strip()
    if not text:
        return job_list

    for line in text.split("\n"):
        line = line.strip()
        if not line:
            continue
        cols = line.split("|")
        if len(cols) < 5:
            continue
        job_list.append(_build_job_dict(cols))

    logger.info(f"[slurm] Query finished, User: {username} job_list is: {job_list}")
    return job_list


def get_job_node(
    jobid: str,
    slurm_cluster: Optional[str] = None,
    slurm_conf_path: Optional[str] = None,
) -> Optional[str]:
    """获取作业运行的节点名（同步调用）。"""
    import time
    base_cmd = f"squeue -j {quote(jobid)} -o '%N' --noheader"
    command = _build_squeue_command(base_cmd, slurm_cluster)

    env = os.environ.copy()
    if slurm_conf_path:
        env["SLURM_CONF"] = slurm_conf_path

    start_time = time.perf_counter()
    try:
        result = subprocess.run(
            command,
            shell=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            env=env,
        )
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        if result.returncode == 0:
            node = result.stdout.strip()
            if node and node != "N/A":
                logger.debug("get_job_node completed: jobid=%s node=%s duration_ms=%s",
                             jobid, node.split(",")[0], duration_ms)
                return node.split(",")[0]
        logger.warning("[slurm] Failed to get node for job %s: exit_code=%s stderr=%s",
                       jobid, result.returncode, result.stderr.strip()[:200])
        return None
    except Exception as e:
        logger.error("[slurm] Exception getting node for job %s: error=%s", jobid, e)
        return None


async def get_user_jobs_by_cluster(
    config: ClusterConfig,
    username: str,
    user_groups: Optional[List[str]] = None,
) -> dict:
    """
    并发查询 slurm 集群上用户的作业。
    返回 {"jobs": [...], "partial": bool, "errors": [...]}
    """
    tags = resolve_tags(config, user_groups)

    async def query_one(tag: str):
        try:
            jobs = await get_user_jobs(
                username=username,
                slurm_cluster=tag,
                slurm_conf_path=config.slurm_conf,
            )
            return {"tag": tag, "jobs": jobs, "error": None}
        except Exception as e:
            logger.warning(f"[slurm] Query failed on tag '{tag}': {e}")
            return {"tag": tag, "jobs": [], "error": str(e)}

    results = await asyncio.gather(*[query_one(t) for t in tags])

    all_jobs = []
    errors = []
    partial = False
    for res in results:
        if res["error"]:
            errors.append({"tag": res["tag"], "error": res["error"]})
            partial = True
        all_jobs.extend(res["jobs"])

    return {
        "jobs": all_jobs,
        "partial": partial,
        "errors": errors,
    }


async def job_is_exist_by_cluster(
    config: ClusterConfig,
    username: str,
    jobid: str,
    user_groups: Optional[List[str]] = None,
) -> List[dict]:
    """按集群配置检查 Slurm 作业是否存在。"""
    tags = resolve_tags(config, user_groups)

    async def query_one(tag: str):
        try:
            jobs = await job_is_exist(
                username=username,
                jobid=jobid,
                slurm_cluster=tag,
                slurm_conf_path=config.slurm_conf,
            )
            return jobs
        except Exception as e:
            logger.warning(f"[slurm] job_is_exist failed on tag '{tag}': {e}")
            return []

    results = await asyncio.gather(*[query_one(t) for t in tags])
    all_jobs = []
    for res in results:
        all_jobs.extend(res)
    return all_jobs