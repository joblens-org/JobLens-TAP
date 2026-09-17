import json
import tracemalloc

import anyio
import httpx

from backend.api.streaming import raw_stream
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery


class Wire(httpx.AsyncByteStream):
    async def __aiter__(self):
        yield b'{"type":"meta","data":{}}\n'
        batch = (json.dumps({"type": "records", "data": {"records": [{"collector": "new_io_usage", "n": 9007199254740993, "text": "x" * 512}] * 100, "returned": 100}}) + "\n").encode()
        for _ in range(1000):
            yield batch
        yield b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"done","returned":100000}}\n'


def test_raw_relay_memory_when_100k_records_keeps_bounded_cache() -> None:
    async def run():
        transport = httpx.MockTransport(lambda request: httpx.Response(200, headers={"content-type": "application/x-ndjson"}, stream=Wire()))
        async with httpx.AsyncClient(transport=transport, base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("alice", "c", "agent"), (("collector", "new_io_usage"),))
            tracemalloc.start()
            sent = 0
            async for chunk in raw_stream(client, query):
                sent += len(chunk)
            current, peak = tracemalloc.get_traced_memory()
            tracemalloc.stop()
            assert sent > 50_000_000
            assert peak < 8 * 1024 * 1024
            assert client.cache.bytes == 0
            assert client.admission.active == 0
            print(f"raw 100000 records: sent={sent} current={current} peak={peak} bytes")
    anyio.run(run)
