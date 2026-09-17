from __future__ import annotations

"""
HTCondor 作业查询模块（独立版，无 FastINK 依赖）。

提供 condor_q 命令封装、多 schedd 并发查询、用户组获取等功能。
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


def safe_int_convert(s):
    """安全整数转换，失败返回 0。"""
    try:
        return int(s)
    except ValueError:
        return 0


async def sub_command(cmd: str, timeout: int, error_msg: str, timeout_msg: str) -> bytes:
    """
    异步执行 shell 命令并返回 stdout。

    Args:
        cmd: 要执行的 shell 命令
        timeout: 超时时间（秒）
        error_msg: 命令失败时的错误消息前缀
        timeout_msg: 超时时的错误消息

    Returns:
        命令的标准输出（bytes）

    Raises:
        TimeoutError: 命令超时
        RuntimeError: 命令执行失败（非零返回码）
    """
    import time
    start_time = time.perf_counter()
    proc = await asyncio.create_subprocess_shell(
        cmd,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
    )
    try:
        stdout, stderr = await asyncio.wait_for(proc.communicate(), timeout=timeout)
    except asyncio.TimeoutError:
        proc.kill()
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        logger.error("Subprocess timeout: duration_ms=%s cmd=%s", duration_ms, cmd[:100])
        raise TimeoutError(timeout_msg)
    duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
    if proc.returncode != 0:
        logger.error("Subprocess failed: exit_code=%s duration_ms=%s stderr=%s",
                     proc.returncode, duration_ms, stderr.decode().strip()[:200])
        raise RuntimeError(f"{error_msg}: {stderr.decode().strip()}")
    logger.debug("Subprocess completed: exit_code=0 duration_ms=%s", duration_ms)
    return stdout


def find_condor_user_jobs(schedd, username, pool):
    """在指定 schedd 上查找运行中的用户作业 ID 列表。"""
    import time
    def safe_int(s):
        try:
            return int(s)
        except ValueError:
            return None

    cmd = (
        f"condor_q {username} "
        f"-name {schedd} "
        f"-pool {pool} "
        "-constraint 'JobStatus==2' "
        "-format '%d  ' ClusterId "
    )
    start_time = time.perf_counter()
    try:
        result = subprocess.run(
            cmd,
            shell=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True
        )
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)

        if result.returncode == 0:
            ret = result.stdout.strip()
            job_ids = list(map(safe_int, ret.split()))
            logger.debug("find_condor_user_jobs completed: schedd=%s count=%s duration_ms=%s",
                         schedd, len(job_ids), duration_ms)
            return job_ids
        else:
            logger.error("find_condor_user_jobs failed: schedd=%s exit_code=%s stderr=%s",
                         schedd, result.returncode, result.stderr.strip()[:200])
            return None

    except Exception as e:
        logger.error("find_condor_user_jobs exception: schedd=%s error=%s", schedd, e)
        raise Exception(f"An error occurred while executing the command: {str(e)}")


def find_condorjob_slot(schedd, jobid, pool):
    """查找作业运行的 slot 和主机名。"""
    import time
    ClusterId = jobid.split(".")[0]
    ProcId = jobid.split(".")[1]
    cmd = (
        "condor_q -all "
        f"-name {schedd} "
        "-constraint 'JobStatus==2' "
        f"-constraint 'ClusterId=={ClusterId} && ProcId=={ProcId}' "
        "-format '%d ' ClusterId "
        "-format '%s\\n' RemoteHost "
        f"-pool {quote(pool)}"
    )
    start_time = time.perf_counter()
    try:
        result = subprocess.run(
            ["bash", "-c", cmd],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            env=os.environ.copy()
        )
        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        if result.returncode == 0:
            ret = result.stdout.strip()
            ret = ret.replace('\n', '')
            if not ret:
                logger.debug("find_condorjob_slot: no running slot found for job=%s", jobid)
                return None
            slot_info = ret.split(' ')[-1].split('@')
            logger.debug("find_condorjob_slot completed: job=%s duration_ms=%s", jobid, duration_ms)
            return slot_info
        else:
            logger.error("find_condorjob_slot failed: job=%s exit_code=%s stderr=%s",
                         jobid, result.returncode, result.stderr.strip()[:200])
            raise Exception(f"Command execution error: {result.stderr}")

    except Exception as e:
        logger.error("find_condorjob_slot exception: job=%s error=%s", jobid, e)
        raise Exception(f"An error occurred while executing the command: {str(e)}")


async def find_condorjob_slot_multi(schedds: List[str], jobid: str, pool: str) -> tuple[str, str, str] | None:
    """
    并发在多个 schedd 上查找 job slot。
    返回 (slot, host, schedd_name) 或 None。
    """
    async def query_one(schedd: str):
        try:
            ret = find_condorjob_slot(schedd, jobid, pool)
            if ret:
                return (ret[0], ret[1], schedd)
        except Exception as e:
            logger.warning(f"find_condorjob_slot failed on {schedd} for job {jobid}: {e}")
        return None

    results = await asyncio.gather(*[query_one(s) for s in schedds], return_exceptions=True)
    for res in results:
        if isinstance(res, tuple) and res is not None:
            return res
    return None


async def get_user_jobs(username, clusterid, schedd, pool):
    """在单个 schedd 上查询用户的所有作业。"""
    try:
        job_list = []
        if not schedd:
            raise ValueError("schedd is required for htcondor cluster query.")

        command = (
            f"condor_q {quote(username)} "
            f"-name {quote(schedd)} "
            "-af Owner ClusterId ProcId HepJob_RealGroup Qdate JobStatus JobStartDate RemoteHost HepJob_JobType HepJob_RequestOS "
            f"-pool {quote(pool)}"
        )
        logger.info(f'command:{command}')
        try:
            stdout = await sub_command(command, 10, "Query user jobs failed.", "Query user jobs timeout.")
        except Exception as e:
            logger.error(f"Error occurred while querying jobs for schedd {schedd}: {e}")
            raise
        lines = []
        logger.info(f"Find {0 if stdout.decode().strip() == '' else len(stdout.decode().strip().split(chr(10)))} jobs from schedd {schedd}")
        if stdout.decode().strip() != '':
            lines.extend(stdout.decode().strip().split('\n'))
        logger.info(f"Get user {username}'s {len(lines)} jobs")
        if lines != ['']:
            for line in lines:
                job_param_list = line.split()
                owner = job_param_list[0]
                job_clusterid = safe_int_convert(job_param_list[1])
                job_procid = job_param_list[2]
                job_id = str(job_clusterid) + '.' + str(job_procid)
                HepJob_RealGroup = job_param_list[3] if job_param_list[3] != 'undefined' else ""
                HepJob_JobType = job_param_list[8] if job_param_list[8] != 'undefined' else ""
                job_start_time = ""
                job_remote_host = ""
                hold_reason = ""
                job_requestos = job_param_list[9]

                date_time = datetime.fromtimestamp(safe_int_convert(job_param_list[4]), ZoneInfo("Asia/Shanghai"))
                job_queue_time = date_time.strftime('%Y-%m-%d %H:%M:%S')
                if job_param_list[5] == '1':
                    job_status = "IDLE"
                    job_start_time = ""
                    job_remote_host = ""

                elif job_param_list[5] == '2':
                    job_status = "RUNNING"
                    date_time = datetime.fromtimestamp(safe_int_convert(job_param_list[6]), ZoneInfo("Asia/Shanghai"))
                    job_start_time = date_time.strftime('%Y-%m-%d %H:%M:%S')
                    job_remote_host = job_param_list[7]

                elif job_param_list[5] == '5':
                    job_status = "HOLDING"
                    date_time = datetime.fromtimestamp(safe_int_convert(job_param_list[6]), ZoneInfo("Asia/Shanghai"))
                    job_start_time = date_time.strftime('%Y-%m-%d %H:%M:%S')
                    hold_reason = ' '.join(map(str, job_param_list[13:]))
                    job_remote_host = ""
                else:
                    job_status = "OTHER"

                job_list.append({
                    "jobId": job_id,
                    "jobType": HepJob_JobType,
                    "jobSubmitTime": job_queue_time,
                    "jobStatus": job_status,
                    "jobStartTime": job_start_time,
                    "JobNodeList": job_remote_host,
                    "jobrunos": job_requestos,
                    "jobtimelimit": "24:00:00",
                    "hold_reason": hold_reason,
                    "owner": owner,
                    "HepJob_RealGroup": HepJob_RealGroup,
                    "HepJob_JobType": HepJob_JobType,
                })

        return job_list

    except Exception as e:
        logger.error(str(e))
        raise


async def get_user_jobs_multi(
    username: str,
    schedds: List[str],
    pool: str,
    clusterid: Optional[str] = None,
) -> dict[str, object]:
    """
    并发查询多个 schedd 上的用户作业。
    返回 {"jobs": [...], "partial": bool, "errors": [...]}
    """
    async def query_one(schedd: str):
        try:
            jobs: list[dict[str, object]] = await get_user_jobs(
                username=username,
                clusterid=clusterid or schedd,
                schedd=schedd,
                pool=pool,
            )
            # 为每个 job 附加 schedd_name 字段，用于区分来源
            for job in jobs:
                job["schedd"] = schedd
            return {"schedd": schedd, "jobs": jobs, "error": None}
        except Exception as e:
            logger.error(f"Query jobs failed on schedd {schedd}: {e}")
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
                    all_jobs.append({str(key): value for key, value in job.items()})

    # 按提交时间倒序排序
    all_jobs.sort(key=lambda x: str(x.get("jobSubmitTime", "")), reverse=True)

    return {
        "jobs": all_jobs,
        "partial": partial,
        "errors": errors,
    }


async def get_user_jobs_by_cluster(
    config: ClusterConfig,
    username: str,
    user_groups: Optional[List[str]] = None,
) -> dict[str, object]:
    """按集群配置查询用户作业（封装的入口函数）。"""
    if not config.pool:
        raise ValueError("pool is required for htcondor cluster query.")
    group_names = user_groups or []
    tags = resolve_tags(config, group_names)

    return await get_user_jobs_multi(
        username=username,
        schedds=tags,
        pool=config.pool,
        clusterid=config.name,
    )


async def job_is_exist_by_cluster(
    config: ClusterConfig,
    username: str,
    jobid: str,
    user_groups: Optional[List[str]] = None,
) -> list[dict[str, object]]:
    """按集群配置检查作业是否存在。"""
    if not config.pool:
        raise ValueError("pool is required for htcondor job_is_exist query.")
    group_names = user_groups or []
    tags = resolve_tags(config, group_names)
    return await job_is_exist_multi(username, jobid, tags, config.pool)


async def job_is_exist(username, jobid, schedd, pool):
    """在单个 schedd 上检查指定作业是否存在。"""
    try:
        job_list = []
        if not schedd:
            raise ValueError("schedd is required for htcondor job_is_exist query.")
        # 强制整数校验 ClusterId/ProcId，防止 shell 命令注入（CWE-78）
        parts = jobid.split('.')
        if len(parts) != 2:
            raise ValueError(f"Invalid jobid format: {jobid!r}, expected '<cluster>.<proc>'")
        try:
            ClusterId = int(parts[0])
            ProcId = int(parts[1])
        except ValueError as exc:
            raise ValueError(f"Invalid jobid format: {jobid!r}, cluster/proc must be integers") from exc
        logger.info(f"ClusterId is {ClusterId} and ProcId is {ProcId}")
        lines = []
        command = (
            f"condor_q {quote(username)} "
            f"-name {quote(schedd)} "
            f"-const 'ClusterId=={ClusterId} && ProcId=={ProcId}' "
            "-af Owner ClusterId ProcId HepJob_RealGroup Qdate JobStatus JobStartDate RemoteHost HepJob_JobType HepJob_RequestOS "
            f"-pool {quote(pool)}"
        )
        logger.info(f'[job_is_exist] command:{command}')
        try:
            stdout = await sub_command(command, 10, "Query user jobs failed.", "Query user jobs timeout.")
        except Exception as e:
            logger.error(f"Error occurred while querying job's status for schedd {schedd}: {e}")
            raise
        if stdout.decode().strip() != '':
            lines.extend(stdout.decode().strip().split('\n'))
        logger.info(f"Get user {username} queue's jobs: {lines}")
        if lines != ['']:
            for line in lines:
                job_param_list = line.split()
                owner = job_param_list[0]
                job_clusterid = int(job_param_list[1])
                job_procid = job_param_list[2]
                job_id = str(job_clusterid) + '.' + str(job_procid)
                job_start_time = ""
                job_remote_host = ""

                date_time = datetime.fromtimestamp(int(job_param_list[4]), ZoneInfo("Asia/Shanghai"))
                job_queue_time = date_time.strftime('%Y-%m-%d %H:%M:%S')
                if job_param_list[5] == '1':
                    job_status = "IDLE"
                    job_start_time = ""
                    job_remote_host = ""

                elif job_param_list[5] == '2':
                    logger.debug(f"{job_id} is running")
                    job_status = "RUNNING"
                    date_time = datetime.fromtimestamp(int(job_param_list[6]), ZoneInfo("Asia/Shanghai"))
                    job_start_time = date_time.strftime('%Y-%m-%d %H:%M:%S')
                    job_remote_host = job_param_list[7]

                elif job_param_list[5] == '5':
                    job_status = "HOLDING"
                    date_time = datetime.fromtimestamp(int(job_param_list[6]), ZoneInfo("Asia/Shanghai"))
                    job_start_time = date_time.strftime('%Y-%m-%d %H:%M:%S')
                    hold_reason = ' '.join(map(str, job_param_list[13:]))
                    job_remote_host = ""
                else:
                    job_status = "OTHER"

                job_list.append({
                    "jobId": job_id,
                    "jobSubmitTime": job_queue_time,
                    "jobStatus": job_status,
                    "jobStartTime": job_start_time,
                    "JobNodeList": job_remote_host,
                    "owner": owner
                })

        logger.info(f"Query finished, User: {username} job_list is: {job_list}")
        return job_list
    except Exception as e:
        logger.error(str(e))
        raise Exception(f"[job_is_exist] function failed: {str(e)}")


async def job_is_exist_multi(username: str, jobid: str, schedds: List[str], pool: str) -> list[dict[str, object]]:
    """
    并发在多个 schedd 上查询 job 是否存在。
    返回合并后的 job 列表（空列表表示不存在）。
    """
    async def query_one(schedd: str):
        try:
            return await job_is_exist(username, jobid, schedd, pool)
        except Exception as e:
            logger.warning(f"job_is_exist failed on {schedd}: {e}")
            return []

    results = await asyncio.gather(*[query_one(s) for s in schedds], return_exceptions=True)
    all_jobs: list[dict[str, object]] = []
    for res in results:
        if isinstance(res, list):
            all_jobs.extend(res)
    return all_jobs
