import json
import tracemalloc
from datetime import datetime, timezone

import pytest
from pydantic import JsonValue

from backend.services.detail_models import ChartRequest
from backend.services.stream_detail import ChartPipeline, RawPoint
from backend.tap.stream_protocol import StreamProtocolError


def _pipeline(outputs: dict[str, str], start: float, end: float) -> ChartPipeline:
    chart = ChartRequest.model_validate(
        {
            "chart_id": "transform",
            "outputs": outputs,
            "from": datetime.fromtimestamp(start, timezone.utc).isoformat(),
            "to": datetime.fromtimestamp(end, timezone.utc).isoformat(),
            "mode": "raw",
        }
    )
    return ChartPipeline(chart, max_points=None, since=None, cluster="")


def point(second: int, counter: int) -> RawPoint:
    read_hist: list[JsonValue] = [counter] * 48
    write_hist: list[JsonValue] = [counter] * 48
    return RawPoint(collector="new_io_usage", time=f"2026-01-01T00:00:{second:02d}Z",
                    data={"job_total": {"syscr": counter, "syscw": counter},
                          "job_latency": {"read_hist": read_hist, "write_hist": write_hist}})


def test_iops_when_descending_batches_no_longer_fabricated_from_predecessor() -> None:
    """v2 等价：BFF 侧 IOPS 前驱差分已随单遍管线移除，降序前驱不得合成 read_iops（detail-pipeline-performance）。"""
    state = _pipeline({"job_io": "fileio", "job_io_latency": "fileio"}, start=0, end=100)
    state.push(point(20, 100))
    state.push(point(10, 60))
    sampled = [json.loads(chunk) for chunk in state.finish()]
    io_frames = [item["data"] for item in sampled if item["data"]["output"] == "job_io"]
    assert io_frames
    # v1 会由 (20,100)→(10,60) 合成 read_iops=(100-60)/10s=4.0；v2 不得再合成数值。
    for data in io_frames:
        value = data["payload"]["value"]
        for leaf in ("read_iops", "write_iops"):
            assert not any(
                isinstance(entry, (int, float)) and not isinstance(entry, bool)
                for entry in value.get(leaf, [])
            ), (leaf, value.get(leaf))


def test_histogram_when_streaming_preserves_all_cumulative_buckets() -> None:
    from backend.collectors.registry import COLLECTOR_REGISTRY
    keys = [out["key"] for out in COLLECTOR_REGISTRY["new_io_usage"]["outputs"] if "latency" in out["key"]]
    assert keys
    state = _pipeline({keys[0]: "fileio"}, start=0, end=100)
    state.push(point(20, 100))
    state.push(point(10, 60))
    sections = [json.loads(chunk)["data"] for chunk in state.finish()]
    hist = next(
        section for section in sections
        if section["output"] == keys[0] and section["aggregation"] == "raw"
    )
    assert [100] * 48 in hist["payload"]["value"]["read_hist"]


@pytest.mark.parametrize("counter", [100, 999])
def test_iops_when_duplicate_snapshots_keeps_first_complete_sample(counter: int) -> None:
    # 给定：同一秒有重复快照，较早秒的样本也可能重复。
    selection = {"job_io": "fileio", "job_io_latency": "fileio"}
    expected = _pipeline(selection, start=0, end=100)
    state = _pipeline(selection, start=0, end=100)
    for second, total in ((20, 100), (10, 60), (0, 20)):
        expected.push(point(second, total))

    # 当：重复项（含同时刻异时区表示）到达。
    for second, total in ((20, 100), (10, 60), (0, 20)):
        state.push(point(second, total))
        state.push(point(second, counter))
        state.push(point(second, total).model_copy(update={"time": f"2026-01-01T08:00:{second:02d}+08:00"}))

    # 则：identity 去重保留先到者，输出与只输入各秒第一份快照完全一致。
    assert state.finish() == expected.finish()


def test_order_when_duplicate_is_followed_by_newer_sample_still_fails() -> None:
    # 给定：合法降序输入。
    state = _pipeline({"job_io": "fileio"}, start=0, end=100)
    state.push(point(20, 100))
    state.push(point(10, 60))
    state.push(point(10, 999))
    # 当、则：重复去重不能放过真正的时间乱序。
    with pytest.raises(StreamProtocolError, match="raw_order"):
        state.push(point(15, 80))


def test_transform_memory_when_records_grow_keeps_bounded_state() -> None:
    """v2 等价：不再逐记录保留 pending 前驱，raw 路径只保留单条 gauge 序列（detail-pipeline-performance）。"""
    state = _pipeline({"job_cpu": "resources"}, start=0, end=100000)
    tracemalloc.start()
    for index in range(10000, 0, -1):
        raw = RawPoint(collector="cpumem", time=f"2026-01-01T00:{index // 60 % 60:02d}:{index % 60:02d}Z",
                       data={"summary": {"cpuPercent": index}})
        # 使用跨小时唯一时间，避免测试输入本身逆序回绕。
        raw = raw.model_copy(update={"time": datetime.fromtimestamp(index, timezone.utc).isoformat()})
        state.push(raw)
    current, peak = tracemalloc.get_traced_memory()
    tracemalloc.stop()
    assert len(state.raw_lane.gauges) == 1
    assert current < 2 * 1024 * 1024
    assert peak < 4 * 1024 * 1024
    print(f"transform 10000 records: current={current} peak={peak} bytes")
