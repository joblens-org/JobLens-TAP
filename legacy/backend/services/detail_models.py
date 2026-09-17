from datetime import datetime
from functools import lru_cache
from typing import ClassVar, Literal

from pydantic import BaseModel, ConfigDict, Field, JsonValue, model_validator

from .detail_fields import FIELDS


@lru_cache(maxsize=1)
def _registry_output_sections() -> dict[str, str]:
    """output key -> section 的 registry 反查（与 detail_query.raw_parameters 同源）。

    延迟导入避免 services -> collectors 的模块级依赖；registry 进程内不变，可缓存。
    """
    from ..collectors.registry import COLLECTOR_REGISTRY

    return {
        out["key"]: definition["section"]
        for definition in COLLECTOR_REGISTRY.values()
        for out in definition["outputs"]
    }


class RawPoint(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True, extra="allow")
    collector: str
    time: str
    data: dict[str, JsonValue]
    host: str = ""
    cluster: str = ""


class ChartRequest(BaseModel):
    """单张图的查询描述（v2 图级契约，todo #4）。

    - chart_id：前端按图稳定生成的标识；请求内唯一性需跨模型校验，由 API 层
      （monitor_stream）负责，重复即 422。
    - metrics：图内可见序列，信息性字段——必须被接受并原样保留，不得静默丢弃。
    - mode 组合矩阵：bucket 必须带正 bucket_width_ms；auto 必须同时带正
      bucket_width_ms 与 target_points（后端需要两者才能做单遍判定，见 todo #6）；
      raw 不要求桶宽（附带时接受但不改变 raw 行为）。
    - outputs 校验：非空、键 ⊆ FIELDS、section 与 registry 反查一致（未知
      output/未知 section 均拒绝）。collector 兼容组沿用 FIELDS/registry 反查：
      跨 collector 的 outputs 允许，由 TAP 分支层按 collector 拆分（与 legacy
      detail_query 语义一致）。
    - from/to：必须 ISO 可解析且 from < to（倒挂/不可解析与现行 invalid time
      window 语义同拒）。
    """

    model_config: ClassVar[ConfigDict] = ConfigDict(
        frozen=True, populate_by_name=True, extra="forbid"
    )
    chart_id: str = Field(min_length=1)
    outputs: dict[str, str]
    metrics: list[str] | None = None
    from_: str = Field(alias="from")
    to: str
    bucket_width_ms: int | None = Field(default=None, gt=0)
    target_points: int | None = Field(default=None, ge=2, le=10000)
    mode: Literal["auto", "raw", "bucket"] = "auto"

    @model_validator(mode="after")
    def _validate_chart(self) -> "ChartRequest":
        if not self.outputs:
            raise ValueError("empty_outputs")
        known_sections = _registry_output_sections()
        for key, section in self.outputs.items():
            if key not in FIELDS or key not in known_sections:
                raise ValueError(f"unknown_output:{key}")
            if section != known_sections[key]:
                raise ValueError(f"unknown_section:{key}->{section}")
        try:
            start, end = instant(self.from_), instant(self.to)
        except ValueError as exc:
            raise ValueError("invalid_time_window") from exc
        if start >= end:
            raise ValueError("invalid_time_window")
        if self.mode == "bucket" and not (self.bucket_width_ms and self.bucket_width_ms > 0):
            raise ValueError("bucket_mode_requires_positive_width")
        if self.mode == "auto" and not (
            self.bucket_width_ms and self.bucket_width_ms > 0 and self.target_points
        ):
            raise ValueError("auto_mode_requires_width_and_points")
        return self


class DetailSelection(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)
    outputs: dict[str, str]
    max_points: int | None = None
    since: str | None = None
    # v2 图级描述（todo #4）：空元组 = legacy 单图形态（API 层会把 legacy 平铺
    # body 映射为单个合成图，故正常路径下始终非空）。分支层按
    # (collector, fields, from, to) 对 charts 做合并复用；按图累加器在 todo #6 接线。
    charts: tuple[ChartRequest, ...] = ()


def instant(timestamp: str) -> float:
    return datetime.fromisoformat(timestamp.replace("Z", "+00:00")).timestamp()
