from contextlib import asynccontextmanager
import json
from threading import Event

import anyio
from fastapi import FastAPI, Request
import httpx
from starlette.responses import StreamingResponse

from backend.api.streaming import router
from backend.api.joblens import get_username, get_is_admin
from backend.clusters.resolver import ClusterConfig
from backend.db.engine import get_db, reset_db
from backend.tap.stream_client import stream_lifespan
from backend.tests.test_stream_http import serve


def test_authorized_http_success_error_limit_availability_cursor(tmp_path, monkeypatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_SCALAR_SOURCE", "timeseries")
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "http.db"))
    reset_db()
    from backend.api import streaming, stream_availability
    monkeypatch.setattr(streaming.cluster_resolver, "get_cluster_config", lambda name: ClusterConfig(name=name, display_name=name, tags=["ops"], type="slurm"))
    monkeypatch.setattr(stream_availability.resolver, "resolve_tags", lambda config, groups: ["ops"])
    async def visible(*args):
        return args[2] == "j"
    monkeypatch.setattr(streaming.job_service, "job_visible_to_user", visible)
    token = str(get_db().create_share_token("c", "j", ["ops"], "alice", 1)["token"])
    tap = FastAPI()
    release = Event()

    @tap.get("/data/timeseries/stream")
    async def timeseries(request: Request):
        assert request.query_params["metric"] == "cpu"
        assert request.query_params["by"] == "host"
        value = 10 if request.query_params["agg"] == "min" else 42
        async def chunks():
            yield b'{"type":"meta","data":{}}\n'
            yield (json.dumps({"type": "records", "data": {"returned": 1, "records": [{"metric": "cpu", "label": "node-a", "timestamp": "2026-01-01T00:00:00Z", "value": value}]}}) + "\n").encode()
            yield b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"exhausted","returned":1,"stats":{"cpu":{"global_max":42,"global_avg":26}}}}\n'
        return StreamingResponse(chunks(), media_type="application/x-ndjson")

    @tap.get("/data/check-job")
    async def check():
        return {"code": 0, "data": {"exists": True, "count": 2}}

    @tap.get("/data/raw")
    async def available(request: Request):
        collector = request.query_params["collector"]
        return {"code": 0, "data": {"records": [{"collector": collector}], "pagination": {"total": 2}}}

    @tap.api_route("/data/raw/stream", methods=["GET", "POST"])
    async def raw(request: Request):
        async def chunks():
            yield b'{"type":"meta","data":{}}\n'
            if request.query_params.get("collector") == "cpumem":
                yield b'{"type":"records","data":{"records":[{"collector":"cpumem","time":"2026-01-01T00:00:02Z","data":{"summary":{"cpuPercent":42}}},{"collector":"cpumem","time":"2026-01-01T00:00:01Z","data":{"summary":{"cpuPercent":10}}}],"returned":2}}\n'
                yield b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"done","returned":2}}\n'
                return
            yield b'{"type":"records","data":{"records":[{"collector":"new_io_usage","n":9007199254740993}],"returned":1}}\n'
            if request.query_params.get("fields") == "missing":
                return
            if request.query_params.get("fields") == "wait":
                await anyio.to_thread.run_sync(release.wait, 5)
            yield b'{"type":"done","data":{"complete":false,"truncated":true,"stop_reason":"limit","returned":1,"cursor":"pit"}}\n'
        return StreamingResponse(chunks(), media_type="application/x-ndjson")

    with serve(tap) as tap_url:
        @asynccontextmanager
        async def lifespan(app):
            async with stream_lifespan(tap_url) as client:
                app.state.tap_stream = client
                yield
        app = FastAPI(lifespan=lifespan)
        app.dependency_overrides[get_username] = lambda: "alice"
        app.dependency_overrides[get_is_admin] = lambda: False
        app.include_router(router, prefix="/api/v2")
        with serve(app) as url, httpx.Client(base_url=url, timeout=5) as client:
            path = f"/api/v2/share/{token}/stream"
            assert client.get("/api/v2/share/absent/stream").status_code == 404
            detail_body = {"jobId": "j", "cluster_name": "c", "start_time": "2026-01-01T00:00:00Z",
                           "end_time": "2026-01-01T00:00:03Z", "outputs": ["job_cpu"], "max_points": 2}
            detail = [json.loads(line) for line in client.post("/api/v2/joblens/job_monitor_data/stream", json=detail_body).iter_lines()]
            assert detail[-1]["data"]["complete"] is True
            cpu_max = [item for item in detail if item["type"] == "section" and item["data"]["output"] == "job_cpu" and item["data"].get("aggregation") == "max"][-1]
            assert 42 in cpu_max["data"]["payload"]["value"]
            cpu_min = [item for item in detail if item["type"] == "section" and item["data"]["output"] == "job_cpu" and item["data"].get("aggregation") == "min"][-1]
            assert 10 in cpu_min["data"]["payload"]["value"]
            assert client.post("/api/v2/joblens/job_monitor_data/stream", json={**detail_body, "jobId": "forbidden"}).status_code == 403
            assert client.get(path, params={"max_records": 100001}).status_code == 422
            assert client.get(path, params={"collector": "invented"}).status_code == 422
            assert client.post("/api/v2/joblens/job_monitor_data/stream", json={**detail_body, "max_points": 1}).status_code == 422
            assert client.post("/api/v2/joblens/job_monitor_data/stream", json={**detail_body, "outputs": ["invented"]}).status_code == 422
            assert client.post("/api/v2/joblens/job_monitor_data/stream", json={**detail_body, "outputs": []}).status_code == 422
            assert client.get(f"/api/v2/share/{token}/availability").json()["exists"] is True
            assert client.get(path, params={"collector": "io"}).status_code == 422
            assert client.get(path, params={"collector": "io,new_io_usage"}).status_code == 422
            client.params = {"collector": "new_io_usage"}
            data = [json.loads(line) for line in client.get(path).iter_lines()]
            assert [item["type"] for item in data] == ["meta", "records", "done"]
            cursor = data[-1]["data"]["cursor"]
            assert cursor != "pit"
            assert client.get(path, params={"cursor": cursor}).status_code == 200
            assert client.get(path, params={"cursor": cursor, "fields": "changed"}).status_code == 400
            bad = [json.loads(line) for line in client.get(path, params={"fields": "missing"}).iter_lines()]
            assert bad[-1]["type"] == "error"
            with client.stream("GET", path, params={"fields": "wait"}) as response:
                lines = response.iter_lines()
                assert json.loads(next(lines))["type"] == "meta"
                assert json.loads(next(lines))["type"] == "records"
                assert client.get(path, params={"fields": "wait"}).status_code == 429
                release.set()
                assert json.loads(next(lines))["type"] == "done"
    reset_db()
