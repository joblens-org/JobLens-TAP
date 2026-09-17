from collections.abc import AsyncGenerator
from contextlib import aclosing
import json

import anyio
import httpx
from starlette.responses import JSONResponse, StreamingResponse
from starlette.types import Send

from ..tap.stream_budget import AdmissionError
from ..tap.stream_protocol import StreamProtocolError


class CheckedStreamResponse(StreamingResponse):
    def __init__(self, source: AsyncGenerator[bytes, None]) -> None:
        super().__init__(source, media_type="application/x-ndjson", headers={
            "Cache-Control": "no-store", "X-Accel-Buffering": "no",
        })
        self.source = source

    async def stream_response(self, send: Send) -> None:
        started = False
        try:
            async with aclosing(self.source):
                async for chunk in self.source:
                    if not started:
                        await send({"type": "http.response.start", "status": 200, "headers": self.raw_headers})
                        started = True
                    with anyio.fail_after(20):
                        await send({"type": "http.response.body", "body": chunk, "more_body": True})
        except (AdmissionError, StreamProtocolError, httpx.HTTPError, TimeoutError) as exc:
            status = 429 if isinstance(exc, AdmissionError) else 502
            kind = exc.kind if isinstance(exc, StreamProtocolError) else type(exc).__name__
            if not started:
                response = JSONResponse({"error": kind}, status_code=status, headers={"Retry-After": "2"})
                await send({"type": "http.response.start", "status": status, "headers": response.raw_headers})
                await send({"type": "http.response.body", "body": response.body})
                return
            body = json.dumps({"type": "error", "data": {"kind": kind, "message": "stream incomplete"}}).encode() + b"\n"
            await send({"type": "http.response.body", "body": body, "more_body": True})
        await send({"type": "http.response.body", "body": b"", "more_body": False})
