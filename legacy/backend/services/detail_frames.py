"""详情帧按结构与时间行切分；预算包括 UTF-8 包络和终止帧余量。"""
import json
from collections.abc import Iterator
from dataclasses import dataclass
from typing import Final, final

from pydantic import JsonValue

from ..tap.stream_protocol import StreamProtocolError

FRAME_BYTES: Final = 256 * 1024
OUTBOUND_BYTES: Final = 128 * 1024 * 1024
TERMINAL_BYTES: Final = FRAME_BYTES


def line(kind: str, data: dict[str, JsonValue]) -> bytes:
    return (json.dumps({"type": kind, "data": data}, ensure_ascii=False, separators=(",", ":")) + "\n").encode()


@dataclass(frozen=True, slots=True)
class DetailLimits:
    paths: int = 200_000
    cells: int = 1_000_000
    state_bytes: int = 32 * 1024 * 1024


DEFAULT_LIMITS: Final = DetailLimits()


@final
class StateBudget:
    """共享可变计数器：在插入路径或真实单元格之前预约空间。"""

    def __init__(self, limits: DetailLimits = DEFAULT_LIMITS) -> None:
        self.limits = limits
        self.paths = 0
        self.cells = 0
        self.bytes = 0

    def reserve(self, paths: int, cells: int, size: int) -> None:
        if (self.paths + paths > self.limits.paths or self.cells + cells > self.limits.cells
                or self.bytes + size > self.limits.state_bytes):
            raise StreamProtocolError("detail_state_budget")
        self.paths += paths
        self.cells += cells
        self.bytes += size


@final
class OutboundBudget:
    def __init__(self) -> None:
        self.bytes = 0

    def accept(self, frame: bytes) -> bytes:
        if len(frame) > FRAME_BYTES:
            raise StreamProtocolError("detail_frame_budget")
        if self.bytes + len(frame) > OUTBOUND_BYTES - TERMINAL_BYTES:
            raise StreamProtocolError("detail_outbound_budget")
        self.bytes += len(frame)
        return frame


def _pieces(node: dict[str, JsonValue], inherited: JsonValue = None) -> Iterator[dict[str, JsonValue]]:
    axis = node.get("timestamp", inherited or [])
    stamp: dict[str, JsonValue] = {"timestamp": axis} if "timestamp" in node else {}
    fields = [(key, value) for key, value in node.items() if key != "timestamp"]
    if len(fields) > 1:
        middle = len(fields) // 2
        yield {**stamp, **dict(fields[:middle])}
        yield {**stamp, **dict(fields[middle:])}
        return
    if fields:
        key, value = fields[0]
        if isinstance(value, dict):
            for part in _pieces(value, axis):
                # 只有共享同一轴的时间行可同步切分，独立子轴不得污染祖先网格。
                shared_axis = key in ("value", "summary") and value.get("timestamp", axis) == axis
                parent_axis = part.get("timestamp", axis) if shared_axis else axis
                yield {**({"timestamp": parent_axis} if stamp else {}), key: part}
            return
        if isinstance(value, list) and isinstance(axis, list) and len(value) == len(axis) and len(axis) > 1 and key != "paths":
            middle = len(axis) // 2
            yield {"timestamp": axis[:middle], key: value[:middle]}
            yield {"timestamp": axis[middle:], key: value[middle:]}
            return
        if key == "paths" and isinstance(value, list) and len(value) > 1:
            middle = len(value) // 2
            yield {"timestamp": axis, key: value[:middle]}
            yield {"timestamp": axis, key: value[middle:]}
            return
    raise StreamProtocolError("detail_indivisible_value")


def section_frames(data: dict[str, JsonValue]) -> Iterator[bytes]:
    first = True
    for leaf, encoded in _section_leaves(data):
        if first:
            # 单叶（常见）直接复用尺寸检查时的编码，省一次全帧序列化
            yield encoded
        else:
            yield line("section", {**leaf, "mode": "merge"})
        first = False


def _section_leaves(data: dict[str, JsonValue]) -> Iterator[tuple[dict[str, JsonValue], bytes]]:
    encoded = line("section", data)
    if len(encoded) <= FRAME_BYTES:
        yield data, encoded
        return
    payload = data.get("payload")
    if not isinstance(payload, dict):
        raise StreamProtocolError("detail_indivisible_value")
    for part in _pieces(payload):
        yield from _section_leaves({**data, "payload": part})
