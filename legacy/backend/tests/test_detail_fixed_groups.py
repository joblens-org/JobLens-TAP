import pytest
from pydantic import JsonValue

from backend.services.detail_frames import StateBudget
from backend.services.detail_sparse import SparseDetailTree, assign
from backend.tests.test_detail_sparse import objects


@pytest.mark.parametrize("path", [("value", "ops", "open", "calls_rate"), ("summary", "devices", "GPU0", "gpu_util"), ("devices", "GPU0", "gpu_util")])
def test_fixed_metric_group_retains_dense_grid_across_watermarks(path: tuple[str, ...]) -> None:
    # 给定：固定指标组的最新桶已经交付。
    tree = SparseDetailTree((0, 300), 3, StateBudget())
    tree.streaming = True
    latest: dict[str, JsonValue] = {}
    assign(latest, path, [9])
    tree.add(250, latest)
    _ = list(tree.patches())
    # 当：跨水位加入最旧桶。
    oldest: dict[str, JsonValue] = {}
    assign(oldest, path, [3])
    tree.add(50, oldest)
    patches = list(tree.patches())
    # 则：旧桶与新桶仍按完整根网格定位。
    node = next(node for patch in patches for node in objects(patch) if path[-1] in node)
    assert node[path[-1]] == [3, None, 9]
    assert node["timestamp"] == tree.timestamps
    assert patches[0]["timestamp"] == tree.timestamps


def test_gpu_static_fields_do_not_replace_dense_temporal_axis() -> None:
    # 给定：GPU固定时序和实际时间201的静态标签共存。
    tree = SparseDetailTree((0, 300), 3, StateBudget())
    tree.add(201, {"summary": {"gpu_count": 1, "avg_gpu_util": [8]}, "devices": {"GPU0": {"gpu_name": "A100", "gpu_util": [9]}}})
    # 当：合并快照中的指标与标签。
    result = tree.build()
    # 则：标签仍为标量，不能将任何密集组轴替换为实际时间。
    for node in objects(result):
        if "gpu_util" in node or "avg_gpu_util" in node:
            assert node["timestamp"] == tree.timestamps
    assert next(node["gpu_name"] for node in objects(result) if "gpu_name" in node) == "A100"


@pytest.mark.parametrize("parent", [("value", "processes", "1"), ("value", "fileIO", "/x", "1")])
def test_dynamic_group_stays_sparse(parent: tuple[str, ...]) -> None:
    # 给定：动态PID仅观察一个桶。
    tree = SparseDetailTree((0, 300), 3, StateBudget())
    payload: dict[str, JsonValue] = {}
    assign(payload, (*parent, "rchar"), [7])
    tree.add(201, payload)
    # 当：生成增量。
    patches = list(tree.patches())
    # 则：根轴无更新，动态对象独立稀疏。
    assert all(patch["timestamp"] == [] for patch in patches)
    node = next(node for patch in patches for node in objects(patch) if "rchar" in node)
    assert node["timestamp"] == [tree.timestamps[2]]
    assert node["rchar"] == [7]
