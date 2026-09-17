import socket
from contextlib import contextmanager
from threading import Event, Thread

import anyio
import httpx
import uvicorn
from fastapi import FastAPI
from starlette.responses import StreamingResponse

from backend.services.stream_response import CheckedStreamResponse
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery, stream_lifespan
from backend.api.streaming import raw_stream


@contextmanager
def serve(app: FastAPI):
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        sock.listen()
        server = uvicorn.Server(uvicorn.Config(app, log_level="error", access_log=False, lifespan="on"))
        ready = Event()
        original = server.startup

        async def startup(sockets=None):
            await original(sockets=sockets)
            ready.set()
        server.startup = startup
        thread = Thread(target=server.run, kwargs={"sockets": [sock]})
        thread.start()
        assert ready.wait(10)
        try:
            yield f"http://127.0.0.1:{sock.getsockname()[1]}"
        finally:
            server.should_exit = True
            thread.join(10)
            assert not thread.is_alive()


def test_live_http_when_batch_waits_for_client_then_cancel_releases_upstream() -> None:
    first_received = Event()
    upstream_closed = Event()
    tap = FastAPI()

    @tap.get("/data/raw/stream")
    async def upstream():
        async def chunks():
            try:
                yield b'{"type":"meta","data":{}}\n'
                yield b'{"type":"records","data":{"records":[{"collector":"new_io_usage","n":9007199254740993}],"returned":1}}\n'
                await anyio.to_thread.run_sync(first_received.wait, 5)
                await anyio.sleep_forever()
            finally:
                upstream_closed.set()
        return StreamingResponse(chunks(), media_type="application/x-ndjson")

    with serve(tap) as tap_url:
        from contextlib import asynccontextmanager

        @asynccontextmanager
        async def lifespan(app):
            async with stream_lifespan(tap_url) as client:
                app.state.client = client
                yield

        bff = FastAPI(lifespan=lifespan)

        @bff.get("/stream")
        async def stream():
            query = StreamQuery(QueryIdentity("test", "test", "agent"), (("collector", "new_io_usage"),))
            return CheckedStreamResponse(raw_stream(bff.state.client, query))

        with serve(bff) as url:
            with httpx.stream("GET", url + "/stream", timeout=5) as response:
                lines = response.iter_lines()
                assert '"type":"meta"' in next(lines)
                assert "9007199254740993" in next(lines)
                first_received.set()
            assert upstream_closed.wait(5)
