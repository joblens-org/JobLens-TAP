"""gauge 叶子包络化后，net/io/fsmeta 的 min/max entity 与逐点 merge 契约。"""
import json
from datetime import datetime, timezone

from backend.services.detail_models import ChartRequest
from backend.services.stream_detail import ChartPipeline, RawPoint


def _t(second: int) -> str:
    return datetime.fromtimestamp(second, timezone.utc).isoformat()


def _pipeline(outputs: dict[str, str], max_points: int) -> ChartPipeline:
    chart = ChartRequest.model_validate(
        {
            "chart_id": "envelope",
            "outputs": outputs,
            "from": _t(0),
            "to": _t(100),
            "mode": "raw",
        }
    )
    return ChartPipeline(chart, max_points=max_points, since=None, cluster="")


def _sections(pipeline: ChartPipeline) -> list[dict]:
    return [json.loads(chunk)["data"] for chunk in pipeline.finish()]


def test_net_gauge_leaf_emits_min_max_envelope() -> None:
    state = _pipeline({"job_net": "network"}, 8)
    for second, send, recv in ((20, 9.0, 1.0), (10, 5.0, 7.0)):
        state.push(RawPoint(collector="net", time=_t(second), host="h", data={"summary": {"connections": [{"send_rate": send, "recv_rate": recv}]}}))
    sections = _sections(state)
    by_agg = {section["aggregation"]: section for section in sections if section["output"] == "job_net"}
    assert set(by_agg) == {"min", "max"}
    assert 9.0 in by_agg["max"]["payload"]["value"]["send_rate"]
    assert 7.0 in by_agg["max"]["payload"]["value"]["recv_rate"]
    assert 5.0 in by_agg["min"]["payload"]["value"]["send_rate"]


def test_io_counters_stream_while_gauges_envelope() -> None:
    state = _pipeline({"job_io": "fileio"}, 8)
    data = {"job_total": {"rchar_speed": 3.0, "wchar_speed": 4.0, "syscr": 100, "syscw": 200, "rchar": 1000, "wchar": 2000}}
    state.push(RawPoint(collector="new_io_usage", time=_t(10), host="h", data=data))
    sections = [section for section in _sections(state) if section["output"] == "job_io"]
    raw = [section for section in sections if section["aggregation"] == "raw"]
    assert raw and "read_bytes_total" in raw[0]["payload"]["value"]
    envelope = [section for section in sections if section.get("aggregation") == "max"]
    assert envelope and 3.0 in envelope[0]["payload"]["value"]["read_speed"]
    assert len(raw[0]["payload"]["timestamp"]) == len(envelope[0]["payload"]["timestamp"])


def test_fsmeta_ops_rate_envelope() -> None:
    state = _pipeline({"job_fsmeta": "fsmetadata"}, 8)
    state.push(RawPoint(collector="fs_metadata", time=_t(10), host="h", data={"job_metadata_ops_total": 10, "job_metadata_ops_rate": 5.0, "job_ops": []}))
    envelope = [section for section in _sections(state) if section["output"] == "job_fsmeta" and section.get("aggregation") == "max"]
    assert envelope and 5.0 in envelope[0]["payload"]["value"]["ops_rate"]
