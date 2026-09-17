import json
from collections.abc import AsyncIterator

import anyio
import httpx

from backend.services.detail_aggregation import selected_detail_stream
from backend.services.stream_detail import DetailSelection
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery


def test_snapshot_when_upper_done_waits_delivers_chart_first() -> None:
    async def run() -> None:
        release = anyio.Event()
        first = anyio.Event()

        class Wire(httpx.AsyncByteStream):
            async def __aiter__(self) -> AsyncIterator[bytes]:
                yield b'{"type":"meta","data":{}}\n'
                yield b'{"type":"records","data":{"records":[{"collector":"cpumem","cluster":"c","host":"a","time":"2026-01-01T00:00:02Z","data":{"summary":{"cpuPercent":7}}},{"collector":"cpumem","cluster":"c","host":"a","time":"2026-01-01T00:00:01Z","data":{"summary":{"cpuPercent":3}}}],"returned":2}}\n'
                await release.wait()
                yield b'{"type":"done","data":{"complete":true,"truncated":false,"returned":2,"stop_reason":"exhausted"}}\n'

        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda request: httpx.Response(200, headers={"content-type": "application/x-ndjson"}, stream=Wire())), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("a", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))

            async def consume() -> None:
                async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2)):
                    event = json.loads(chunk)
                    if event["type"] == "section" and not release.is_set():
                        assert event["data"]["output"] == "job_cpu"
                        first.set()

            async with anyio.create_task_group() as tasks:
                tasks.start_soon(consume)
                with anyio.move_on_after(0.5):
                    await first.wait()
                release.set()
            assert first.is_set()
            assert client.admission.active == 0
    anyio.run(run)


def test_default_raw_when_idle_zero_and_missing_keeps_zero_only() -> None:
    async def run() -> None:
        def wire(request: httpx.Request) -> httpx.Response:
            assert request.url.path == "/data/raw/stream"
            records = [{"collector": "cpumem", "cluster": "c", "host": "a", "time": f"2026-01-01T00:00:0{second}Z", "data": {"summary": summary}} for second, summary in ((3, {"cpuPercent": 0}), (2, {}), (1, {"cpuPercent": 9}))]
            events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"records": records, "returned": 3}}, {"type": "done", "data": {"complete": True, "truncated": False, "returned": 3, "stop_reason": "exhausted"}}]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))
        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("a", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))
            events = [json.loads(chunk) async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2))]
            maxima = [value for event in events if event["type"] == "section" and event["data"].get("aggregation") == "max" for value in event["data"]["payload"]["value"] if value is not None]
            assert max(maxima) == 9
            assert 0 in maxima
            assert events[-1]["data"]["complete"] is True
    anyio.run(run)
