"""作业数据源（调度器）抽象。

JobProvider 统一 condor/slurm × restd/command 四种适配器的对外契约，
使上层 service/router 无需感知具体后端选择。
"""
from __future__ import annotations

from typing import Protocol

from ..clusters.resolver import ClusterConfig


class JobProvider(Protocol):
    """作业查询数据源协议。实现委托给具体调度器适配器模块。"""

    async def get_user_jobs(
        self, config: ClusterConfig, username: str, user_groups: list[str]
    ) -> dict[str, object]:
        ...

    async def job_exists(
        self, config: ClusterConfig, username: str, jobid: str, user_groups: list[str]
    ) -> list[dict[str, object]]:
        ...
