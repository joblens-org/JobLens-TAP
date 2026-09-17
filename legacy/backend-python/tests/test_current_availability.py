import anyio
import httpx
import pytest
from fastapi import FastAPI

from backend.api import stream_availability
from backend.clusters.resolver import ClusterConfig
from backend.db.engine import get_db, reset_db
from backend.tap.collector_selection import CURRENT_COLLECTORS
from backend.tap.stream_client import StreamClient


@pytest.mark.parametrize("available", ["io", "new_io_usage", "cpumem"])
def test_availability_counts_only_current_collectors(tmp_path, monkeypatch, available):
    # 给定：只有指定采集器含数据，check-job 会误报旧 IO。
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "availability.db"))
    reset_db()
    token = get_db().create_share_token("c", "j", ["tag"], "alice", 1)["token"]
    monkeypatch.setattr(stream_availability.resolver, "get_cluster_config",
                        lambda name: ClusterConfig(name, name, "slurm", ["tag"]))
    calls = []

    def upstream(request):
        calls.append(request)
        count = 7 if request.url.params.get("collector") == available else 0
        return httpx.Response(200, json={"code": 0, "data": {
            "exists": True, "count": 999,
            "records": [{"collector": available}] if count else [],
            "pagination": {"total": count, "returned": int(count > 0)}}})

    async def run():
        async with httpx.AsyncClient(transport=httpx.MockTransport(upstream), base_url="http://tap") as tap:
            app = FastAPI()
            app.state.tap_stream = StreamClient(tap)
            app.include_router(stream_availability.router)
            # 当：通过真实 ASGI 认证端点检查可用性。
            async with httpx.AsyncClient(transport=httpx.ASGITransport(app), base_url="http://bff") as client:
                response = await client.get(f"/share/{token}/availability")
            # 则：旧数据不构成可用性，所有上游查询均显式限定当前采集器。
            assert response.status_code == 200
            assert response.json()["exists"] is (available != "io")
            assert response.json()["count"] == (7 if available != "io" else 0)
            assert {call.url.params["collector"] for call in calls} == set(CURRENT_COLLECTORS)
            assert all(call.url.path == "/data/raw" and call.url.params["size"] == "1" for call in calls)
    try:
        anyio.run(run)
    finally:
        reset_db()
