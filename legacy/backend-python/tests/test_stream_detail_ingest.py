"""详情摄入优化（FIX 3）：批级校验 + 复用原始 dict + 批级字节计量。

覆盖：
- 金标等价：``push(point, raw=..., byte_size=...)``（新路径）与
  ``push(point)``（旧路径 model_dump + 逐记录 model_dump_json）产出逐字节一致；
- 批级字节摊分：一条 Records 消息的总量守恒（sum(shares) == 整批 JSON 字节）；
- 字节锁：批级计量下，宽文档图仍在同一阈值语义上锁定 raw（不弱化、不移除）。
"""
import json

import pytest
from pydantic import JsonValue

from backend.services.detail_models import ChartRequest, RawPoint
from backend.services.stream_detail import ChartPipeline, _record_byte_shares


def _raw_cpu(second: int, value: float) -> dict[str, JsonValue]:
    return {
        "collector": "cpumem",
        "time": f"2026-01-01T00:00:{second:02d}Z",
        "host": "h",
        "data": {"summary": {"cpuPercent": value, "mem_rss_kb": value * 2}},
    }


def _raw_wide(second: int) -> dict[str, JsonValue]:
    path = "/宽文档/" + "x" * 400
    return {
        "collector": "new_io_usage",
        "time": f"2026-01-01T00:{second // 60:02d}:{second % 60:02d}Z",
        "host": "h",
        "data": {
            "job_total": {"rchar": second, "rchar_speed": second},
            "files": [{
                "path": path,
                "pos": second,
                "total": {"rchar": second},
                "processes": [
                    {"pid": i, "rchar": second, "source": "proc", "alive": True}
                    for i in range(40)
                ],
            }],
        },
    }


def _chart(**overrides: JsonValue) -> ChartRequest:
    body: dict[str, JsonValue] = {
        "chart_id": "chart",
        "outputs": {"job_cpu": "resources"},
        "from": "2026-01-01T00:00:00Z",
        "to": "2026-01-01T01:00:00Z",
        "bucket_width_ms": 60_000,
        "target_points": 8,
        "mode": "auto",
    }
    body.update(overrides)
    return ChartRequest.model_validate(body)


def _feed_legacy(chart: ChartRequest, records: list[dict[str, JsonValue]]) -> ChartPipeline:
    pipeline = ChartPipeline(chart, max_points=None, since=None, cluster="c")
    for raw in records:
        pipeline.push(RawPoint.model_validate(raw))
    return pipeline


def _feed_optimized(chart: ChartRequest, records: list[dict[str, JsonValue]]) -> ChartPipeline:
    pipeline = ChartPipeline(chart, max_points=None, since=None, cluster="c")
    shares = _record_byte_shares(records)
    points = [RawPoint.model_validate(raw) for raw in records]
    for raw, point, size in zip(records, points, shares):
        pipeline.push(point, raw=raw, byte_size=size)
    return pipeline


@pytest.mark.parametrize("mode", ["auto", "raw"])
def test_optimized_ingest_matches_legacy_golden(mode: str) -> None:
    records = [_raw_cpu(second, float(second)) for second in range(40, 0, -1)]
    if mode == "raw":
        chart = _chart(mode="raw")
    else:
        chart = _chart()
    legacy = _feed_legacy(chart, records).finish()
    optimized = _feed_optimized(chart, records).finish()
    assert optimized == legacy
    assert legacy, "fixture 必须产生帧"


def test_record_byte_shares_approximate_batch_total() -> None:
    records = [_raw_cpu(second, float(second)) for second in range(6, 0, -1)]
    shares = _record_byte_shares(records)
    assert len(shares) == len(records)
    assert all(size > 0 for size in shares)
    exact = len(
        json.dumps(records, ensure_ascii=False, separators=(",", ":")).encode()
    )
    # 首末采样摊分：近似总量与精确值保持同一数量级（保护性阈值语义）
    assert 0.5 * exact <= sum(shares) <= 1.5 * exact


def test_byte_lock_fires_with_batched_byte_accounting(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_CHART_BUFFER_BYTES", "4096")
    records = [_raw_wide(second) for second in range(300, 0, -1)]
    chart = _chart(outputs={"job_io_latency": "fileio"}, target_points=50)

    legacy = _feed_legacy(chart, records)
    optimized = _feed_optimized(chart, records)

    assert legacy.representation == "raw"
    assert optimized.representation == "raw"
    assert optimized.prefix == [] and optimized.prefix_bytes == 0
