"""免认证 Agent 端点测试：POST /api/v2/agent/{token}/collect 与 /share。

覆盖：token 校验（404/410）、参数校验（400）、collect 成功/失败、user_groups 取
token 快照（忽略请求体）、share 幂等创建且与 cookie 端点互认。
"""
from __future__ import annotations

import os
import sys
from typing import List, Optional

import pytest
from fastapi.testclient import TestClient

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.api import agent as agent_module
from backend.api.status import PluginStatus
from backend.app.main import app
from backend.db.engine import get_db, reset_db


@pytest.fixture(autouse=True)
def _isolated(tmp_path, monkeypatch):
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "agent_test.db"))
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "dev")
    monkeypatch.setenv("JOBLENS_PUBLIC_BASE_URL", "https://public.example")
    reset_db()
    yield
    reset_db()


def _make_agent_token(username: str = "dev-user", groups: Optional[List[str]] = None) -> str:
    row = get_db().upsert_agent_token(username, groups or ["dev-group"], 720)
    return str(row["token"])


def test_collect_accepted_and_uses_token_snapshot_groups(monkeypatch):
    token = _make_agent_token()
    captured: dict = {}

    def fake_trigger(cluster_name, jobid, user_groups):
        captured["cluster_name"] = cluster_name
        captured["jobid"] = jobid
        captured["user_groups"] = user_groups
        return {"status": "200", "msg": "collection triggered (1/1)", "data": None}

    monkeypatch.setattr(agent_module.collect_service, "trigger_collect", fake_trigger)

    response = TestClient(app).post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "ihep_condor", "job_id": "172.0", "user_groups": ["EVIL"]},
    )

    assert response.status_code == 200
    body = response.json()
    assert body["status"] == "accepted"
    assert body["note"] == "data may take seconds to appear; poll the share URL"
    assert captured == {
        "cluster_name": "ihep_condor",
        "jobid": "172.0",
        "user_groups": ["dev-group"],  # token 快照，忽略请求体 EVIL
    }


def test_collect_success_writes_idempotent_monitor_record(monkeypatch):
    token = _make_agent_token()
    monkeypatch.setattr(
        agent_module.collect_service,
        "trigger_collect",
        lambda *a, **k: {"status": "200", "msg": "collection triggered (1/1)", "data": None},
    )
    client = TestClient(app)

    first = client.post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "ihep_condor", "job_id": "172.0"},
    )
    assert first.status_code == 200
    assert first.json()["recorded"] is True

    record = get_db().get_record_by_username_and_job_id(
        "dev-user", "172.0", cluster_name="ihep_condor", user_groups="dev-group"
    )
    assert record is not None
    assert record["owner"] == "dev-user"
    assert record["monitorStartTime"]

    # 再次触发：幂等，不产生第二条记录
    second = client.post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "ihep_condor", "job_id": "172.0"},
    )
    assert second.status_code == 200
    assert second.json()["recorded"] is True
    assert len(get_db().get_user_records("dev-user")) == 1


def test_collect_already_monitoring_still_ensures_record(monkeypatch):
    token = _make_agent_token()
    monkeypatch.setattr(
        agent_module.collect_service,
        "trigger_collect",
        lambda *a, **k: {
            # 真实 trigger_collect 返回 PluginStatus.SUCCESS 枚举，而非裸字符串 "200"；
            # 用枚举回归锁定：str(枚举) != "200" 曾导致误判为 502。
            "status": PluginStatus.SUCCESS,
            "msg": "already monitoring, collection not re-triggered",
            "data": {"already_monitoring": True},
        },
    )

    response = TestClient(app).post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "ihep_condor", "job_id": "172.0"},
    )

    assert response.status_code == 200
    assert response.json()["recorded"] is True
    assert get_db().get_record_by_username_and_job_id(
        "dev-user", "172.0", cluster_name="ihep_condor", user_groups="dev-group"
    ) is not None


def test_collect_monitor_record_failure_does_not_fail_collect(monkeypatch):
    token = _make_agent_token()
    monkeypatch.setattr(
        agent_module.collect_service,
        "trigger_collect",
        lambda *a, **k: {"status": "200", "msg": "ok", "data": None},
    )

    def broken_add(**kwargs):
        raise RuntimeError("db down")

    monkeypatch.setattr(agent_module.record_service, "add_monitor_record", broken_add)

    response = TestClient(app).post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "ihep_condor", "job_id": "172.0"},
    )

    assert response.status_code == 200
    assert response.json()["recorded"] is False


def test_collect_upstream_failure_returns_502(monkeypatch):
    token = _make_agent_token()

    def fake_trigger(cluster_name, jobid, user_groups):
        return {"status": "J02", "msg": "collection failed: no node", "data": None}

    monkeypatch.setattr(agent_module.collect_service, "trigger_collect", fake_trigger)

    response = TestClient(app).post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "ihep_condor", "job_id": "172.0"},
    )

    assert response.status_code == 502
    assert response.json() == {"error": "collection failed", "message": "collection failed: no node"}


def test_collect_missing_fields_returns_400():
    token = _make_agent_token()
    response = TestClient(app).post(f"/api/v2/agent/{token}/collect", json={"cluster_name": "c"})
    assert response.status_code == 400
    assert response.json() == {"error": "cluster_name and job_id are required"}


def test_share_creates_link_and_is_idempotent_with_cookie_endpoint(monkeypatch):
    token = _make_agent_token(username="dev-user", groups=["dev-group"])
    client = TestClient(app)

    agent_response = client.post(
        f"/api/v2/agent/{token}/share",
        json={"cluster_name": "ihep_condor", "job_id": "172.0"},
    )
    assert agent_response.status_code == 200
    agent_body = agent_response.json()
    assert agent_body["url"].startswith("https://public.example/api/v2/share/")
    assert agent_body["expires_at"]

    # cookie 端点以相同 (cluster, job, groups, created_by) 创建 → 复用同一 token
    cookie_response = client.post(
        "/api/v2/joblens/share",
        json={"cluster_name": "ihep_condor", "job_id": "172.0", "user_groups": ["dev-group"]},
    )
    assert cookie_response.status_code == 200
    assert cookie_response.json()["data"]["url"] == agent_body["url"]


def test_unknown_agent_token_returns_404():
    response = TestClient(app).post(
        "/api/v2/agent/does-not-exist/collect",
        json={"cluster_name": "c", "job_id": "1.0"},
    )
    assert response.status_code == 404
    assert response.json() == {"error": "agent token not found"}


def test_revoked_agent_token_returns_410():
    token = _make_agent_token()
    get_db().revoke_agent_token("dev-user")

    response = TestClient(app).post(
        f"/api/v2/agent/{token}/collect",
        json={"cluster_name": "c", "job_id": "1.0"},
    )
    assert response.status_code == 410
    assert response.json() == {"error": "agent token expired or revoked"}


def test_expired_agent_token_returns_410():
    token = _make_agent_token()
    with get_db()._get_connection() as conn:
        conn.execute(
            "UPDATE agent_tokens SET expires_at = ? WHERE token = ?",
            ("2000-01-01T00:00:00+00:00", token),
        )
        conn.commit()

    response = TestClient(app).post(
        f"/api/v2/agent/{token}/share",
        json={"cluster_name": "c", "job_id": "1.0"},
    )
    assert response.status_code == 410


def test_rotate_invalidates_previous_agent_token(monkeypatch):
    old_token = _make_agent_token()
    new_token = _make_agent_token()  # upsert = rotate
    assert new_token != old_token

    monkeypatch.setattr(
        agent_module.collect_service,
        "trigger_collect",
        lambda *a, **k: {"status": "200", "msg": "ok", "data": None},
    )
    client = TestClient(app)

    old_response = client.post(
        f"/api/v2/agent/{old_token}/collect",
        json={"cluster_name": "c", "job_id": "1.0"},
    )
    new_response = client.post(
        f"/api/v2/agent/{new_token}/collect",
        json={"cluster_name": "c", "job_id": "1.0"},
    )
    assert old_response.status_code == 404
    assert new_response.status_code == 200


def test_guide_returns_token_embedded_document():
    token = _make_agent_token()
    response = TestClient(app).get(f"/api/v2/agent/{token}/guide")

    assert response.status_code == 200
    assert response.headers["content-type"].startswith("text/plain")
    assert response.headers["cache-control"] == "no-store"
    body = response.text
    assert token in body
    assert f"/agent/{token}/collect" in body
    assert f"/agent/{token}/share" in body
    assert "/api/v2/share/" in body
    assert "/api/v2/docs/data-intro" in body
    assert "/api/v2/docs/data-intro/version" in body


def test_guide_unknown_token_returns_404():
    response = TestClient(app).get("/api/v2/agent/does-not-exist/guide")
    assert response.status_code == 404
    assert response.json() == {"error": "agent token not found"}


def test_guide_revoked_token_returns_410():
    token = _make_agent_token()
    get_db().revoke_agent_token("dev-user")

    response = TestClient(app).get(f"/api/v2/agent/{token}/guide")
    assert response.status_code == 410
    assert response.json() == {"error": "agent token expired or revoked"}
