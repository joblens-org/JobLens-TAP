import json

import anyio
import httpx
import pytest

from backend.services.detail_aggregation import selected_detail_stream
from backend.services.stream_detail import DetailSelection
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery
from backend.tap.stream_protocol import StreamProtocolError


@pytest.mark.parametrize("budget", [None, 2])
def test_tags_when_wire_cluster_is_base_preserve_scalar_and_gpu(budget: int | None) -> None:
    async def run() -> None:
        requests: list[str] = []
        def wire(request: httpx.Request) -> httpx.Response:
            tag = request.url.params["cluster"]
            requests.append(tag)
            assert client.admission.active == 1
            assert len(client.leases) == 1
            value = 11 if tag == "c:a" else 29
            collectors = request.url.params["collector"].split(",")
            rows = [{"cluster": "c", "host": "same-host", "time": "2026-01-01T00:00:01Z", "collector": collector, "data": {"summary": {"cpuPercent": value, "avg_gpu_util": value, "devices": [{"gpu_index": 0, "gpu_util": value}]}}} for collector in collectors]
            events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"records": rows, "returned": len(rows)}}, {"type": "done", "data": {"complete": True, "truncated": False, "returned": len(rows), "stop_reason": "exhausted"}}]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))
        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("user", "c:a,c:b", "detail"), (("cluster", "c:a,c:b"), ("job", "j"), ("collector", "cpumem,gpu"), ("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z")))
            events = [json.loads(chunk) async for chunk in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources", "job_gpu": "gpu"}, max_points=budget))]
            assert set(requests) == {"c:a", "c:b"}
            assert sum(event["type"] == "meta" for event in events) == 1
            meta = events[0]["data"]
            assert meta["query_clusters"] == ["c:a", "c:b"]
            assert meta["snapshot_atomic"] is False
            assert meta["sources"]["job_gpu"]["source"] == "raw"
            assert meta["sources"]["job_cpu"]["zero_policy"] == "preserve_observed_skip_missing"
            for tag, value in (("c:a", 11), ("c:b", 29)):
                sections = [event["data"] for event in events if event["type"] == "section" and event["data"]["entity"]["cluster"] == tag]
                cpu_sections = [section for section in sections if section["output"] == "job_cpu" and not section.get("statistics_only")]
                cpu_values = [
                    item
                    for section in cpu_sections
                    for item in (section["payload"]["value"] if isinstance(section["payload"]["value"], list) else [])
                ]
                assert value in cpu_values
                gpu = next(section for section in sections if section["output"] == "job_gpu")
                assert value in gpu["payload"]["devices"]["GPU0"]["gpu_util"]
            assert events[-1]["data"]["returned"] == 4
            assert events[-1]["data"]["snapshot_atomic"] is False
            assert not client.leases
    anyio.run(run)


def test_tags_when_total_budget_exceeded_cannot_reset_per_tag() -> None:
    async def run() -> None:
        def wire(request: httpx.Request) -> httpx.Response:
            row = {"cluster": "c", "host": "h", "time": "2026-01-01T00:00:01Z", "collector": "cpumem", "data": {"summary": {"cpuPercent": 2}}}
            events = [{"type": "meta", "data": {}}, {"type": "records", "data": {"records": [row], "returned": 1}}, {"type": "done", "data": {"complete": True, "truncated": False, "returned": 1, "stop_reason": "exhausted"}}]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))
        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("u", "c:a,c:b", "detail"), (("job", "j"), ("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:00:09Z")), max_records=1)
            with pytest.raises(StreamProtocolError, match="logical_request_budget"):
                async for _ in selected_detail_stream(client, query, DetailSelection(outputs={"job_cpu": "resources"}, max_points=2)):
                    pass
            assert client.admission.active == 0
    anyio.run(run)
