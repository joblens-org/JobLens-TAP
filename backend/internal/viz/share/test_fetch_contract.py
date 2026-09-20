import importlib.util
import io
import json
import sys
from pathlib import Path

import pytest


spec = importlib.util.spec_from_file_location("fetch_contract", Path(__file__).with_name("joblens_fetch.py"))
fetch = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = fetch
spec.loader.exec_module(fetch)


def frame(kind, data):
    return (json.dumps({"type": kind, "data": data}) + "\n").encode()


META = frame("meta", {})
DONE = frame("done", {"complete": True, "truncated": False, "stop_reason": "exhausted", "returned": 0})


def test_default_mode_is_stream():
    assert fetch.Arguments().mode == "stream"


def test_invalid_frame_is_rejected_before_next_network_read():
    def lines():
        yield META
        yield frame("records", {"records": [], "returned": 1})
        pytest.fail("错误帧之后不应继续读取网络")

    with pytest.raises(fetch.FetchError):
        fetch.stream_result(lines())


def test_done_requires_eof_and_rejects_later_frames():
    with pytest.raises(fetch.FetchError):
        fetch.stream_result(iter([META, DONE, META]))


def test_missing_done_fails():
    with pytest.raises(fetch.FetchError):
        fetch.stream_result(iter([META]))


def test_frame_budget_is_enforced_before_decode(monkeypatch):
    monkeypatch.setattr(fetch, "MAX_FRAME_BYTES", 16)
    with pytest.raises(fetch.FetchError):
        list(fetch.response_lines(io.BytesIO(b"x" * 17), lambda size: None))


def test_boundary_equivalent_time_offsets_have_same_key():
    left = {"cluster": "c", "job": "1", "collector": "cpumem", "host": "h", "time": "2026-09-20T00:00:00Z", "fields": {"value": 9007199254740993}}
    right = {**left, "time": "2026-09-20T08:00:00+0800"}
    assert fetch.record_key(left) == fetch.record_key(right)
    assert fetch.record_key(left) != fetch.record_key({**right, "fields": {"value": 2}})


def test_late_failure_preserves_existing_output(tmp_path):
    output = tmp_path / "result.json"
    output.write_text("old", encoding="utf-8")

    def records():
        yield {"value": 9007199254740993}
        raise fetch.FetchError("末尾失败")

    with pytest.raises(fetch.FetchError):
        fetch.write_atomic(output, records())
    assert output.read_text(encoding="utf-8") == "old"


def test_atomic_output_keeps_integer_precision(tmp_path):
    output = tmp_path / "result.json"
    fetch.write_atomic(output, iter([{"value": 9007199254740993}]), lambda: 3)
    result = json.loads(output.read_text())
    assert result["records"] == [{"value": 9007199254740993}]
    assert result["pagination"] == {"total": 1, "has_more": False, "truncated": False, "pages_fetched": 3}


def test_split_preserves_conflicts_and_window_duplicates(monkeypatch):
    monkeypatch.setenv("JOBLENS_BASE_URL", "http://localhost")
    monkeypatch.setenv("JOBLENS_TOKEN", "test-token")
    start, middle, end = map(fetch.instant, ["2026-09-20T00:00:00Z", "2026-09-20T00:30:00Z", "2026-09-20T01:00:00Z"])
    row = {"cluster": "c", "job": "1", "collector": "cpumem", "host": "h", "time": middle.isoformat(), "fields": {"value": 1}}

    def request(self, window, stream):
        yield META
        if window == (start, end):
            yield frame("done", {"complete": False, "truncated": True, "stop_reason": "record_limit", "returned": 0})
            return
        rows = [row, row] if window[0] == start else [row, {**row, "fields": {"value": 2}}]
        yield frame("records", {"records": rows, "returned": len(rows)})
        yield frame("done", {"complete": True, "truncated": False, "stop_reason": "exhausted", "returned": len(rows)})

    monkeypatch.setattr(fetch.Fetcher, "request", request)
    result = list(fetch.Fetcher(fetch.Arguments()).stream((start, end)))
    assert [r["fields"]["value"] for r in result] == [1, 1, 2]
