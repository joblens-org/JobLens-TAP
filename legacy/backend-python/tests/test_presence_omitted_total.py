"""TAP 省略零计数时，共享预检与真实 HTTP 的兼容性回归。"""

from collections.abc import AsyncGenerator
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Final

import httpx
import pytest
from fastapi import FastAPI, Request
from pydantic import JsonValue, ValidationError

from backend.api import stream_availability
from backend.clusters.resolver import ClusterConfig
from backend.clusters import resolver
from backend.db.engine import get_db, reset_db
from backend.tap import router
from backend.tap.collector_selection import CURRENT_COLLECTORS
from backend.tap.presence import PresenceEnvelope, PresenceError
from backend.tap.stream_client import stream_lifespan
from backend.tests.test_stream_http import serve


@pytest.mark.parametrize("pagination", [
    {"has_more": False, "returned": 0},
    {"total": 0},
    {"total": 0, "has_more": False, "returned": 0},
])
def test_zero_when_empty_page_has_valid_pagination(pagination: JsonValue) -> None:
    # 给定：空页可以显式为零，也可以使用 Go 的省略零格式。
    payload = {"code": 0, "data": {"records": [], "pagination": pagination}}
    # 当：通过共享解析器查询。
    count = PresenceEnvelope.model_validate(payload).count_for("cpumem")
    # 则：确认为零。
    assert count == 0


MALFORMED_DATA: Final[list[JsonValue]] = [
    {"records": [], "pagination": {}},
    {"records": [], "pagination": {"returned": 0}},
    {"records": [], "pagination": {"has_more": False}},
    {"records": [{"collector": "cpumem"}], "pagination": {"returned": 1, "has_more": True}},
    {"records": [], "pagination": {"returned": 1, "has_more": False}},
    {"records": [], "pagination": {"returned": 0, "has_more": True}},
    {"records": [], "pagination": {"total": None}},
    {"records": [], "pagination": {"total": True}},
    {"records": [], "pagination": {"total": -1}},
    {"records": [], "pagination": {"total": "0"}},
    {"records": [], "pagination": {"total": 2}},
    {"records": [], "pagination": {"total": 0, "returned": True}},
    {"records": [], "pagination": {"total": 0, "has_more": "false"}},
    {"records": [], "pagination": {"total": 0, "returned": None}},
    {"records": [{"collector": "io"}], "pagination": {"total": 1}},
    {"records": [{}], "pagination": {"total": 1}},
    {"records": [{"collector": "cpumem"}], "pagination": {"total": 1, "returned": 0}},
    {"records": [{"collector": "cpumem"}, {"collector": "cpumem"}], "pagination": {"total": 2}},
    {"records": None, "pagination": {"returned": 0, "has_more": False}},
    {"records": []},
]


@pytest.mark.parametrize("data", MALFORMED_DATA)
def test_rejection_when_presence_is_malformed(data: JsonValue) -> None:
    # 给定：缺失计数不能掩盖非空、分页矛盾或损坏记录。
    payload = {"code": 0, "data": data}
    # 当：尝试解析并读取计数。
    # 则：边界解析或一致性校验拒绝响应。
    with pytest.raises((ValidationError, PresenceError)):
        _ = PresenceEnvelope.model_validate(payload).count_for("cpumem")


@pytest.mark.parametrize("available", ["cpumem", "new_io_usage", "none"])
def test_sync_precheck_when_other_collectors_omit_zero(
    monkeypatch: pytest.MonkeyPatch, available: str,
) -> None:
    # 给定：同步采集预检的其他采集器返回真实空页格式。
    def raw(**params: JsonValue) -> JsonValue:
        collector = params["collector"]
        if collector == available:
            return {"code": 0, "data": {"records": [{"collector": collector}], "pagination": {"total": 7}}}
        return {"code": 0, "data": {"records": [], "pagination": {"returned": 0, "has_more": False}}}

    monkeypatch.setattr(router, "tap_query_raw", raw)
    monkeypatch.setattr(router, "monitoring_time", lambda *args: {})
    # 当：执行与 collect 相同的共享预检。
    result = router.tap_check_job_by_cluster(ClusterConfig("c", "c", "slurm", ["tag"]), "j")
    # 则：成功且保留新 IO 就绪判断。
    assert result["code"] == 0
    assert result["data"]["count"] == (0 if available == "none" else 7)
    assert result["data"]["exists"] is (available != "none")
    assert result["data"]["new_io_ready"] is (available == "new_io_usage")


@pytest.mark.parametrize("scenario", ["mixed", "empty", "invalid"])
def test_authorized_availability_when_tap_omits_zero_over_http(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, scenario: str,
) -> None:
    # 给定：临时数据库中的有效分享凭证与真实环回 TAP HTTP 服务。
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "presence.db"))
    reset_db()
    def cluster_config(name: str) -> ClusterConfig:
        return ClusterConfig(name, name, "slurm", ["tag"])

    monkeypatch.setattr(resolver, "get_cluster_config", cluster_config)
    calls: list[str] = []
    tap = FastAPI()

    def upstream(request: Request) -> JsonValue:
        assert request.query_params["cluster"] == "c"
        assert request.query_params["job"] == "j"
        assert request.query_params["size"] == "1"
        collector = request.query_params["collector"]
        calls.append(collector)
        if scenario == "invalid":
            return {"code": 0, "data": {"records": [{"collector": collector}], "pagination": {"returned": 1, "has_more": True}}}
        if scenario == "mixed" and collector == "cpumem":
            return {"code": 0, "data": {"records": [{"collector": collector}], "pagination": {"total": 7, "returned": 1, "has_more": True}}}
        return {"code": 0, "data": {"records": [], "pagination": {"returned": 0, "has_more": False}}}

    tap.add_api_route("/data/raw", upstream, methods=["GET"])
    try:
        token = get_db().create_share_token("c", "j", ["tag"], "alice", 1)["token"]
        with serve(tap) as tap_url:
            @asynccontextmanager
            async def lifespan(app: FastAPI) -> AsyncGenerator[None]:
                async with stream_lifespan(tap_url) as stream:
                    app.state.tap_stream = stream
                    yield

            app = FastAPI(lifespan=lifespan)
            app.include_router(stream_availability.router, prefix="/api/v2")
            with serve(app) as url, httpx.Client(base_url=url, timeout=5) as client:
                # 当：通过真实 TCP 请求授权 availability，不输出凭证或请求 URL。
                response = client.get(f"/api/v2/share/{token}/availability")
                # 则：混合/空页成功，非空缺失计数仍为 502。
                print(f"availability {scenario}: HTTP {response.status_code} {response.text}")
                assert response.status_code == (502 if scenario == "invalid" else 200)
                if scenario != "invalid":
                    assert response.json()["exists"] is (scenario == "mixed")
                    assert response.json()["count"] == (7 if scenario == "mixed" else 0)
                    assert set(calls) == set(CURRENT_COLLECTORS)
    finally:
        reset_db()
