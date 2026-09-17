from contextlib import asynccontextmanager
import json
from threading import Event

import anyio
import httpx
from fastapi import FastAPI
from starlette.responses import StreamingResponse

from backend.services.detail_aggregation import selected_detail_stream
from backend.services.stream_detail import DetailSelection
from backend.services.stream_response import CheckedStreamResponse
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery, stream_lifespan
from backend.tests.test_stream_http import serve


def test_default_scalar_real_http_when_upstream_waits_emits_band_before_done() -> None:
    release = Event()
    tap = FastAPI()

    @tap.get("/data/raw/stream")
    async def raw():
        async def chunks():
            yield b'{"type":"meta","data":{}}\n'
            yield b'{"type":"records","data":{"records":[{"collector":"cpumem","cluster":"c","host":"a","time":"2026-01-01T00:00:02Z","data":{"summary":{"cpuPercent":5}}},{"collector":"cpumem","cluster":"c","host":"a","time":"2026-01-01T00:00:01Z","data":{"summary":{"cpuPercent":0}}}],"returned":2}}\n'
            await anyio.to_thread.run_sync(release.wait, 4)
            yield b'{"type":"done","data":{"complete":true,"truncated":false,"returned":2,"stop_reason":"exhausted"}}\n'
        return StreamingResponse(chunks(), media_type="application/x-ndjson")

    with serve(tap) as tap_url:
        @asynccontextmanager
        async def lifespan(app):
            async with stream_lifespan(tap_url) as client:
                app.state.tap_stream = client
                yield
        app = FastAPI(lifespan=lifespan)

        @app.get("/detail")
        async def detail():
            query = StreamQuery(QueryIdentity("a", "c", "detail"), (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z"), ("job", "j")))
            return CheckedStreamResponse(selected_detail_stream(app.state.tap_stream, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2)))

        with serve(app) as url, httpx.Client(timeout=2) as client:
            try:
                with client.stream("GET", url + "/detail") as response:
                    lines = response.iter_lines()
                    assert json.loads(next(lines))["type"] == "meta"
                    section = json.loads(next(lines))
                    assert section["type"] == "section"
                    assert section["data"]["output"] == "job_cpu"
                    assert section["data"].get("aggregation") in ("min", "max")
                    assert isinstance(section["data"]["payload"]["value"], list)
                    assert not release.is_set()
                    release.set()
                    rest = [json.loads(line) for line in lines]
                    assert rest[-1]["data"]["complete"] is True
            finally:
                release.set()
