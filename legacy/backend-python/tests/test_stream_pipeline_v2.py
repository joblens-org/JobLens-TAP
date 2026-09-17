"""v2 单遍分桶管线回归（todo #6）：金标等价、降序重放、帧数与字节契约。

覆盖矩阵（与任务验收一一对应）：
1. GOLDEN EQUALITY：管线输出 vs 测试内独立 naive 参考（全量读入、按 epoch 桶
   分组、min/max、diff-then-sum 直方图、last-wins 快照）——零共享代码。
2. DESCENDING INPUT：真实 v1 fixture（12,145,743 字节基线的时间轴）经
   collector_messages 桩降序重放，零 ClosedBucketError 且桶内容与参考一致。
3. FRAME COUNT：输出帧数 ≤ 非空桶数 + 2（v1 同数据 ~641 帧，放大根因消除）。
4. RAW MODE PAYLOAD：同数据 raw 表示的总字节远小于 v1 基线（实测记录）。
5. BYTE LOCK：前缀字节先于点数阈值触顶 → 整图锁定 raw，无分桶帧，锁定后
   超点数不报错。
6. TAIL CONTRACT：尾桶 tail_incomplete=true 且 covered_until=尾桶起点；
   无尾桶时 covered_until == to。
7. HISTOGRAM PREDECESSOR：窗口前驱注入 → 首桶完整 delta 且不物化额外桶。
8. UPSTREAM ERROR：中途 Error 帧保留已输出内容，done.complete=False。
"""
import json
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

import anyio
import pytest

from backend.services.detail_buckets import ClosedBucketError
from backend.services.detail_collectors import BranchPlan
from backend.services.detail_models import ChartRequest, DetailSelection, RawPoint, instant
from backend.services.detail_protocol import (
    META_BUCKET_WIDTH_MS,
    META_REPRESENTATION,
    META_TAIL_INCOMPLETE,
    META_TARGET_POINTS,
)
from backend.services.stream_detail import ChartPipeline, detail_stream
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery
from backend.tap.stream_protocol import Done, DoneData, Error, ErrorData, Meta, Records

FIXTURE = Path(__file__).parent / "fixtures" / "detail_v1" / "job-9634567.0-20260916T141533Z-1.ndjson"
V1_BASELINE_BYTES = 12_145_743
BASE = instant("2026-01-01T00:00:00Z")


def _ts(second: float) -> str:
    """窗口相对秒 → ISO 时间（BASE 起，负值为窗口前驱样本）。"""
    return datetime.fromtimestamp(BASE + second, timezone.utc).isoformat()


def _chart(**overrides: Any) -> ChartRequest:
    body: dict[str, Any] = {
        "chart_id": "chart",
        "outputs": {"job_cpu": "resources", "job_io_latency": "fileio"},
        "from": "2026-01-01T00:00:00Z",
        "to": "2026-01-01T01:00:00Z",
        "bucket_width_ms": 60_000,
        "target_points": 30,
        "mode": "auto",
    }
    body.update(overrides)
    return ChartRequest.model_validate(body)


def _query() -> StreamQuery:
    return StreamQuery(
        QueryIdentity("u", "c", "detail"),
        (
            ("cluster", "c"),
            ("from", "2026-01-01T00:00:00Z"),
            ("to", "2026-01-01T01:00:00Z"),
            ("job", "j"),
        ),
    )


def _plan(chart_ids: tuple[str, ...] = ("chart",)) -> BranchPlan:
    return BranchPlan("cpumem", ("data.summary.cpuPercent",), "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", chart_ids)


def _install_stub(monkeypatch: pytest.MonkeyPatch, branches: list[list[Any]], *, error_at: int | None = None) -> None:
    """把 collector_messages 替换为按分支顺序回放预构消息的桩。

    error_at：在第 N 个 Records 之后注入 Error 帧，并把最终 Done 置为
    upstream_partial（真实链路中 Error 帧总是伴随 incomplete 的 Done）。
    """

    async def stub(client: object, query: StreamQuery, selection: DetailSelection):
        emitted = 0
        for branch in branches:
            for message in branch:
                if error_at is not None and emitted == error_at and isinstance(message, Done):
                    yield _plan(), Error(type="error", data=ErrorData(kind="upstream", message="boom"))
                    message = _done(complete=False)
                if isinstance(message, Records):
                    emitted += 1
                yield _plan(), message

    monkeypatch.setattr("backend.services.detail_collectors.collector_messages", stub)


async def _run(query: StreamQuery, selection: DetailSelection) -> list[dict]:
    return [
        json.loads(chunk)
        async for chunk in detail_stream(_NullClient(), query, selection)
    ]


class _NullClient:
    pass


def _records(records: list[RawPoint]) -> Records:
    return Records(type="records", data={"records": [r.model_dump() for r in records], "returned": len(records)})


def _done(complete: bool = True) -> Done:
    return Done(type="done", data=DoneData(
        complete=complete, truncated=not complete, returned=0,
        stop_reason="exhausted" if complete else "upstream_partial",
    ))


def _cpu_point(second: float, value: float, host: str = "h") -> RawPoint:
    return RawPoint(collector="cpumem", time=_ts(second), host=host,
                    data={"summary": {"cpuPercent": value}})


def _hist_point(second: float, counter: float, host: str = "h") -> RawPoint:
    return RawPoint(collector="new_io_usage", time=_ts(second), host=host,
                    data={"job_latency": {"read_hist": [counter, counter + 1],
                                          "write_hist": [counter]}})


def _io_point(second: float, rchar: float, hist: float | None = None, host: str = "h") -> RawPoint:
    data: dict[str, Any] = {
        "job_total": {"rchar": rchar, "rchar_speed": rchar},
        "files": [
            {
                "path": "/data/x",
                "pos": rchar,
                "total": {"rchar": rchar},
                "processes": [{"pid": 1, "rchar": rchar, "source": "proc", "alive": True}],
            }
        ],
    }
    if hist is not None:
        data["job_latency"] = {"read_hist": [hist, hist + 1], "write_hist": [hist]}
    return RawPoint(collector="new_io_usage", time=_ts(second), host=host, data=data)


# ---------------------------------------------------------------------------
# 独立 naive 参考实现（与 backend.services.detail_buckets 零共享代码——
# 金标等价的意义正在于此：两套独立实现对同一输入必须给出相同桶摘要）
# ---------------------------------------------------------------------------

def naive_buckets(
    samples: list[tuple[int, str, str, str, Any]],
    width_ms: int,
    predecessors: dict[tuple[str, str], tuple[int, list[float]]] | None = None,
) -> dict[int, dict[str, Any]]:
    """读全部样本入内存，按 epoch 桶分组：
    - scalar/counter → 每桶 {min, max}
    - histogram → 每流按 ts 排序后 last_in_bucket − last_before_bucket，
      负增量钳 0，多流逐元素 SUM；首桶无前驱且 ≥2 样本取 last−first，
      单样本取 None
    - detail → 桶内最后样本快照（last-wins）
    """
    predecessors = predecessors or {}
    buckets: dict[int, dict[str, Any]] = {}
    for ts_ms, kind, metric, series, value in samples:
        bucket_id = ts_ms // width_ms
        bucket = buckets.setdefault(bucket_id, {})
        if kind in ("scalar", "counter"):
            current = bucket.get(metric)
            if current is None:
                bucket[metric] = {"min": value, "max": value}
            else:
                bucket[metric] = {"min": min(current["min"], value), "max": max(current["max"], value)}
        elif kind == "detail":
            bucket[metric] = value
    hist_streams: dict[tuple[str, str], list[tuple[int, list[float]]]] = {}
    for ts_ms, kind, metric, series, value in samples:
        if kind == "histogram":
            hist_streams.setdefault((metric, series), []).append((ts_ms, value))
    for (metric, series), observations in hist_streams.items():
        observations.sort()
        pred = predecessors.get((metric, series))
        for index, (ts_ms, row) in enumerate(observations):
            bucket_id = ts_ms // width_ms
            bucket = buckets.setdefault(bucket_id, {})
            later_same_bucket = any(
                other_ts // width_ms == bucket_id
                for other_ts, _ in observations[index + 1:]
            )
            if later_same_bucket:
                continue  # 每流每桶只取最后一个样本参与差分
            base = None
            earlier = [r for t, r in observations[:index] if t // width_ms < bucket_id]
            if earlier:
                base = earlier[-1]
            elif pred is not None:
                base = pred[1]
            else:
                # verdict (d).4b：无前驱且桶内 ≥2 样本 → last − first
                #（丢弃首样本之前的部分区间，不冒充完整区间）
                in_bucket = [r for t, r in observations if t // width_ms == bucket_id]
                if len(in_bucket) >= 2:
                    base = in_bucket[0]
            cell = bucket.setdefault(metric, {})
            if base is None:
                cell.setdefault("series", {})[series] = None
            else:
                cell.setdefault("series", {})[series] = [
                    max(0.0, later - earlier) for later, earlier in zip(row, base)
                ]
    for bucket in buckets.values():
        for metric, cell in list(bucket.items()):
            if isinstance(cell, dict) and "series" in cell:
                total: list[float] | None = None
                for row in cell["series"].values():
                    if row is None:
                        continue
                    total = row.copy() if total is None else [a + b for a, b in zip(total, row)]
                bucket[metric] = total
    return buckets


def _extract_bucket_frames(frames: list[dict], output: str) -> list[dict]:
    sections = [
        frame["data"] for frame in frames
        if frame["type"] == "section"
        and frame["data"]["output"] == output
        and frame["data"].get(META_REPRESENTATION) == "bucket"
    ]
    sections.sort(key=lambda data: data["payload"]["timestamp"][0])
    return sections


def _merged_band(sections: list[dict], metric: str) -> tuple[list[str], list[Any]]:
    stamps: list[str] = []
    values: list[Any] = []
    for data in sections:
        stamps.extend(data["payload"]["timestamp"])
        values.extend(data["payload"]["value"].get(metric, []))
    return stamps, values


# ---------------------------------------------------------------------------
# 1. GOLDEN EQUALITY
# ---------------------------------------------------------------------------

def test_golden_bucket_output_matches_independent_naive_reference(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    async def run() -> None:
        samples: list[tuple[int, str, str, str, Any]] = []
        points: list[RawPoint] = []
        # 每 20s 一个样本、300s 桶宽：cpu 标量、io 计数器+明细、累积直方图。
        # 同 collector 的维度合入单条记录（真实 TAP 形态：每 collector 每秒
        # 一条快照；拆成多条同 ts 记录会被 identity 去重正确丢弃）
        for second in range(0, 3600, 20):
            cpu = 5.0 + (second % 400) / 40.0
            rchar = 1000.0 + second * 3.0
            hist = float(second // 20)
            points.append(_cpu_point(second, cpu))
            points.append(_io_point(second, rchar, hist))
            samples.append((second * 1000, "scalar", "job_cpu", "", cpu))
            samples.append((second * 1000, "counter", "read_bytes_total", "", rchar))
            samples.append((second * 1000, "scalar", "read_speed", "", rchar))
            samples.append((second * 1000, "detail", "fileIO", "", {"p": {"rchar": [rchar]}}))
            samples.append((second * 1000, "histogram", "read_hist", "h", [hist, hist + 1]))
            samples.append((second * 1000, "histogram", "write_hist", "h", [hist]))
        # 降序喂入（TAP 真实顺序）
        records = sorted(points, key=lambda p: -instant(p.time))
        _install_stub(monkeypatch, _recorder_branches(records))
        chart = _chart(outputs={"job_cpu": "resources", "job_io": "fileio", "job_io_latency": "fileio"})
        frames = [json.loads(chunk) async for chunk in detail_stream(
            _NullClient(), _query(), DetailSelection(outputs=chart.outputs, charts=(chart,))
        )]
        expected = naive_buckets(samples, 60_000)
        stamps, cpu_band = _merged_band(_extract_bucket_frames(frames, "job_cpu"), "job_cpu")
        bucket_starts = sorted(expected)
        assert stamps == [_ts(b * 60) for b in bucket_starts]
        for index, bucket_id in enumerate(bucket_starts):
            want = expected[bucket_id].get("job_cpu")
            assert cpu_band[index] == want, (bucket_id, cpu_band[index], want)
        _, rchar_band = _merged_band(_extract_bucket_frames(frames, "job_io"), "read_bytes_total")
        for index, bucket_id in enumerate(bucket_starts):
            want = expected[bucket_id].get("read_bytes_total")
            assert rchar_band[index] == want
        # detail last-wins：每桶快照的 _total.rchar 等于该桶最后一个样本的
        # rchar（独立按桶取最后 counter 计算，不经 adapt/管线）
        last_rchar: dict[int, float] = {}
        for ts_ms, kind, _metric, _series, value in samples:
            if kind == "counter":
                last_rchar[ts_ms // 60_000] = float(value)
        _, fileio_snapshots = _merged_band(_extract_bucket_frames(frames, "job_io"), "fileIO")
        for index, bucket_id in enumerate(bucket_starts):
            snapshot = fileio_snapshots[index]
            want = last_rchar.get(bucket_id)
            if want is None:
                assert snapshot is None
            else:
                assert isinstance(snapshot, dict)
                total = snapshot["/data/x"]["_total"]["rchar"]
                assert total == [want]
        _, read_rows = _merged_band(_extract_bucket_frames(frames, "job_io_latency"), "read_hist")
        for index, bucket_id in enumerate(bucket_starts):
            want = expected[bucket_id].get("read_hist")
            assert read_rows[index] == want, (bucket_id, read_rows[index], want)

    anyio.run(run)


def _recorder_branches(records: list[RawPoint], batch_size: int = 64) -> list[list[Any]]:
    """按批切分记录，返回单分支消息序列（meta + records 批 + done）。"""
    branch: list[Any] = [Meta(type="meta", data={})]
    for start in range(0, len(records), batch_size):
        branch.append(_records(records[start:start + batch_size]))
    branch.append(_done())
    return [branch]


# ---------------------------------------------------------------------------
# 2. DESCENDING INPUT（真实 fixture 时间轴降序重放）
# ---------------------------------------------------------------------------

@pytest.fixture(scope="module")
def fixture_samples() -> list[RawPoint]:
    """从 v1 基线 fixture 提取 envelope 时间轴，构造三 collector 样本（降序）。"""
    stamps: list[str] = []
    cpu_values: list[Any] = []
    mem_values: list[Any] = []
    net_send: list[Any] = []
    io_speed: list[Any] = []
    with FIXTURE.open(encoding="utf-8") as handle:
        for line in handle:
            frame = json.loads(line)
            if frame["type"] != "section" or frame["data"].get("aggregation") != "min":
                continue
            data = frame["data"]
            payload = data["payload"]
            if data["output"] == "job_cpu":
                stamps = payload["timestamp"]
                cpu_values = payload["value"]
            elif data["output"] == "job_mem":
                mem_values = payload["value"]
            elif data["output"] == "job_net":
                net_send = payload["value"]["send_rate"]
            elif data["output"] == "job_io":
                io_speed = payload["value"]["read_speed"]
    assert stamps, "fixture envelope 时间轴缺失"
    points: list[RawPoint] = []
    for index, stamp in enumerate(stamps):
        cpu = cpu_values[index] if index < len(cpu_values) else None
        mem = mem_values[index] if index < len(mem_values) else None
        send = net_send[index] if index < len(net_send) else None
        speed = io_speed[index] if index < len(io_speed) else None
        if cpu is not None and mem is not None:
            points.append(RawPoint(collector="cpumem", time=stamp, host="bws0986",
                                   data={"summary": {"cpuPercent": cpu, "mem_rss_kb": mem}}))
        if send is not None:
            points.append(RawPoint(collector="net", time=stamp, host="bws0986",
                                   data={"summary": {"connections": [{"send_rate": send, "recv_rate": send / 2}]}}))
        if speed is not None:
            counter = float(index)
            points.append(RawPoint(collector="new_io_usage", time=stamp, host="bws0986",
                                   data={"job_total": {"rchar_speed": speed, "rchar": 1000.0 + index * 7.0},
                                         "job_latency": {"read_hist": [counter + b for b in range(8)],
                                                         "write_hist": [counter / 2 + b for b in range(8)]}}))
    points.sort(key=lambda p: -instant(p.time))
    return points


def test_descending_replay_produces_reference_equal_buckets_without_closed_errors(
    monkeypatch: pytest.MonkeyPatch, fixture_samples: list[RawPoint]
) -> None:
    async def run() -> None:
        _install_stub(monkeypatch, _recorder_branches(fixture_samples))
        chart = _chart(
            outputs={"job_cpu": "resources", "job_io": "fileio", "job_io_latency": "fileio"},
            bucket_width_ms=30_000,
            target_points=16,
            **{
                "from": "2026-09-16T14:15:33Z",
                "to": "2026-09-16T15:15:33Z",
            },
        )
        pipeline = ChartPipeline(chart, max_points=None, since=None, cluster="c")
        # 降序重放不得触发 ClosedBucketError（升序喂入由管线的桶暂存/重放保证）
        for point in fixture_samples:
            pipeline.push(point)
        frames = [json.loads(chunk) for chunk in pipeline.finish()]
        reference = naive_buckets(_reference_samples(fixture_samples), 30_000)
        starts = sorted(reference)
        stamps, cpu_band = _merged_band(_extract_bucket_frames(frames, "job_cpu"), "job_cpu")
        assert stamps == [_iso_ms(b * 30_000) for b in starts]
        for index, bucket_id in enumerate(starts):
            assert cpu_band[index] == reference[bucket_id].get("job_cpu")
        assert pipeline.representation == "bucket"

    anyio.run(run)


def _iso_ms(ms: int) -> str:
    return datetime.fromtimestamp(ms / 1000, timezone.utc).isoformat()


def _reference_samples(points: list[RawPoint]) -> list[tuple[int, str, str, str, Any]]:
    samples: list[tuple[int, str, str, str, Any]] = []
    for point in points:
        ts_ms = int(instant(point.time) * 1000)
        data = point.data
        if point.collector == "cpumem":
            summary = data.get("summary") or {}
            cpu, mem = summary.get("cpuPercent"), summary.get("mem_rss_kb")
            if isinstance(cpu, (int, float)):
                samples.append((ts_ms, "scalar", "job_cpu", "", float(cpu)))
            if isinstance(mem, (int, float)):
                samples.append((ts_ms, "scalar", "job_mem", "", float(mem)))
        elif point.collector == "net":
            conns = (data.get("summary") or {}).get("connections") or [{}]
            send = conns[0].get("send_rate")
            if isinstance(send, (int, float)):
                samples.append((ts_ms, "scalar", "send_rate", "", float(send)))
            recv = conns[0].get("recv_rate")
            if isinstance(recv, (int, float)):
                samples.append((ts_ms, "scalar", "recv_rate", "", float(recv)))
        else:
            total = data.get("job_total") or {}
            rchar = total.get("rchar")
            if isinstance(rchar, (int, float)):
                samples.append((ts_ms, "counter", "read_bytes_total", "", float(rchar)))
            speed = total.get("rchar_speed")
            if isinstance(speed, (int, float)):
                samples.append((ts_ms, "scalar", "read_speed", "", float(speed)))
            latency = data.get("job_latency") or {}
            read_hist = latency.get("read_hist")
            if isinstance(read_hist, list):
                samples.append((ts_ms, "histogram", "read_hist", point.host or "", [float(x) for x in read_hist]))
            write_hist = latency.get("write_hist")
            if isinstance(write_hist, list):
                samples.append((ts_ms, "histogram", "write_hist", point.host or "", [float(x) for x in write_hist]))
    return samples


# ---------------------------------------------------------------------------
# 3. FRAME COUNT
# ---------------------------------------------------------------------------

def test_frame_count_bounded_by_nonempty_buckets_plus_two(
    monkeypatch: pytest.MonkeyPatch, fixture_samples: list[RawPoint]
) -> None:
    async def run() -> None:
        _install_stub(monkeypatch, _recorder_branches(fixture_samples))
        chart = _chart(
            outputs={"job_cpu": "resources", "job_io_latency": "fileio"},
            bucket_width_ms=30_000,
            target_points=16,
        )
        pipeline = ChartPipeline(chart, max_points=None, since=None, cluster="c")
        for point in fixture_samples:
            pipeline.push(point)
        frames = [json.loads(chunk) for chunk in pipeline.finish()]
        non_empty = len({
            int(instant(p.time) * 1000) // 30_000
            for p in fixture_samples
            if p.collector in ("cpumem", "new_io_usage")
        })
        # v1 同数据 ~641 帧（records×charts 次包络重发）；v2 ≤ 非空桶 + 2
        assert len(frames) <= non_empty + 2, (len(frames), non_empty)

    anyio.run(run)


# ---------------------------------------------------------------------------
# 4. RAW MODE PAYLOAD
# ---------------------------------------------------------------------------

def test_raw_mode_payload_is_small_fraction_of_v1_baseline(
    monkeypatch: pytest.MonkeyPatch, fixture_samples: list[RawPoint]
) -> None:
    async def run() -> None:
        _install_stub(monkeypatch, _recorder_branches(fixture_samples))
        chart = _chart(mode="raw", outputs={"job_cpu": "resources", "job_io": "fileio", "job_io_latency": "fileio"})
        pipeline = ChartPipeline(chart, max_points=None, since=None, cluster="c")
        chunks: list[bytes] = []
        for start in range(0, len(fixture_samples), 64):
            for point in fixture_samples[start:start + 64]:
                pipeline.push(point)
            chunks.extend(pipeline.drain())
        chunks.extend(pipeline.finish())
        raw_bytes = sum(len(chunk) for chunk in chunks)
        # 实测记录于 .omo/evidence/task-6-detail-pipeline-performance.txt
        assert raw_bytes < V1_BASELINE_BYTES // 10, raw_bytes
        frames = [json.loads(chunk) for chunk in chunks]
        assert any(f["data"].get(META_REPRESENTATION) == "raw" for f in frames if f["type"] == "section")

    anyio.run(run)


# ---------------------------------------------------------------------------
# 5. BYTE LOCK
# ---------------------------------------------------------------------------

def test_byte_lock_locks_chart_to_raw_and_excess_points_are_not_an_error(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_CHART_BUFFER_BYTES", "4096")
    async def run() -> None:
        wide = _io_point(0, 0)
        wide = wide.model_copy(update={"data": {"job_total": {"rchar": 1},
                                                "files": [{"path": "/宽文档/" + "x" * 400, "pos": 1,
                                                           "total": {"rchar": 1},
                                                           "processes": [{"pid": i, "rchar": 1, "source": "proc", "alive": True} for i in range(40)]}]}})
        _install_stub(monkeypatch, [[
            Meta(type="meta", data={}),
            _records([wide.model_copy(update={"time": _ts(s)}) for s in range(300, 0, -1)]),
            _done(),
        ]])
        chart = _chart(target_points=50)
        frames = [json.loads(chunk) async for chunk in detail_stream(
            _NullClient(), _query(), DetailSelection(outputs=chart.outputs, charts=(chart,))
        )]
        done = frames[-1]
        assert done["type"] == "done"
        assert done["data"]["resolution"][META_REPRESENTATION] == "raw"
        assert not any(
            frame["type"] == "section" and frame["data"].get(META_REPRESENTATION) == "bucket"
            for frame in frames
        )

    anyio.run(run)


def test_prefix_buffer_released_after_mode_decision(monkeypatch: pytest.MonkeyPatch) -> None:
    """stale_state：判定完成后前缀缓冲必须释放，不得随流增长。"""
    pipeline = ChartPipeline(_chart(), max_points=None, since=None, cluster="c")
    for second in range(3600, 0, -1):
        pipeline.push(_cpu_point(second, second % 100))
    assert pipeline.representation == "bucket"
    assert pipeline.prefix == [] and pipeline.prefix_bytes == 0 and not pipeline.positions


# ---------------------------------------------------------------------------
# 6. TAIL CONTRACT
# ---------------------------------------------------------------------------

def test_tail_bucket_marks_incomplete_and_covered_until_is_bucket_start() -> None:
    pipeline = ChartPipeline(_chart(), max_points=None, since=None, cluster="c")
    # to=01:00:00，最后样本 00:59:30 落在 [00:59, 01:00) 桶——桶终点 == to，
    # 非尾桶；补一个视角：窗口内只有到 00:58 的数据时 flush 桶终点 00:59 < to
    for minute in range(59, -1, -1):
        pipeline.push(_cpu_point(minute * 60 + 30, float(minute)))
    frames = [json.loads(chunk) for chunk in pipeline.finish()]
    sections = _extract_bucket_frames(frames, "job_cpu")
    assert not any(data.get(META_TAIL_INCOMPLETE) for data in sections)
    assert pipeline.covered_until == "2026-01-01T01:00:00Z"

    # 尾桶视角：最后样本落在 [00:59, 01:00) 桶但 to 在桶中间（59.5 分钟处不行，
    # 直接构造 to=00:59:30 的图）
    chart = _chart(to="2026-01-01T00:59:30Z")
    tailed = ChartPipeline(chart, max_points=None, since=None, cluster="c")
    for minute in range(59, -1, -1):
        tailed.push(_cpu_point(minute * 60 + 30, float(minute)))
    frames = [json.loads(chunk) for chunk in tailed.finish()]
    tail_sections = [data for data in _extract_bucket_frames(frames, "job_cpu") if data.get(META_TAIL_INCOMPLETE)]
    assert tail_sections, "尾桶帧缺失 tail_incomplete 标记"
    assert tail_sections[-1]["payload"]["timestamp"][-1] == "2026-01-01T00:59:00+00:00"
    assert tailed.covered_until == "2026-01-01T00:59:00+00:00"


def test_no_tail_bucket_reports_covered_until_equal_to_to(monkeypatch: pytest.MonkeyPatch) -> None:
    async def run() -> None:
        records = sorted(
            [_cpu_point(s, s % 90) for s in range(0, 3600, 60)],
            key=lambda p: -instant(p.time),
        )
        _install_stub(monkeypatch, _recorder_branches(records))
        chart = _chart(bucket_width_ms=600_000, target_points=10)
        frames = [json.loads(chunk) async for chunk in detail_stream(
            _NullClient(), _query(), DetailSelection(outputs=chart.outputs, charts=(chart,))
        )]
        done = frames[-1]["data"]
        assert done["complete"] is True
        # 桶宽 600s 对齐 to=3600s：最后桶 [3000, 3600) 终点 == to → 无尾桶
        assert done["covered_until"] == "2026-01-01T01:00:00Z"

    anyio.run(run)


# ---------------------------------------------------------------------------
# 7. HISTOGRAM PREDECESSOR
# ---------------------------------------------------------------------------

def test_predecessor_yields_full_first_bucket_delta_without_extra_bucket(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    async def run() -> None:
        # 窗口前驱：00:00 前最后一个累积快照 [100, 101]（lookback 样本，
        # 降序流中最旧 → 最后到达）
        predecessor = _hist_point(-5.0, 100.0)
        in_window = sorted(
            [_hist_point(s, 100.0 + s) for s in range(0, 240, 30)],
            key=lambda p: -instant(p.time),
        )
        _install_stub(monkeypatch, _recorder_branches(in_window + [predecessor]))
        chart = _chart(outputs={"job_io_latency": "fileio"}, bucket_width_ms=60_000, target_points=4)
        frames = [json.loads(chunk) async for chunk in detail_stream(
            _NullClient(), _query(), DetailSelection(outputs=chart.outputs, charts=(chart,))
        )]
        sections = _extract_bucket_frames(frames, "job_io_latency")
        stamps, rows = _merged_band(sections, "read_hist")
        # 无额外桶：前驱只建基线，4 个窗口内桶
        assert stamps == [_ts(b * 60) for b in range(4)]
        # 首桶完整 delta：样本 100→130 → [30, 30]
        assert rows[0] == [30.0, 30.0]
        # 对照参考（前驱独立传入）
        reference = naive_buckets(
            [(s * 1000, "histogram", "read_hist", "h", [100.0 + s, 101.0 + s]) for s in range(0, 240, 30)],
            60_000,
            predecessors={("read_hist", "h"): (-5000, [100.0, 101.0])},
        )
        for index, bucket_id in enumerate(sorted(reference)):
            assert rows[index] == reference[bucket_id]["read_hist"]

    anyio.run(run)


# ---------------------------------------------------------------------------
# 8. UPSTREAM ERROR
# ---------------------------------------------------------------------------

def test_upstream_error_keeps_emitted_content_and_reports_incomplete(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    async def run() -> None:
        records = sorted(
            [_cpu_point(s, s % 90) for s in range(0, 3600, 60)],
            key=lambda p: -instant(p.time),
        )
        _install_stub(monkeypatch, _recorder_branches(records), error_at=1)
        chart = _chart(mode="raw")
        frames = [
            json.loads(chunk)
            async for chunk in detail_stream(
                _NullClient(), _query(), DetailSelection(outputs=chart.outputs, charts=(chart,))
            )
        ]
        sections = [f for f in frames if f["type"] == "section"]
        assert sections, "已输出内容必须保留"
        done = frames[-1]
        assert done["type"] == "done"
        assert done["data"]["complete"] is False
        assert done["data"]["stop_reason"] == "upstream_partial"
        assert "covered_until" not in done["data"]

    anyio.run(run)
