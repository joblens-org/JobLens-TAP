import json
from collections.abc import AsyncGenerator

import anyio
import httpx
import pytest

from backend.services.detail_aggregation import selected_detail_stream
from backend.services.detail_query import raw_parameters
from backend.services.stream_detail import DetailSelection
from backend.tap.stream_budget import AdmissionError, QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery


@pytest.mark.parametrize("budget", [2, 3, 4, 7])
@pytest.mark.parametrize("spike", [0, 2, 4])
def test_minmax_when_range_has_boundary_and_interior_spikes(budget: int, spike: int) -> None:
    async def run() -> None:
        values = [10, 5, 100, 3, 80]
        values[spike], values[2] = values[2], values[spike]
        def wire(request: httpx.Request) -> httpx.Response:
            rows = [
                {"collector": "cpumem", "cluster": "c", "host": "a", "time": f"2026-01-01T00:00:0{index}Z", "data": {"summary": {"cpuPercent": value}}}
                for index, value in reversed(list(enumerate(values)))
            ]
            events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"records": rows, "returned": len(rows)}}, {"type": "done", "data": {"complete": True, "truncated": False, "stop_reason": "exhausted", "returned": len(rows)}}]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))
        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("alice", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:05Z"), ("job", "j")))
            events = [json.loads(chunk) async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=budget))]
            maxima = [value for event in events if event["type"] == "section" and event["data"].get("aggregation") == "max" for value in event["data"]["payload"]["value"] if value is not None]
            minima = [value for event in events if event["type"] == "section" and event["data"].get("aggregation") == "min" for value in event["data"]["payload"]["value"] if value is not None]
            assert max(maxima) == 100
            assert min(minima) == 3
            assert client.admission.active == 0
    anyio.run(run)


def test_admission_when_meta_is_suspended_keeps_request_slot(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_SCALAR_SOURCE", "timeseries")
    async def run() -> None:
        async with httpx.AsyncClient(base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("alice", "c", "detail"), (("from", "2026-01-01T00:00:01Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))
            selection = DetailSelection(outputs={"job_cpu": "resources"}, max_points=2)
            stream = selected_detail_stream(client, query, selection)
            try:
                await anext(stream)
                assert client.admission.active == 1
                duplicate = selected_detail_stream(client, query, selection)
                with pytest.raises(AdmissionError):
                    await anext(duplicate)
            finally:
                await stream.aclose()
            assert client.admission.active == 0
            assert not client.inflight
    anyio.run(run)


def test_projection_when_latency_selected_excludes_other_payloads() -> None:
    params = raw_parameters({"job_io_latency": "fileio"}, ("2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z"), None)
    assert params["fields"] == "data.job_latency.read_hist,data.job_latency.write_hist"


def test_projection_when_unknown_output_rejects() -> None:
    with pytest.raises(ValueError):
        raw_parameters({"invented": "resources"}, ("2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z"), None)
