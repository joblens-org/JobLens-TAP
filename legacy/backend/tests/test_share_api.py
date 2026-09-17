from __future__ import annotations

from collections.abc import Callable
from contextlib import asynccontextmanager
import json
import os
import sys
from typing import Any

import httpx
import pytest
from fastapi import FastAPI, Request
from fastapi.testclient import TestClient
from starlette.responses import Response

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.api import streaming
from backend.app.main import app
from backend.clusters.resolver import ClusterConfig
from backend.db.engine import get_db, reset_db
from backend.services.detail_protocol import PROTOCOL_VERSION
from backend.share.guide import build_agent_guide
from backend.tap.collector_selection import CURRENT_COLLECTORS
from backend.tap.stream_client import stream_lifespan
from backend.tests.test_stream_http import serve


@pytest.fixture(autouse=True)
def _isolated_db(tmp_path, monkeypatch):
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "share_api_test.db"))
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "dev")
    monkeypatch.setenv("JOBLENS_PUBLIC_BASE_URL", "https://public.example")
    reset_db()
    yield
    reset_db()


def test_create_job_share_returns_idempotent_public_url() -> None:
    client = TestClient(app)
    payload = {
        "cluster_name": "cluster-a",
        "job_id": "123.0'; DROP TABLE share_tokens; --",
        "user_groups": ["ops", "analysis", "ops"],
    }

    first_response = client.post("/api/v2/joblens/share", json=payload)
    second_response = client.post("/api/v2/joblens/share", json=payload)

    assert first_response.status_code == 200
    assert second_response.status_code == 200
    first_data = first_response.json()["data"]
    second_data = second_response.json()["data"]
    assert second_data["token"] == first_data["token"]
    assert first_data["url"] == f"https://public.example/api/v2/share/{first_data['token']}"
    assert first_data["expires_at"]

    stored = get_db().get_share_token_by_token(first_data["token"])
    assert stored is not None
    assert stored["job_id"] == payload["job_id"]
    assert json.loads(str(stored["user_groups"])) == ["analysis", "ops"]


def test_create_job_share_missing_required_fields_returns_business_error() -> None:
    client = TestClient(app)

    response = client.post("/api/v2/joblens/share", json={"cluster_name": "cluster-a"})

    assert response.status_code == 400
    assert response.json() == {
        "error": {
            "code": "INVALID_REQUEST",
            "message": "cluster_name and job_id are required",
        }
    }


def test_agent_token_lifecycle_uses_server_session_groups_and_no_store_header() -> None:
    client = TestClient(app)

    empty_response = client.get("/api/v2/joblens/agent-token")
    first_create_response = client.post("/api/v2/joblens/agent-token", json={"user_groups": ["body-group"]})
    second_create_response = client.post("/api/v2/joblens/agent-token", json={"user_groups": ["body-group"]})
    after_rotate_response = client.get("/api/v2/joblens/agent-token")
    delete_response = client.delete("/api/v2/joblens/agent-token")
    after_delete_response = client.get("/api/v2/joblens/agent-token")

    assert empty_response.status_code == 200
    assert empty_response.headers["cache-control"] == "no-store"
    assert empty_response.json() == {"data": None, "meta": {}}

    assert first_create_response.status_code == 200
    assert second_create_response.status_code == 200
    first_row = first_create_response.json()["data"]
    second_row = second_create_response.json()["data"]
    assert first_row["username"] == "dev-user"
    assert second_row["username"] == "dev-user"
    assert second_row["token"] != first_row["token"]
    assert json.loads(second_row["user_groups"]) == ["dev-group"]
    assert second_row["revoked"] == 0

    assert after_rotate_response.status_code == 200
    assert after_rotate_response.headers["cache-control"] == "no-store"
    assert after_rotate_response.json()["data"]["token"] == second_row["token"]

    with get_db()._get_connection() as conn:
        cursor = conn.cursor()
        cursor.execute("SELECT COUNT(*) FROM agent_tokens WHERE username = ?", ("dev-user",))
        assert cursor.fetchone()[0] == 1

    assert delete_response.status_code == 200
    assert delete_response.json() == {"data": None, "meta": {}}
    assert after_delete_response.status_code == 200
    assert after_delete_response.json()["data"]["revoked"] == 1


def test_cookie_auth_endpoints_require_session_when_external_ticket_mode(monkeypatch) -> None:
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "external_ticket")
    client = TestClient(app)

    response = client.get("/api/v2/joblens/agent-token")

    assert response.status_code == 401
    assert response.json() == {"detail": "No valid session"}


def test_share_url_recovers_public_shape_from_forwarded_headers(monkeypatch) -> None:
    """env 未配置时，从 X-Forwarded-Proto/Host/Prefix 恢复被 nginx rewrite 剥掉的公网形态。"""
    monkeypatch.delenv("JOBLENS_PUBLIC_BASE_URL", raising=False)
    monkeypatch.delenv("JOBLENS_FRONTEND_PUBLIC_BASE_URL", raising=False)
    client = TestClient(app)

    response = client.post(
        "/api/v2/joblens/share",
        json={"cluster_name": "cluster-a", "job_id": "42.0"},
        headers={
            "X-Forwarded-Proto": "https",
            "X-Forwarded-Host": "ink.example",
            "X-Forwarded-Prefix": "/joblens",
        },
    )

    assert response.status_code == 200
    data = response.json()["data"]
    assert data["url"] == f"https://ink.example/joblens/api/v2/share/{data['token']}"


def test_share_url_falls_back_to_request_host_without_headers(monkeypatch) -> None:
    monkeypatch.delenv("JOBLENS_PUBLIC_BASE_URL", raising=False)
    monkeypatch.delenv("JOBLENS_FRONTEND_PUBLIC_BASE_URL", raising=False)
    client = TestClient(app)

    response = client.post(
        "/api/v2/joblens/share",
        json={"cluster_name": "cluster-a", "job_id": "42.0"},
    )

    assert response.status_code == 200
    data = response.json()["data"]
    assert data["url"].startswith("http://testserver/api/v2/share/")


# ---------------------------------------------------------------------------
# share/agent 流车道对外契约回归（detail-pipeline-performance todo #8）
#
# 外部契约背景：外部 AI Agent 按 backend/share/guide.py 的指引消费
# /api/v2/share/{token}/stream，用 done.complete / done.truncated 判定完整性。
# v2 详情协议升级的红线：share/agent 车道事件形状与语义不变，仅
# protocol_version 数值与 additive 字段允许演进。
#
# 钉死的 v1 契约键集（ground truth：git a8352e8，即 v2 动工前的 main）：
# - 事件类型集：{meta, records, done, error}（上游 ping 被车道吞掉，不上 wire）
# - meta.data：上游透传 + protocol_version + cursor_scope（后端自有键）
# - done.data：DoneData 六键 complete/truncated/stop_reason/returned/cursor/
#   failed_clusters；covered_until 不是本车道后端发射键，仅容忍上游透传
# - records.data：records/returned；error.data：kind/message
#
# stale_state 防线：键集对比永远针对每次测试经真实 uvicorn + 假 TAP
# 新鲜采集的 wire 帧（_drive_share_stream），不用落盘 fixture 冒充"当前输出"。
# ---------------------------------------------------------------------------

SHARE_STREAM_EVENT_TYPES = frozenset({"meta", "records", "done", "error"})
V1_SHARE_META_KEYS = frozenset({"protocol_version", "cursor_scope"})
V1_SHARE_DONE_KEYS = frozenset({
    "complete", "truncated", "stop_reason", "returned", "cursor", "failed_clusters",
})
V1_SHARE_RECORDS_KEYS = frozenset({"records", "returned"})
V1_SHARE_ERROR_KEYS = frozenset({"kind", "message"})
V1_SHARE_CREATE_DATA_KEYS = frozenset({
    "token", "url", "stream_url", "availability_url", "protocol_version", "expires_at",
})


def assert_contract_keys_additive_only(
    pinned: frozenset[str], emitted: set[str] | frozenset[str], *, where: str
) -> list[str]:
    """v1 契约键集 vs 当前真实输出的字段级 diff：只允许 additive。

    删除与改名都表现为 removed 非空 → 立即大声失败并给出双侧键集；
    additions 按契约容忍（additive-only），返回给调用方按场景断言。
    """
    removed = sorted(pinned - set(emitted))
    assert not removed, (
        f"{where}: v1 契约键被删除或改名: {removed} "
        f"(pinned={sorted(pinned)}, emitted={sorted(emitted)})"
    )
    return sorted(set(emitted) - set(pinned))


def _assert_envelope(frame: object) -> dict[str, Any]:
    assert isinstance(frame, dict) and set(frame) == {"type", "data"}, frame
    return frame


def _drive_share_stream(
    monkeypatch: pytest.MonkeyPatch,
    events_for: Callable[[str], list[dict[str, Any]]],
    query: dict[str, str] | None = None,
) -> list[dict[str, Any]]:
    """端到端驱动 share 流车道，返回新鲜采集的全部 wire 帧。

    结构与 test_stream_authorized_http 相同：真实 uvicorn 起 假 TAP 与
    挂载真 router 的 BFF 双服务，经 stream_lifespan 接线，GET
    /api/v2/share/{token}/stream 逐行解析。events_for(collector) 返回该
    collector 分支的 TAP 上游 NDJSON 事件（v1 形态）。
    """
    monkeypatch.setattr(
        streaming.cluster_resolver,
        "get_cluster_config",
        lambda name: ClusterConfig(name=name, display_name=name, tags=["ops"], type="slurm"),
    )
    token = str(get_db().create_share_token("c", "j", ["ops"], "alice", 1)["token"])
    tap = FastAPI()

    @tap.get("/data/raw/stream")
    async def raw(request: Request) -> Response:
        events = events_for(request.query_params["collector"])
        return Response(
            "".join(json.dumps(event) + "\n" for event in events),
            media_type="application/x-ndjson",
        )

    with serve(tap) as tap_url:

        @asynccontextmanager
        async def lifespan(app: FastAPI):
            async with stream_lifespan(tap_url) as client:
                app.state.tap_stream = client
                yield

        bff = FastAPI(lifespan=lifespan)
        bff.include_router(streaming.router, prefix="/api/v2")
        with serve(bff) as url, httpx.Client(base_url=url, timeout=10) as client:
            response = client.get(f"/api/v2/share/{token}/stream", params=query or {})
            assert response.status_code == 200, response.text
            return [json.loads(line) for line in response.iter_lines()]


def test_share_create_response_pins_agent_contract_keys() -> None:
    """guide §2：创建响应 data 键集相对 v1 只允许 additive，版本号与单一常量同源。"""
    client = TestClient(app)
    data = client.post(
        "/api/v2/joblens/share", json={"cluster_name": "cluster-a", "job_id": "42.0"}
    ).json()["data"]

    assert_contract_keys_additive_only(
        V1_SHARE_CREATE_DATA_KEYS, set(data), where="share 创建响应 data"
    )
    assert data["protocol_version"] == PROTOCOL_VERSION == 2
    assert data["stream_url"] == f"{data['url']}/stream"
    assert data["availability_url"] == f"{data['url']}/availability"
    for key in ("token", "url", "stream_url", "availability_url", "expires_at"):
        assert isinstance(data[key], str) and data[key]


def test_agent_guide_pins_stream_lane_contract_wording() -> None:
    """guide.py 是外部 Agent 的隐式 wire contract：v2 语义声明不得被静默改写。"""
    text = build_agent_guide("https://public.example", "agent-token")
    assert f"protocol_version={PROTOCOL_VERSION}" in text
    # ShareDialog 指引外部 Agent 校验的完整性判定与事件类型集声明
    assert "done.complete" in text and "truncated" in text
    assert "meta/records/done/error" in text
    # additive-only 条款：未知新增键不得判协议错误
    assert "容忍" in text
    assert "/stream" in text


def test_share_stream_single_collector_event_contract(monkeypatch) -> None:
    """单采集器全链路：事件类型集与 meta/records/done 键集相对 v1 仅 additive。"""

    def events_for(collector: str) -> list[dict[str, Any]]:
        return [
            {"type": "meta", "data": {}},
            {"type": "ping", "data": None},  # 上游 ping 必须被车道吞掉，不上 wire
            {
                "type": "records",
                "data": {
                    "records": [{"collector": collector, "n": 9007199254740993}],
                    "returned": 1,
                },
            },
            {
                "type": "done",
                "data": {"complete": True, "truncated": False, "returned": 1, "stop_reason": "exhausted"},
            },
        ]

    frames = [
        _assert_envelope(frame)
        for frame in _drive_share_stream(monkeypatch, events_for, query={"collector": "new_io_usage"})
    ]

    assert [frame["type"] for frame in frames] == ["meta", "records", "done"]
    assert {frame["type"] for frame in frames} <= SHARE_STREAM_EVENT_TYPES

    meta = frames[0]["data"]
    assert_contract_keys_additive_only(V1_SHARE_META_KEYS, set(meta), where="share meta.data")
    assert isinstance(meta["protocol_version"], int)
    assert meta["protocol_version"] == PROTOCOL_VERSION  # v1→v2 唯一允许的值变更
    assert isinstance(meta["cursor_scope"], str) and meta["cursor_scope"]

    records = frames[1]["data"]
    assert_contract_keys_additive_only(V1_SHARE_RECORDS_KEYS, set(records), where="share records.data")
    assert isinstance(records["returned"], int)
    assert records["returned"] == len(records["records"]) == 1

    done = frames[2]["data"]
    assert_contract_keys_additive_only(V1_SHARE_DONE_KEYS, set(done), where="share done.data")
    assert done["complete"] is True and done["truncated"] is False
    assert isinstance(done["stop_reason"], str) and done["stop_reason"] == "exhausted"
    assert isinstance(done["returned"], int) and done["returned"] == 1
    assert isinstance(done["cursor"], str) and done["cursor"] == ""
    assert done["failed_clusters"] == []
    # covered_until 在本车道保持 optional：后端不发射，出现即契约漂移
    assert "covered_until" not in done


def test_share_stream_multi_collector_synthetic_done_contract(monkeypatch) -> None:
    """多采集器聚合分支：合成 done 帧的键集与语义与 v1 完全一致。"""

    def events_for(collector: str) -> list[dict[str, Any]]:
        return [
            {"type": "meta", "data": {}},
            {
                "type": "records",
                "data": {"records": [{"collector": collector, "i": 1}], "returned": 1},
            },
            {
                "type": "done",
                "data": {"complete": True, "truncated": False, "returned": 1, "stop_reason": "exhausted"},
            },
        ]

    frames = [_assert_envelope(frame) for frame in _drive_share_stream(monkeypatch, events_for)]
    expected_collectors = len(CURRENT_COLLECTORS)

    assert [frame["type"] for frame in frames] == ["meta"] + ["records"] * expected_collectors + ["done"]
    assert {frame["type"] for frame in frames} <= SHARE_STREAM_EVENT_TYPES

    meta = frames[0]["data"]
    assert_contract_keys_additive_only(V1_SHARE_META_KEYS, set(meta), where="share meta.data")
    assert meta["protocol_version"] == PROTOCOL_VERSION

    done = frames[-1]["data"]
    assert_contract_keys_additive_only(V1_SHARE_DONE_KEYS, set(done), where="share done.data")
    assert isinstance(done["returned"], int) and done["returned"] == expected_collectors
    assert done["complete"] is True and done["truncated"] is False
    assert done["stop_reason"] == "exhausted"
    assert done["cursor"] == "" and done["failed_clusters"] == []
    assert "covered_until" not in done


def test_share_stream_truncated_done_semantics_unchanged(monkeypatch) -> None:
    """截断上游：done.complete=false 且 truncated=true 原样透传（外部水位判定依据）。"""

    def events_for(collector: str) -> list[dict[str, Any]]:
        return [
            {"type": "meta", "data": {}},
            {
                "type": "records",
                "data": {"records": [{"collector": collector, "i": 1}], "returned": 1},
            },
            {
                "type": "done",
                "data": {
                    "complete": False,
                    "truncated": True,
                    "returned": 1,
                    "stop_reason": "limit",
                    "cursor": "pit",
                },
            },
        ]

    frames = _drive_share_stream(monkeypatch, events_for, query={"collector": "new_io_usage"})

    done = frames[-1]["data"]
    assert_contract_keys_additive_only(V1_SHARE_DONE_KEYS, set(done), where="share done.data")
    # guide 语义："只有完整 EOF 且 done.complete=true、truncated=false 才可推进覆盖水位"
    assert done["complete"] is False
    assert done["truncated"] is True
    assert done["stop_reason"] == "limit"
    # 单 tag 单采集器：上游游标被重新签名后继续下发（非空 str）
    assert isinstance(done["cursor"], str) and done["cursor"]


def test_share_stream_error_frame_contract(monkeypatch) -> None:
    """上游缺 done（提前 EOF）：车道降级为 error 帧，形状保持 {kind, message}。"""

    def events_for(collector: str) -> list[dict[str, Any]]:
        return [
            {"type": "meta", "data": {}},
            {
                "type": "records",
                "data": {"records": [{"collector": collector, "i": 1}], "returned": 1},
            },
            # 故意无 done：流在 records 后提前结束
        ]

    frames = [
        _assert_envelope(frame)
        for frame in _drive_share_stream(monkeypatch, events_for, query={"collector": "new_io_usage"})
    ]

    assert [frame["type"] for frame in frames] == ["meta", "records", "error"]
    assert {frame["type"] for frame in frames} <= SHARE_STREAM_EVENT_TYPES
    error = frames[-1]["data"]
    assert_contract_keys_additive_only(V1_SHARE_ERROR_KEYS, set(error), where="share error.data")
    assert isinstance(error["kind"], str) and error["kind"]
    assert isinstance(error["message"], str)
