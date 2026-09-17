"""ES 端聚合分支（阶段 1）的规划、合成与包络契约。"""
from __future__ import annotations

import pytest
from pydantic import JsonValue

from backend.services.detail_collectors import plan_branches
from backend.services.detail_models import ChartRequest, RawPoint
from backend.services.detail_timeseries import AGGREGATABLE_OUTPUTS, _synthesize
from backend.services.stream_detail import ChartPipeline


def _chart(output: str, *, mode: str = "auto") -> ChartRequest:
    return ChartRequest.model_validate(
        {
            "chart_id": f"{output}:p1",
            "outputs": {output: "resources"},
            "from": "2026-01-01T00:00:00Z",
            "to": "2026-01-01T00:10:00Z",
            "bucket_width_ms": 4000,
            "target_points": 900,
            "mode": mode,
        }
    )


def _point(value: float, *, ts: str = "2026-01-01T00:00:00Z") -> tuple[RawPoint, dict[str, JsonValue]]:
    raw: dict[str, JsonValue] = {
        "collector": "cpumem",
        "time": ts,
        "host": "h1",
        "cluster": "c1",
        "data": {"summary": {"cpuPercent": value}},
    }
    return RawPoint.model_validate(raw), raw


def test_plan_branches_emits_timeseries_branch_when_enabled(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_SCALAR_SOURCE", "timeseries")
    plans = plan_branches([_chart("job_cpu")])
    assert len(plans) == 1
    plan = plans[0]
    assert plan.source == "timeseries"
    assert plan.collector == "cpumem"
    assert plan.aggregated_outputs == ("job_cpu",)
    assert plan.interval_ms == 4000
    assert plan.fields == ()
    assert plan.chart_ids == ("job_cpu:p1",)


def test_plan_branches_keeps_raw_by_default(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_SCALAR_SOURCE", "raw")
    plans = plan_branches([_chart("job_cpu")])
    assert len(plans) == 1
    assert plans[0].source == "raw"
    assert plans[0].fields == ("summary.cpuPercent",)


def test_plan_branches_raw_mode_chart_stays_raw(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_SCALAR_SOURCE", "timeseries")
    plans = plan_branches([_chart("job_cpu", mode="raw")])
    assert plans[0].source == "raw"


def test_synthesize_skips_all_zero_buckets() -> None:
    spec = AGGREGATABLE_OUTPUTS["job_cpu"]
    records: list[dict[str, object]] = [
        {"metric": "cpu", "label": "h1", "timestamp": "2026-01-01T00:00:00Z", "value": 42.0},
        {"metric": "cpu", "label": "h1", "timestamp": "2026-01-01T00:00:04Z", "value": 0},
    ]
    out = _synthesize(spec, "c1", records)
    assert len(out) == 1
    assert out[0]["host"] == "h1"
    assert out[0]["cluster"] == "c1"
    assert out[0]["data"] == {"summary": {"cpuPercent": 42.0}}


def test_synthesize_net_wraps_connections() -> None:
    spec = AGGREGATABLE_OUTPUTS["job_net"]
    records: list[dict[str, object]] = [
        {"metric": "net_send_rate", "label": "h1", "timestamp": "2026-01-01T00:00:00Z", "value": 10.0},
        {"metric": "net_recv_rate", "label": "h1", "timestamp": "2026-01-01T00:00:00Z", "value": 20.0},
    ]
    out = _synthesize(spec, "c1", records)
    assert out[0]["data"] == {"summary": {"connections": [{"send_rate": 10.0, "recv_rate": 20.0}]}}


def test_push_aggregated_forms_envelope_from_min_max_streams() -> None:
    pipeline = ChartPipeline(_chart("job_cpu"), max_points=None, since=None, cluster="c1")
    min_point, min_raw = _point(10.0)
    max_point, max_raw = _point(90.0)
    # min/max 双流同 ts：聚合点不做快照去重，包络应为 [10, 90]
    pipeline.push_aggregated(min_point, raw=min_raw)
    pipeline.push_aggregated(max_point, raw=max_raw)
    frames = pipeline.finish()
    import json

    section = next(json.loads(frame) for frame in frames if b'"section"' in frame)
    assert section["data"]["aggregation"] in ("min", "max")
    assert section["data"]["representation"] == "raw"
    values = {
        json.loads(frame)["data"]["aggregation"]: json.loads(frame)["data"]["payload"]["value"]
        for frame in frames
        if b'"section"' in frame
    }
    assert values["min"][0] == 10.0
    assert values["max"][0] == 90.0
