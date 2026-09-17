import os
from typing import Literal
from pydantic import BaseModel, ConfigDict, Field, SecretStr


class StreamSettings(BaseModel):
    model_config = ConfigDict(frozen=True)

    def __init__(self) -> None:
        super().__init__(**{name: os.environ["JOBLENS_STREAM_" + name.upper()] for name in type(self).model_fields if "JOBLENS_STREAM_" + name.upper() in os.environ})
    cursor_key: SecretStr = SecretStr("")
    cursor_ttl: float = Field(default=300, gt=0)
    total_timeout: float = Field(default=120, gt=0)
    read_timeout: float = Field(default=20, gt=0)
    max_line: int = Field(default=4194304, gt=0)
    max_bytes: int = Field(default=134217728, gt=0)
    detail_records: int = Field(default=10000, gt=0, le=100000)
    lookback_seconds: int = Field(default=60, ge=1, le=3600)
    entities: int = Field(default=256, gt=0)
    predecessor_bytes: int = Field(default=8388608, gt=0)
    # v2 单遍管线的图级前缀缓冲上限（todo #6）：auto 模式判定期间缓冲的原始
    # 记录字节数达到该值即把整图锁定 raw（宽文档图无法靠时间分桶修复）。
    # 仅运维环境变量可调（JOBLENS_STREAM_CHART_BUFFER_BYTES），前端不可放宽。
    chart_buffer_bytes: int = Field(default=8388608, gt=0)
    total: int = Field(default=12, ge=2)
    agent: int = Field(default=8, ge=1)
    subject: int = Field(default=2, ge=2)
    cluster: int = Field(default=10, ge=2)
    collect_limit: int = Field(default=2, ge=1)
    # 详情 TAP 分支的并发上限：分支之间相互独立（每图恰好映射一个 collector
    # 分支），并发拉取只改变到达交错，不改变每分支记录顺序与 Done 合并语义。
    branch_concurrency: int = Field(default=3, ge=1, le=8)
    # 桶路径状态预算（StateBudget）：跨桶暂存明细快照的硬上限，超限报
    # detail_state_budget；长窗口宽明细（>3h 全 tab）需要更大容量。
    state_paths: int = Field(default=200_000, gt=0)
    state_cells: int = Field(default=1_000_000, gt=0)
    state_bytes: int = Field(default=67108864, gt=0)
    scalar_source: Literal["raw", "timeseries"] = "raw"
