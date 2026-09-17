"""真实 HTTP 双跳回归：模拟 TAP 单采集器索引渲染契约。"""
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from typing import Final

import httpx
import pytest
from fastapi import FastAPI, Request
from pydantic import JsonValue
from starlette.responses import Response

from backend.services.detail_aggregation import Envelope, selected_detail_stream
from backend.services.detail_query import raw_parameters
from backend.services.stream_detail import DetailSelection, line
from backend.services.stream_response import CheckedStreamResponse
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery, stream_lifespan
from backend.tests.test_stream_http import serve


DATA: Final[dict[str, dict[str, JsonValue]]] = {
    "io": {"summary": {"read_speed": 11, "write_speed": 12}},
    "new_io_usage": {
        "job_total": {"rchar_speed": 21, "wchar_speed": 22, "syscr": 30, "syscw": 40},
        "job_latency": {"read_hist": [1, 2], "write_hist": [3, 4]},
    },
    "fs_metadata": {"job_metadata_ops_total": 10, "job_metadata_ops_rate": 5, "job_ops": []},
    "cpumem": {"summary": {"cpuPercent": 7, "mem_rss_kb": 8}},
}


@pytest.mark.parametrize("scenario", ["mixed", "scalar", "partial", "count", "failed", "budget", "duplicates"])
def test_collectors_when_selected_over_real_http(scenario: str) -> None:
    # 给定：TAP 原样渲染整串 collector，ES 再拆索引路径上的逗号。
    calls: list[dict[str, str]] = []
    tap = FastAPI()

    @tap.get("/data/raw/stream")
    async def raw(request: Request) -> Response:
        params = dict(request.query_params)
        calls.append(params)
        index = params["collector"] + "_collector_2026.01.01"
        collectors = [name for name in DATA if name + "_collector_2026.01.01" in index.split(",")]
        rows: list[JsonValue] = [
            {"collector": name, "cluster": "c", "host": "same", "time": "2026-01-01T00:02:00Z", "data": DATA[name]}
            for name in collectors
        ]
        if scenario == "duplicates":
            # 同身份同秒的冲突快照放在独立 records 帧，验证跨批次去重。
            duplicates: list[JsonValue] = [
                {"collector": name, "cluster": "c", "host": "same", "time": "2026-01-01T00:02:00Z", "data": {}}
                for name in collectors
            ]
        else:
            duplicates = []
        broken = "fs_metadata" in collectors
        complete = not (broken and scenario == "partial")
        done: dict[str, JsonValue] = {
            "complete": complete, "truncated": not complete,
            "returned": len(rows) + len(duplicates) + int(broken and scenario == "count"),
            "stop_reason": "exhausted" if complete else "limit",
            "failed_clusters": ["c"] if broken and scenario == "failed" else [],
        }
        return Response(
            line("meta", {}) + line("records", {"records": rows, "returned": len(rows)})
            + (line("records", {"records": duplicates, "returned": len(duplicates)}) if duplicates else b"")
            + line("done", done),
            media_type="application/x-ndjson",
        )

    outputs = {"job_io": "fileio", "job_io_latency": "fileio", "job_fsmeta": "fsmeta"}
    if scenario in {"scalar", "duplicates"}:
        outputs.update({"job_cpu": "resources", "job_mem": "resources"})
    selection = DetailSelection(outputs=outputs, since="2026-01-01T00:02:00Z", max_points=2)
    window = ("2026-01-01T00:00:00Z", "2026-01-01T00:03:00Z")

    with serve(tap) as tap_url:
        @asynccontextmanager
        async def lifespan(app: FastAPI) -> AsyncIterator[None]:
            async with stream_lifespan(tap_url) as client:
                app.state.tap_stream = client
                yield

        bff = FastAPI(lifespan=lifespan)

        @bff.get("/detail")
        async def detail() -> CheckedStreamResponse:
            params = {"job": "74126019.0", **raw_parameters(outputs, window, selection.since)}
            query = StreamQuery(QueryIdentity("panx", "c:physics,c:other", "detail"), tuple(sorted(params.items())), 2 if scenario == "budget" else 100)
            return CheckedStreamResponse(selected_detail_stream(bff.state.tap_stream, query, selection))

        # 当：通过 HTTP 消费 BFF，BFF 通过真实连接查询契约替身。
        with serve(bff) as url, httpx.Client(timeout=5) as client:
            response = client.get(url + "/detail")
            events = [Envelope.model_validate_json(chunk) for chunk in response.text.splitlines()]

    # 则：失败不产生成功覆盖；成功必须包含每个源和每个 tag。
    done = events[-1].data
    if scenario in {"count", "failed", "budget"}:
        assert done.get("complete") is not True
        assert "covered_until" not in done
        assert any(event.type == "error" for event in events)
        return
    sections = [event.data for event in events if event.type == "section"]
    assert {section["output"] for section in sections if isinstance(section["output"], str)} == set(outputs)
    assert done["returned"] == (12 if scenario == "duplicates" else 6 if scenario == "scalar" else 4)
    assert done["complete"] is (scenario != "partial")
    assert ("covered_until" in done) is (scenario != "partial")
    assert len([event for event in events if event.type == "meta"]) == 1
    assert len([event for event in events if event.type == "done"]) == 1
    expected = {"new_io_usage", "fs_metadata"} | ({"cpumem"} if scenario in {"scalar", "duplicates"} else set())
    assert {(call["cluster"], call["collector"]) for call in calls} == {(tag, name) for tag in ("c:physics", "c:other") for name in expected}
    assert len(calls) == len(expected) * 2
    assert {call["from"] for call in calls} == {"2026-01-01T00:01:00+00:00"}
    for call in calls:
        fields = set(call["fields"].split(","))
        assert call["collector"] != "io"
        if call["collector"] == "new_io_usage":
            assert "data.job_latency.read_hist" in fields
            assert "data.job_total.rchar_speed" in fields
            assert not any(field.startswith(("data.summary.", "data.process_data.")) for field in fields)
    identities = [section["entity"] for section in sections if section["output"] == "job_io"]
    assert {str(identity) for identity in identities} == {
        str({"collector": name, "cluster": tag, "host": "same"})
        for tag in ("c:physics", "c:other") for name in ("new_io_usage",)
    }
