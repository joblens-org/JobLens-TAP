import json
from contextlib import aclosing

import anyio
import httpx
import pytest

from backend.services.raw_collectors import current_raw_messages
from backend.tap.collector_selection import CURRENT_COLLECTORS
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery
from backend.tap.stream_protocol import Done, Records, StreamProtocolError


@pytest.mark.parametrize("selection", [None, "new_io_usage", "cpumem,new_io_usage"])
@pytest.mark.parametrize("scenario", ["complete", "partial", "mismatch", "budget", "cancel"])
def test_current_raw_contract(selection, scenario):
    # 给定：单采集器 TAP 契约替身，保留每次实际请求。
    calls = []

    def respond(request):
        params = dict(request.url.params)
        calls.append(params)
        collector = params["collector"]
        row = {"collector": "io" if scenario == "mismatch" else collector, "value": 123}
        complete = scenario != "partial"
        events = [
            {"type": "meta", "data": {}},
            {"type": "records", "data": {"records": [row], "returned": 1}},
            {"type": "done", "data": {"returned": 1, "complete": complete,
                "truncated": not complete, "stop_reason": "exhausted" if complete else "limit", "cursor": "pit"}},
        ]
        return httpx.Response(200, headers={"content-type": "application/x-ndjson"},
                              content="\n".join(json.dumps(event) for event in events) + "\n")

    async def run():
        async with httpx.AsyncClient(transport=httpx.MockTransport(respond), base_url="http://tap") as http:
            client = StreamClient(http)
            params = (("collector", selection),) if selection else ()
            query = StreamQuery(QueryIdentity("alice", "c", "agent"), params,
                                max_records=1 if scenario == "budget" else 100)
            events = []
            # 当：完整消费或主动关闭同一个逻辑流。
            async with aclosing(current_raw_messages(client, query)) as messages:
                if scenario == "mismatch":
                    with pytest.raises(StreamProtocolError, match="collector_mismatch"):
                        async for message in messages:
                            events.append(message)
                else:
                    async for message in messages:
                        events.append(message)
                        if scenario == "cancel" and isinstance(message, Records):
                            break
            # 则：无旧查询，记录有界，关闭释放所有资源。
            assert not client.leases and not client.inflight and client.admission.active == 0
            assert all(call["collector"] in CURRENT_COLLECTORS for call in calls)
            if scenario not in {"mismatch", "cancel"}:
                done = events[-1]
                assert isinstance(done, Done)
                expected = len(selection.split(",")) if selection else len(CURRENT_COLLECTORS)
                assert done.data.returned == (1 if scenario == "budget" else expected)
                assert done.data.complete is (scenario == "complete" or (scenario == "budget" and expected == 1))
                assert len([event for event in events if isinstance(event, Done)]) == 1
    anyio.run(run)
