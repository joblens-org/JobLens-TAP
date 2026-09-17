"""详情高基数：真实转换器的稀疏轴与脏帧契约。"""
from datetime import datetime, timezone
from collections.abc import Iterator

import pytest
from pydantic import JsonValue

from backend.services.detail_models import ChartRequest
from backend.services.stream_detail import ChartPipeline, RawPoint
from backend.services.detail_aggregation import Envelope
from backend.services.detail_frames import DetailLimits, StateBudget, OutboundBudget, section_frames
from backend.services.detail_sparse import SparseDetailTree
from backend.tap.stream_protocol import StreamProtocolError


def objects(value: JsonValue) -> Iterator[dict[str, JsonValue]]:
    if isinstance(value, dict):
        yield value
        for child in value.values():
            yield from objects(child)


def _raw_pipeline(outputs: dict[str, str], max_points: int | None) -> ChartPipeline:
    chart = ChartRequest.model_validate(
        {
            "chart_id": "sparse",
            "outputs": outputs,
            "from": datetime.fromtimestamp(0, timezone.utc).isoformat(),
            "to": datetime.fromtimestamp(300, timezone.utc).isoformat(),
            "mode": "raw",
        }
    )
    return ChartPipeline(chart, max_points=max_points, since=None, cluster="")


def io_point(second: int, count: int = 1) -> RawPoint:
    return RawPoint(
        collector="new_io_usage", time=datetime.fromtimestamp(second, timezone.utc).isoformat(),
        data={"job_total": {"rchar": second}, "files": [
            {"path": f"/数据/{second}/{index}", "pos": second,
             "total": {"rchar": second},
             "processes": [{"pid": index + 1, "rchar": second, "source": "proc", "alive": True}]}
            for index in range(count)
        ]},
    )


def test_sparse_axes_when_many_files_observed_once() -> None:
    # 给定：150 桶、1000 个只出现一次的文件。
    state = _raw_pipeline({"job_io": "fileio"}, 300)
    _ = state.push(io_point(200, 1000))
    # 当：完成真实 IO 转换。
    frames = state.finish()
    # 则：包络也计入 256 KiB，嵌套对象仅保留真实桶。
    assert max(map(len, frames)) <= 256 * 1024
    entries = [Envelope.model_validate_json(frame).data for frame in frames]
    for entry in entries:
        if entry["aggregation"] != "raw":
            continue
        for node in objects(entry["payload"]):
            if "rchar" in node:
                axis = node["timestamp"]
                assert isinstance(axis, list) and len(axis) == 1


def test_dirty_stream_when_no_new_data_emits_nothing() -> None:
    """v2 等价：raw 按批 drain 增量发射；无新数据的下一批不再重发历史包络（detail-pipeline-performance）。"""
    # 给定：已发布的完整批次。
    state = _raw_pipeline({"job_io": "fileio"}, 300)
    _ = state.push(io_point(200))
    # 当：连续消费两个批次。
    first = state.drain()
    second = state.drain()
    # 则：没有重发历史树。
    assert first
    assert second == []


def test_newest_metadata_when_older_sample_shares_bucket() -> None:
    # 给定：同一路径的新旧元数据。
    state = _raw_pipeline({"job_io": "fileio"}, 2)
    newer = io_point(200)
    older = newer.model_copy(update={"time": datetime.fromtimestamp(100, timezone.utc).isoformat(),
                                    "data": {"files": [{"path": "/数据/200/0", "pos": 100}]}})
    # 当：按降序到达同一桶。
    _ = state.push(newer)
    _ = state.push(older)
    frames = [Envelope.model_validate_json(frame).data for frame in state.finish()]
    # 则：静态元数据也遵循最新实际时间。
    raw = next(frame for frame in frames if frame["aggregation"] == "raw")
    assert [node["size"] for node in objects(raw["payload"]) if "size" in node] == [200]


def test_leaf_when_older_adds_other_field_preserves_latest_epoch() -> None:
    # 给定：相同桶内各叶子拥有独立时间。
    tree = SparseDetailTree((0, 300), 1, StateBudget())
    tree.add(200, {"value": {"processes": {"1": {"rchar": [20], "alive": [True], "source": ["proc"]}}}})
    # 当：较老样本带来缺失字段，再到达中间样本。
    tree.add(100, {"value": {"processes": {"1": {"wchar": [10]}}}})
    tree.add(150, {"value": {"processes": {"1": {"rchar": [15], "wchar": [15]}}}})
    # 则：每个叶子分别取最新，字符串与布尔数组不变形。
    proc = next(node for node in objects(tree.build()) if "rchar" in node)
    assert proc["rchar"] == [20]
    assert proc["wchar"] == [15]
    assert proc["alive"] == [True]
    assert proc["source"] == ["proc"]


def test_state_budget_when_first_cell_exceeds_limit_rejects_before_insert() -> None:
    # 给定：只允许路径，不允许真实单元格。
    budget = StateBudget(DetailLimits(cells=0))
    tree = SparseDetailTree((0, 300), 150, budget)
    # 当、则：扩展状态前明确失败。
    with pytest.raises(StreamProtocolError, match="detail_state_budget"):
        tree.add(200, {"value": {"rchar": [1]}})
    assert budget.cells == 0


def test_frame_when_large_rows_split_keeps_ancestor_axes() -> None:
    # 给定：单字段具有可切分的多个大时间行。
    axis: list[JsonValue] = [str(index) for index in range(8)]
    rows: list[JsonValue] = ["中" * 20_000 for _ in axis]
    payload: dict[str, JsonValue] = {"timestamp": axis, "value": {"timestamp": axis, "source": rows}}
    # 当：编码完整包络。
    frames = list(section_frames({"payload": payload, "mode": "merge"}))
    # 则：轴同步切分，UTF-8 预算生效且总行数不变。
    assert max(map(len, frames)) <= 256 * 1024
    count = 0
    for frame in frames:
        patch = Envelope.model_validate_json(frame).data["payload"]
        assert isinstance(patch, dict)
        value = patch["value"]
        assert isinstance(value, dict)
        assert patch["timestamp"] == value["timestamp"]
        part = value["source"]
        assert isinstance(part, list)
        count += len(part)
    assert count == 8


def test_frame_when_indivisible_utf8_value_exceeds_budget_rejects() -> None:
    # 给定：不可分割的单个字符串。
    payload: dict[str, JsonValue] = {"timestamp": [], "name": "中" * 100_000}
    # 当、则：不能静默截断。
    with pytest.raises(StreamProtocolError, match="detail_indivisible_value"):
        _ = list(section_frames({"payload": payload}))


def test_outbound_when_budget_exhausted_reserves_terminal_headroom() -> None:
    # 给定：累计字节到达数据预算上限。
    budget = OutboundBudget()
    budget.bytes = 128 * 1024 * 1024 - 256 * 1024
    # 当、则：下一个数据帧失败，保留终止空间。
    with pytest.raises(StreamProtocolError, match="detail_outbound_budget"):
        _ = budget.accept(b"x")
