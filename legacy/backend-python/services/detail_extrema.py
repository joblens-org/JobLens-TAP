"""未接线旁支：详情流的固定展示桶极值聚合，当前无生产调用点（仅 detail_raw_scalar 引用）。

按 detail-pipeline-performance todo #7 决策：不重写、不接线；不发出 protocol_version，
无需同步 v2 常量。
"""
from math import floor
from typing import Literal
from pydantic import JsonValue

from pydantic import BaseModel, ConfigDict

from ..tap.stream_protocol import StreamProtocolError
from .stream_detail import instant


class AggregatePoint(BaseModel):
    model_config = ConfigDict(frozen=True, extra="forbid", allow_inf_nan=False)
    metric: str
    label: str
    timestamp: str
    value: float


class Extrema:
    """每个主机的固定展示桶合并全部上游桶，保留各桶极值而非截取前缀。"""

    def __init__(self, window: tuple[float, float], budget: int) -> None:
        self.start, self.end = window
        self.buckets = budget // 2
        self.points: dict[tuple[str, int], AggregatePoint] = {}

    def add(self, point: AggregatePoint, aggregation: Literal["min", "max"]) -> None:
        if self.buckets < 1:
            raise StreamProtocolError("minmax_requires_two_points")
        index = min(self.buckets - 1, max(0, floor((instant(point.timestamp) - self.start) * self.buckets / (self.end - self.start))))
        key = (point.label, index)
        previous = self.points.get(key)
        if previous is None or (point.value < previous.value if aggregation == "min" else point.value > previous.value):
            self.points[key] = point

    def snapshots(self, context: dict[str, JsonValue]) -> list[bytes]:
        from .stream_detail import line
        hosts = sorted({host for host, _ in self.points})
        chunks: list[bytes] = []
        for host in hosts:
            points = sorted((point for (name, _), point in self.points.items() if name == host), key=lambda item: instant(item.timestamp))
            scale = 1024 if context["output"] == "job_mem" else 1
            chunks.append(line("section", {**context, "mode": "replace", "partial": True, "entity": {"collector": "cpumem", "cluster": context["cluster"], "host": host}, "payload": {"timestamp": [point.timestamp for point in points], "value": [point.value * scale for point in points]}}))
        return chunks
