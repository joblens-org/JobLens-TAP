"""作业相关数据模型（Pydantic v2）。

Job 用于统一表达调度器返回的作业字典。保留原始驼峰键名（jobId/JobNodeList/
HepJob_RealGroup 等），因前端与缓存/过滤逻辑均依赖这些字段名。允许 extra 字段
透传（如 schedd/hold_reason/jobrunos），避免适配器额外字段丢失。
"""
from __future__ import annotations

from pydantic import BaseModel, ConfigDict, Field


class Job(BaseModel):
    """统一作业模型。字段名与调度器适配器输出保持一致（驼峰）。"""

    model_config = ConfigDict(extra="allow")

    jobId: str = ""
    jobStatus: str = ""
    jobSubmitTime: str = ""
    jobStartTime: str = ""
    JobNodeList: str = ""
    owner: str = ""
    HepJob_RealGroup: str = ""
    HepJob_JobType: str = ""


class JobStats(BaseModel):
    """作业状态统计（基于筛选后、切片前的列表）。"""

    total: int = 0
    running: int = 0
    idle: int = 0
    holding: int = 0
    completed: int = 0
    other: int = 0


class JobQueryResult(BaseModel):
    """调度器多 schedd/tag 汇聚查询结果。"""

    jobs: list[Job] = Field(default_factory=list)
    partial: bool = False
    errors: list[dict[str, str]] = Field(default_factory=list)
