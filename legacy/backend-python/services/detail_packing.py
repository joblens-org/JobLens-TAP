"""将小型语义补丁合并成有界帧，遇到同对象不同轴时先交付旧帧。

消费者：``stream_detail.ChartPipeline._emit_raw`` 的嵌套明细补丁打包
（detail-pipeline-performance todo #7 决策保留，不重写）。
"""
from collections.abc import Iterable, Iterator

from pydantic import JsonValue

from .detail_frames import FRAME_BYTES, line, section_frames


def merge_patch(target: dict[str, JsonValue], source: dict[str, JsonValue]) -> None:
    for key, value in source.items():
        previous = target.get(key)
        if isinstance(value, dict) and isinstance(previous, dict):
            merge_patch(previous, value)
        else:
            target[key] = value


def compatible(left: dict[str, JsonValue], right: dict[str, JsonValue]) -> bool:
    for key in left.keys() & right.keys():
        old, new = left[key], right[key]
        if isinstance(old, dict) and isinstance(new, dict):
            if not compatible(old, new):
                return False
        elif old != new:
            return False
    return True


def packed_sections(header: dict[str, JsonValue], patches: Iterable[dict[str, JsonValue]]) -> Iterator[bytes]:
    pending: dict[str, JsonValue] = {}
    size = len(line("section", header))
    for patch in patches:
        incoming = {key: value for key, value in patch.items() if key != "timestamp"}
        existing = {key: value for key, value in pending.items() if key != "timestamp"}
        patch_size = len(line("section", patch))
        if pending and (size + patch_size > FRAME_BYTES - 1024 or not compatible(existing, incoming)):
            yield from section_frames({**header, "payload": pending})
            pending = {}
            size = len(line("section", header))
        previous_axis = pending.get("timestamp", [])
        new_axis = patch.get("timestamp", [])
        merge_patch(pending, incoming)
        if isinstance(previous_axis, list) and isinstance(new_axis, list):
            axis: list[JsonValue] = list(sorted({stamp for stamp in (*previous_axis, *new_axis) if isinstance(stamp, str)}))
            pending["timestamp"] = axis
        size += patch_size
    if pending:
        yield from section_frames({**header, "payload": pending})
