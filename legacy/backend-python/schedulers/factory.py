"""调度器 Provider 工厂 — 唯一的数据源选择点。

按 ClusterConfig.type 与 backend 环境变量（JOBLENS_CONDOR_BACKEND /
JOBLENS_SLURM_BACKEND）选择 restd 或 command 适配器。
Provider 为薄封装，委托现有适配器模块函数，不改变其行为。
"""
from __future__ import annotations

from . import htc_jobs, htc_restd_jobs, slurm_jobs, slurm_restd_jobs
from ..clusters.resolver import ClusterConfig
from ..config import get_condor_backend, get_slurm_backend


class CondorRestdProvider:
    async def get_user_jobs(self, config, username, user_groups):
        return await htc_restd_jobs.get_user_jobs_by_cluster(config, username, user_groups=user_groups)

    async def job_exists(self, config, username, jobid, user_groups):
        return await htc_restd_jobs.job_is_exist_by_cluster(config, username, jobid, user_groups=user_groups)


class CondorCmdProvider:
    async def get_user_jobs(self, config, username, user_groups):
        return await htc_jobs.get_user_jobs_by_cluster(config, username, user_groups=user_groups)

    async def job_exists(self, config, username, jobid, user_groups):
        return await htc_jobs.job_is_exist_by_cluster(config, username, jobid, user_groups=user_groups)


class SlurmRestdProvider:
    async def get_user_jobs(self, config, username, user_groups):
        return await slurm_restd_jobs.get_user_jobs_by_cluster(config, username, user_groups=user_groups)

    async def job_exists(self, config, username, jobid, user_groups):
        return await slurm_restd_jobs.job_is_exist_by_cluster(config, username, jobid, user_groups=user_groups)


class SlurmCmdProvider:
    async def get_user_jobs(self, config, username, user_groups):
        return await slurm_jobs.get_user_jobs_by_cluster(config, username, user_groups=user_groups)

    async def job_exists(self, config, username, jobid, user_groups):
        return await slurm_jobs.job_is_exist_by_cluster(config, username, jobid, user_groups=user_groups)


def get_provider(config: ClusterConfig):
    """按集群类型与 backend 配置返回对应 JobProvider（唯一选择点）。"""
    if config.type == "condor":
        return CondorRestdProvider() if get_condor_backend() == "restd" else CondorCmdProvider()
    if config.type == "slurm":
        return SlurmRestdProvider() if get_slurm_backend() == "restd" else SlurmCmdProvider()
    raise ValueError(f"Unsupported cluster type '{config.type}'")
