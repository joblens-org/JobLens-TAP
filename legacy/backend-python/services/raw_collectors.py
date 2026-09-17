from collections.abc import AsyncGenerator
from contextlib import aclosing
from dataclasses import replace

import anyio

from ..tap.collector_selection import selected_collectors
from ..tap.stream_client import StreamClient, StreamQuery
from ..tap.stream_protocol import Done, DoneData, Message, Meta, Records, StreamProtocolError


async def current_raw_messages(client: StreamClient, query: StreamQuery) -> AsyncGenerator[Message, None]:
    params = dict(query.params)
    collectors = selected_collectors(params.get("collector"))
    if len(collectors) == 1:
        branch = replace(query, params=tuple(sorted({**params, "collector": collectors[0]}.items())))
        async with aclosing(client.messages(branch)) as messages:
            async for message in messages:
                if isinstance(message, Records) and any(
                    not isinstance(row, dict) or row.get("collector") != collectors[0]
                    for row in message.data.records
                ):
                    raise StreamProtocolError("collector_mismatch")
                yield message
        return
    if params.get("cursor"):
        raise StreamProtocolError("cursor_requires_single_collector")
    returned = 0
    complete = True
    failed: set[str] = set()
    seen_meta = False
    with client.reserve(query) as leased, anyio.fail_after(client.total_timeout):
        for collector in collectors:
            if returned >= query.max_records:
                complete = False
                break
            branch = replace(leased, params=tuple(sorted({
                **params, "collector": collector, "max_records": str(query.max_records - returned),
            }.items())))
            async with aclosing(client.messages(branch)) as messages:
                async for message in messages:
                    if isinstance(message, Meta):
                        if not seen_meta:
                            yield message
                            seen_meta = True
                    elif isinstance(message, Done):
                        complete = complete and message.data.complete and not message.data.truncated
                        failed.update(message.data.failed_clusters)
                    else:
                        if isinstance(message, Records):
                            returned += message.data.returned
                            if any(not isinstance(row, dict) or row.get("collector") != collector for row in message.data.records):
                                raise StreamProtocolError("collector_mismatch")
                        yield message
    yield Done(type="done", data=DoneData(returned=returned, complete=complete,
        truncated=not complete, failed_clusters=sorted(failed),
        stop_reason="exhausted" if complete else "upstream_partial"))
