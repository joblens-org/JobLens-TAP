import json

import anyio
import httpx
import pytest

from backend.services.detail_aggregation import selected_detail_stream
from backend.services.stream_detail import DetailSelection
from backend.tap.stream_budget import Admission, AdmissionError, QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery
from backend.tap.stream_protocol import StreamProtocolError


@pytest.fixture(autouse=True)
def timeseries_policy(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_SCALAR_SOURCE", "timeseries")


@pytest.mark.parametrize("partial", [True, False])
def test_mixed_when_raw_partial_counts_all_upstream_records(partial: bool) -> None:
    async def run() -> None:
        def wire(request: httpx.Request) -> httpx.Response:
            assert client.admission.active == 1
            collector = request.url.params["collector"]
            if collector == "cpumem":
                rows = [{"collector": "cpumem", "cluster": "c", "host": "a", "time": "2026-01-01T00:00:02Z", "data": {"summary": {"cpuPercent": 7}}}]
                complete = True
            else:
                rows = [{"collector": "new_io_usage", "cluster": "c", "host": "a", "time": "2026-01-01T00:00:02Z", "data": {"job_latency": {"read_hist": [1], "write_hist": [1]}}}]
                complete = not partial
            events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"records": rows, "returned": 1}}, {"type": "done", "data": {"complete": complete, "truncated": not complete, "returned": 1, "stop_reason": "exhausted" if complete else "limit"}}]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))
        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("a", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))
            events = [json.loads(chunk) async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources", "job_io_latency": "fileio"}, max_points=2))]
            done = events[-1]["data"]
            assert done["returned"] == 2
            assert done["complete"] is not partial
            assert ("covered_until" in done) is not partial
            assert client.admission.active == 0
            assert not client.leases
    anyio.run(run)


@pytest.mark.parametrize("failure", ["http", "zero", "series"])
def test_failure_when_mixed_query_started_releases_without_coverage(failure: str) -> None:
    async def run() -> None:
        def wire(request: httpx.Request) -> httpx.Response:
            if request.url.params.get("agg") == "max" and failure == "http":
                return httpx.Response(503)
            rows = [{"metric": "cpu", "label": "a", "timestamp": "2026-01-01T00:00:00Z", "value": 0 if failure == "zero" else 5}]
            if failure == "series":
                rows += [{**rows[0], "label": str(index)} for index in range(256)]
            events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"records": rows, "returned": len(rows)}}, {"type": "done", "data": {"complete": True, "truncated": False, "returned": len(rows), "stop_reason": "exhausted"}}]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))
        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("a", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))
            events = []
            with pytest.raises((httpx.HTTPStatusError, StreamProtocolError)):
                async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2)):
                    events.append(json.loads(chunk))
            assert all(event["type"] != "done" for event in events)
            assert client.admission.active == 0
            assert not client.leases
    anyio.run(run)


def test_overload_when_capacity_full_emits_no_meta() -> None:
    async def run() -> None:
        async with httpx.AsyncClient(base_url="http://tap") as http:
            client = StreamClient(http)
            client.admission = Admission(total=1)
            query = StreamQuery(QueryIdentity("a", "c", "detail"), ())
            with client.admission.enter(QueryIdentity("other", "c", "detail")):
                stream = selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2))
                with pytest.raises(AdmissionError):
                    await anext(stream)
            assert not client.inflight
    anyio.run(run)


def test_cancel_when_aggregation_waits_closes_upstream_and_lease() -> None:
    async def run() -> None:
        entered = anyio.Event()
        closed = anyio.Event()
        class Wire(httpx.AsyncByteStream):
            async def __aiter__(self):
                try:
                    yield b'{"type":"meta","data":{}}\n'
                    entered.set()
                    await anyio.sleep_forever()
                finally:
                    closed.set()
        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda request: httpx.Response(200, headers={"content-type": "application/x-ndjson"}, stream=Wire())), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("a", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))
            async def consume() -> None:
                async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2)):
                    assert chunk
            async with anyio.create_task_group() as tasks:
                tasks.start_soon(consume)
                await entered.wait()
                assert client.admission.active == 1
                tasks.cancel_scope.cancel()
            assert closed.is_set()
            assert client.admission.active == 0
            assert not client.leases
    anyio.run(run)
