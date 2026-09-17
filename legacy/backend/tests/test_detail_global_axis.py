from datetime import datetime, timezone

from pydantic import JsonValue
import pytest

from backend.services.detail_aggregation import Envelope
from backend.services.detail_frames import StateBudget, section_frames
from backend.services.detail_packing import merge_patch, packed_sections
from backend.services.detail_sparse import SparseDetailTree
from backend.tests.test_detail_sparse import objects


def test_global_grid_when_merging_nested_and_metadata_patches() -> None:
    # 给定：真实元数据时间201不在200起点的桶轴上。
    tree = SparseDetailTree((0, 300), 3, StateBudget())
    tree.add(201, {"value": {"read_bytes_total": [9], "processes": {"1": {"rchar": [7]}}, "fileMeta": {"/x": {"size": 11}}}})
    patches = list(tree.patches())
    tree.add(101, {"value": {"processes": {"2": {"rchar": [3]}}}})
    patches.extend(tree.patches())
    # 当：打包后将所有帧按根轴并集及嵌套字段合并。
    merged: dict[str, JsonValue] = {}
    global_axis: set[str] = set()
    for frame in packed_sections({"mode": "merge"}, patches):
        payload = Envelope.model_validate_json(frame).data["payload"]
        assert isinstance(payload, dict)
        axis = payload["timestamp"]
        assert isinstance(axis, list)
        global_axis.update(stamp for stamp in axis if isinstance(stamp, str))
        merge_patch(merged, {key: value for key, value in payload.items() if key != "timestamp"})
    # 则：根数值列严格对齐桶网格，子对象保留独立轴与标量。
    assert sorted(global_axis) == tree.timestamps
    value = merged["value"]
    assert isinstance(value, dict)
    assert value["timestamp"] == tree.timestamps
    series = value["read_bytes_total"]
    assert isinstance(series, list) and len(series) == len(global_axis)
    meta = next(node for node in objects(merged) if "size" in node)
    assert meta["timestamp"] == [datetime.fromtimestamp(201, timezone.utc).isoformat()]
    assert meta["size"] == 11
    assert [node["timestamp"] for node in objects(merged) if "rchar" in node] == [[tree.timestamps[2]], [tree.timestamps[1]]]


@pytest.mark.parametrize("wrapped", [True, False])
def test_split_nested_rows_never_propagates_local_axis_to_root(wrapped: bool) -> None:
    # 给定：嵌套局部时间行必须切帧，根没有新时间点。
    local: list[JsonValue] = ["201", "202", "203", "204"]
    rows: list[JsonValue] = ["中" * 30_000 for _ in local]
    child: dict[str, JsonValue] = {"timestamp": local, "source": rows}
    payload: dict[str, JsonValue] = {"timestamp": [], "value": {"processes": {"1": child}} if wrapped else child}
    # 当：UTF-8大小触发多帧。
    frames = list(section_frames({"mode": "merge", "payload": payload}))
    # 则：只切局部轴，根仍无更新。
    assert len(frames) > 1
    observed: list[JsonValue] = []
    for frame in frames:
        assert len(frame) <= 256 * 1024
        part = Envelope.model_validate_json(frame).data["payload"]
        assert isinstance(part, dict) and part["timestamp"] == []
        for node in objects(part):
            if "source" in node:
                axis = node["timestamp"]
                assert isinstance(axis, list)
                observed.extend(axis)
    assert observed == local
