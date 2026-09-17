from datetime import datetime, timezone
import tracemalloc

import pytest
from pydantic import JsonValue

from backend.services.detail_aggregation import Envelope
from backend.services.detail_frames import StateBudget
from backend.services.detail_sparse import SparseDetailTree
from backend.services.detail_packing import packed_sections
from backend.services.detail_models import ChartRequest
from backend.services.stream_detail import ChartPipeline
from backend.tests.test_detail_sparse import io_point, objects


def _raw_pipeline(outputs: dict[str, str], max_points: int) -> ChartPipeline:
    chart = ChartRequest.model_validate(
        {
            "chart_id": "sparse-contract",
            "outputs": outputs,
            "from": datetime.fromtimestamp(0, timezone.utc).isoformat(),
            "to": datetime.fromtimestamp(300, timezone.utc).isoformat(),
            "mode": "raw",
        }
    )
    return ChartPipeline(chart, max_points=max_points, since=None, cluster="")


def test_metadata_patch_has_actual_local_epoch() -> None:
    # 给定：元数据晚于根历史样本。
    tree = SparseDetailTree((0, 300), 150, StateBudget())
    tree.add(201, {"value": {"fileMeta": {"/x": {"size": 9, "mount_point": "/"}}}})
    # 当：生成脏补丁。
    patches = list(tree.patches())
    # 则：标量 size 与静态 mount_point 各自成叶，值保留且携带实际局部时间。
    epoch = [datetime.fromtimestamp(201, timezone.utc).isoformat()]
    sized = [node for patch in patches for node in objects(patch) if "size" in node]
    mounted = [node for patch in patches for node in objects(patch) if "mount_point" in node]
    assert sized and mounted
    for node in sized:
        assert node["size"] == 9
        assert node["timestamp"] == epoch
    for node in mounted:
        assert node["mount_point"] == "/"
        assert node["timestamp"] == epoch


def test_histogram_grid_only_completed_at_final() -> None:
    # 给定：降序累积直方图。
    tree = SparseDetailTree((0, 300), 3, StateBudget())
    tree.add(250, {"value": {"read_hist": [[9, 8]]}})
    # 当：前两批仅有真实观察。
    first = list(tree.patches())
    tree.add(150, {"value": {"read_hist": [[5, 4]]}})
    second = list(tree.patches())
    # 则：结束前无补零网格，结束后才补齐。
    assert first == [] and second == []
    final = list(tree.patches(final=True))
    assert next(node["read_hist"] for patch in final for node in objects(patch) if "read_hist" in node) == [[0, 0], [5, 4], [9, 8]]


def test_summary_precedes_packed_nested_frames() -> None:
    """v2 等价：包络摘要与稀疏树补丁由单遍 raw 路径 drain 一次产出，摘要仍先于嵌套帧（detail-pipeline-performance）。"""
    # 给定：1000 个文件的真实转换。
    state = _raw_pipeline({"job_io": "fileio"}, 300)
    _ = state.push(io_point(200, 1000))
    # 当：读取线上增量生成器。
    frames = state.drain()
    # 则：图表先画，详情按有界批次打包。
    first = Envelope.model_validate_json(frames[0]).data
    assert first["aggregation"] in ("min", "max")
    assert len(frames) < 30
    assert max(map(len, frames)) <= 256 * 1024


def test_fixed_nested_histogram_preserves_dense_final_cumulative_grid() -> None:
    # 给定：固定操作直方图与降序流式水位。
    tree = SparseDetailTree((0, 300), 3, StateBudget())
    tree.streaming = True
    tree.add(250, {"value": {"latency_hist": {"open": [[9, 8]]}}})
    assert list(tree.patches()) == []
    # 当：降序较老桶到达。
    tree.add(50, {"value": {"latency_hist": {"open": [[3, 2]]}}})
    assert list(tree.patches()) == []
    patches = list(tree.patches(final=True))
    # 则：最终按根网格carry-forward，保留已发布水位前的最新观察。
    node = next(node for patch in patches for node in objects(patch) if "open" in node)
    assert node["open"] == [[3, 2], [3, 2], [9, 8]]
    assert node["timestamp"] == tree.timestamps


@pytest.mark.parametrize("max_points", [300, 1899])
def test_rotating_14041_pids_fit_real_state(max_points: int) -> None:
    # 给定：真实故障的基数，每批160个PID、每PID六叶、只观察一次。
    tracemalloc.start()
    budget = StateBudget()
    tree = SparseDetailTree((0, 300), max_points // 2, budget)
    seen: set[str] = set()
    total = 0
    # 当：降序批次累加并消费补丁。
    for start in range(0, 14041, 160):
        processes: dict[str, JsonValue] = {str(pid): {"rchar": [pid], "wchar": [pid], "syscr": [pid], "syscw": [pid], "source": ["proc"], "alive": [True]} for pid in range(start, min(start + 160, 14041))}
        tree.add(299 - start / 160, {"value": {"processes": processes}})
        for frame in packed_sections({"aggregation": "raw", "mode": "merge"}, tree.patches()):
            assert len(frame) <= 256 * 1024
            patch = Envelope.model_validate_json(frame).data["payload"]
            for node in objects(patch):
                procs = node.get("processes")
                if isinstance(procs, dict):
                    seen.update(procs)
            total += len(frame)
    current, peak = tracemalloc.get_traced_memory()
    tracemalloc.stop()
    # 则：完整保留，实际内存及输出均受32MiB约束。
    assert len(seen) == 14041
    assert total < 32 * 1024 * 1024
    assert peak < 32 * 1024 * 1024
    print(f"pids=14041 max_points={max_points} current={current} peak={peak} output={total} accounting={budget.bytes}")
