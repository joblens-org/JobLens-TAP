"""
Dashboard 配置持久化 API 单元测试。

测试场景：
1. GET 不存在的 uid → status=="404"
2. PUT + GET → status=="200", version==1, config 正确
3. 再次 PUT 同 uid → version==2
4. DELETE → status=="200"; GET 再次 → status=="404"
5. 非 admin PUT → status=="403"
6. config 非法 JSON → status=="400"
7. PUT 含 tabs 数组的新结构 config → status=="200"
8. PUT 既无 tabs 也无 panels 的 config → status=="400"

使用独立 FastAPI app（不触发 main.py lifespan），TestClient + monkeypatch 模拟权限。
"""
import json
import os
import sys
from unittest.mock import patch

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

# 添加项目根目录到路径
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.auth.state import UserIdentity
from backend.api.dashboards import dashboard_router


VALID_CONFIG = json.dumps({"panels": [{"type": "graph", "title": "CPU"}]})


@pytest.fixture()
def client(tmp_path, monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "dev")
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "test_dashboards.db"))
    app = FastAPI()
    app.include_router(dashboard_router, prefix="/api/v2/joblens")
    with TestClient(app) as c:
        yield c


def _non_admin_user():
    return UserIdentity(
        username="testuser",
        permissions=[],
        groups=[],
        identity=["user"],
        is_admin=False,
    )


def test_get_nonexistent_dashboard_returns_404(client):
    resp = client.get("/api/v2/joblens/dashboards/nonexistent")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "404"
    assert body["msg"] == "not found"


def test_put_then_get_returns_200_and_version_1(client):
    resp = client.put(
        "/api/v2/joblens/dashboards/dash1",
        json={"title": "My Dashboard", "config": VALID_CONFIG},
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "200"
    assert body["data"]["version"] == 1
    assert body["data"]["config"] == VALID_CONFIG
    assert body["data"]["title"] == "My Dashboard"

    resp = client.get("/api/v2/joblens/dashboards/dash1")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "200"
    assert body["data"]["version"] == 1
    assert body["data"]["config"] == VALID_CONFIG


def test_put_twice_increments_version(client):
    client.put(
        "/api/v2/joblens/dashboards/dash2",
        json={"title": "V1", "config": VALID_CONFIG},
    )
    resp = client.put(
        "/api/v2/joblens/dashboards/dash2",
        json={"title": "V2", "config": VALID_CONFIG},
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "200"
    assert body["data"]["version"] == 2


def test_delete_then_get_returns_404(client):
    client.put(
        "/api/v2/joblens/dashboards/dash3",
        json={"title": "To Delete", "config": VALID_CONFIG},
    )
    resp = client.delete("/api/v2/joblens/dashboards/dash3")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "200"
    assert body["msg"] == "deleted"

    resp = client.get("/api/v2/joblens/dashboards/dash3")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "404"


def test_non_admin_put_returns_403(client):
    with patch("backend.auth.state.get_user_from_request", return_value=_non_admin_user()):
        resp = client.put(
            "/api/v2/joblens/dashboards/dash4",
            json={"title": "Forbidden", "config": VALID_CONFIG},
        )
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "403"
    assert body["msg"] == "forbidden"


def test_invalid_config_json_returns_400(client):
    resp = client.put(
        "/api/v2/joblens/dashboards/dash5",
        json={"title": "Bad Config", "config": "not-json{"},
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "400"


# 新多标签结构 config：顶层含 tabs 数组，应被接受
def test_put_with_tabs_config_returns_200(client):
    tabs_config = json.dumps(
        {"version": 2, "tabs": [{"id": "t1", "label": "Resources", "panels": []}]}
    )
    resp = client.put(
        "/api/v2/joblens/dashboards/dash6",
        json={"title": "Tabs Dashboard", "config": tabs_config},
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "200"
    assert body["data"]["config"] == tabs_config


# config 既无 tabs 也无 panels，应被拒绝
def test_put_without_tabs_or_panels_returns_400(client):
    resp = client.put(
        "/api/v2/joblens/dashboards/dash7",
        json={"title": "No Structure", "config": json.dumps({"version": 2})},
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "400"
    assert body["msg"] == "config must contain tabs or panels array"
