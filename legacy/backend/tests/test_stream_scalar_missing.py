import json

import anyio
import httpx
import pytest

from backend.services.detail_aggregation import selected_detail_stream
from backend.services.stream_detail import DetailSelection
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery
from backend.tap.transforms import adapt_raw_to_monitor_data


@pytest.mark.parametrize("budget", [None, 2])
def test_scalar_when_missing_null_and_zero_have_same_stream_semantics(budget: int | None) -> None:
    async def run() -> None:
        rows = [
            {"collector": "cpumem", "cluster": "c", "host": "h", "time": f"2026-01-01T00:00:0{second}Z", "data": {"summary": summary}}
            for second, summary in (
                (5, {}),
                (4, {"cpuPercent": None, "mem_rss_kb": None}),
                (3, {"cpuPercent": 0, "mem_rss_kb": 0}),
                (2, {"cpuPercent": 7}),
                (1, {"mem_rss_kb": 2}),
            )
        ]
        events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"returned": 5, "records": rows}}, {"type": "done", "data": {"complete": True, "truncated": False, "stop_reason": "exhausted", "returned": 5}}]
        wire = "".join(json.dumps(event) + "\n" for event in events)
        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda request: httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content=wire)), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("u", "c", "detail"), (("cluster", "c"), ("job", "j"), ("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:06Z")))
            result = [json.loads(chunk) async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources", "job_mem": "resources"}, max_points=budget))]
            def envelope(output: str, agg: str) -> list:
                values: list = []
                for event in result:
                    data = event["data"]
                    if (
                        event["type"] == "section"
                        and data["output"] == output
                        and data.get("aggregation") == agg
                        and not data.get("statistics_only")
                    ):
                        leaf = data["payload"]["value"]
                        values.extend(leaf if isinstance(leaf, list) else [])
                return values

            assert 7 in envelope("job_cpu", "max")
            assert 0 in envelope("job_cpu", "min")
            assert 2048 in envelope("job_mem", "max")
            assert result[-1]["data"]["complete"] is True
            assert result[-1]["data"]["returned"] == 5
    anyio.run(run)


def test_legacy_json_when_missing_scalar_retains_existing_zero_contract() -> None:
    result = adapt_raw_to_monitor_data({"data": {"records": [{"collector": "cpumem", "time": "2026-01-01T00:00:01Z", "data": {"summary": {}}}]}})
    assert result["job_cpu"]["value"] == [0]
    assert result["job_mem"]["value"] == [0]
