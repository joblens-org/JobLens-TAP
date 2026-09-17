"""passwd 认证模式：凭证存储层测试。"""
from __future__ import annotations

import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest


@pytest.fixture()
def store_mod(tmp_path, monkeypatch):
    monkeypatch.setenv("DB_PATH", str(tmp_path / "passwd_store_test.db"))
    from backend.auth import passwd as auth_passwd

    auth_passwd.passwd_store._reset()
    yield auth_passwd
    auth_passwd.passwd_store._reset()


def test_hash_roundtrip(store_mod):
    stored = store_mod.hash_password("s3cret-pass")
    assert stored.startswith("scrypt$")
    assert store_mod.verify_password("s3cret-pass", stored)
    assert not store_mod.verify_password("wrong", stored)
    # 空值/畸形哈希不炸
    assert not store_mod.verify_password("x", "")
    assert not store_mod.verify_password("x", "garbage$not$scrypt")


def test_seed_admin_from_env(store_mod, monkeypatch):
    monkeypatch.setenv("JOBLENS_ADMIN_PASSWORD", "init-pass-123")
    store_mod.passwd_store.seed_admin_if_empty()
    user = store_mod.passwd_store.authenticate_user("admin", "init-pass-123")
    assert user is not None
    assert user["username"] == "admin"
    assert "joblens:admin" in user["permissions"]
    assert not store_mod.passwd_store.authenticate_user("admin", "wrong")


def test_seed_admin_random_when_unset(store_mod, monkeypatch, caplog):
    monkeypatch.delenv("JOBLENS_ADMIN_PASSWORD", raising=False)
    with caplog.at_level("ERROR"):
        store_mod.passwd_store.seed_admin_if_empty()
    assert "管理员初始密码" in caplog.text  # 随机密码一次性打印
    # 已建号后，再次 seed 不得覆盖（即使 env 后来给了新值）
    monkeypatch.setenv("JOBLENS_ADMIN_PASSWORD", "another-pass-456")
    store_mod.passwd_store.seed_admin_if_empty()
    assert store_mod.passwd_store.authenticate_user("admin", "another-pass-456") is None


def test_access_code_lifecycle(store_mod):
    code = store_mod.passwd_store.create_access_code(
        label="visit-a",
        permissions=["joblens:user", "joblens:read"],
        linked_username="alice",
        created_by="admin",
        ttl_hours=2,
    )
    assert code.startswith("jl_")
    identity = store_mod.passwd_store.authenticate_access_code(code)
    assert identity is not None
    assert identity["username"] == "alice"
    assert "joblens:read" in identity["permissions"]
    # code 可重复使用直到吊销/过期
    assert store_mod.passwd_store.authenticate_access_code(code) is not None

    listing = store_mod.passwd_store.list_access_codes()
    assert len(listing) == 1
    assert "code_hash" not in listing[0]  # 列表绝不暴露哈希
    assert listing[0]["label"] == "visit-a"

    assert store_mod.passwd_store.revoke_access_code(listing[0]["id"]) is True
    assert store_mod.passwd_store.authenticate_access_code(code) is None
    assert store_mod.passwd_store.revoke_access_code(listing[0]["id"]) is False


def test_access_code_expiry_field(store_mod):
    permanent = store_mod.passwd_store.create_access_code(
        label="forever", permissions=["joblens:read"],
        linked_username=None, created_by="admin", ttl_hours=None,
    )
    temporary = store_mod.passwd_store.create_access_code(
        label="temp", permissions=["joblens:read"],
        linked_username=None, created_by="admin", ttl_hours=2,
    )
    by_label = {c["label"]: c for c in store_mod.passwd_store.list_access_codes()}
    assert by_label["forever"]["expires_at"] is None
    assert by_label["temp"]["expires_at"] is not None
    assert store_mod.passwd_store.authenticate_access_code(permanent) is not None
    assert store_mod.passwd_store.authenticate_access_code(temporary) is not None


def test_access_code_without_link_uses_label(store_mod):
    code = store_mod.passwd_store.create_access_code(
        label="visitor-bob", permissions=["joblens:read"],
        linked_username=None, created_by="admin", ttl_hours=None,
    )
    identity = store_mod.passwd_store.authenticate_access_code(code)
    assert identity["username"] == "visitor-bob"
    assert identity["identity"] == ["user"]


def test_throttle_lockout(store_mod):
    key = "admin:10.0.0.1"
    for _ in range(5):
        assert store_mod.passwd_store.check_throttle(key) is False
        store_mod.passwd_store.record_failure(key)
    assert store_mod.passwd_store.check_throttle(key) is True
    store_mod.passwd_store.record_success(key)
    assert store_mod.passwd_store.check_throttle(key) is False


# ------------------------------------------------------------------
# 端点级测试（自建 app 挂 auth 路由，不 import main，与既有测试模式一致）
# ------------------------------------------------------------------

@pytest.fixture()
def passwd_app(tmp_path, monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    monkeypatch.setenv("DB_PATH", str(tmp_path / "passwd_api_test.db"))
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "passwd")
    monkeypatch.setenv("JOBLENS_AUTH_COOKIE_SECURE", "false")
    monkeypatch.setenv("JOBLENS_AUTH_PUBLIC_BASE_URL", "http://testserver")
    monkeypatch.setenv("JOBLENS_ADMIN_PASSWORD", "init-pass-123")

    from backend.auth import passwd as auth_passwd, state as auth_state
    from backend.auth.routes import auth_router

    auth_passwd.passwd_store._reset()
    auth_state.session_store._reset()
    auth_passwd.passwd_store.seed_admin_if_empty()

    app = FastAPI()
    app.include_router(auth_router)
    app.include_router(auth_passwd.passwd_router)
    client = TestClient(app)
    client.headers.update({"Origin": "http://testserver"})
    yield client
    auth_passwd.passwd_store._reset()
    auth_state.session_store._reset()


def _login(client, username, password):
    return client.post(
        "/auth/passwd/login", json={"username": username, "password": password}
    )


def test_admin_login_flow(passwd_app):
    resp = _login(passwd_app, "admin", "init-pass-123")
    assert resp.status_code == 200
    assert resp.json()["user"]["username"] == "admin"
    me = passwd_app.get("/auth/me")
    assert me.status_code == 200
    assert me.json()["username"] == "admin"
    assert me.json()["is_admin"] is True


def test_login_rejects_cross_origin(passwd_app):
    resp = passwd_app.post(
        "/auth/passwd/login",
        json={"username": "admin", "password": "init-pass-123"},
        headers={"Origin": "http://evil.example"},
    )
    assert resp.status_code == 403


def test_login_rejects_wrong_password(passwd_app):
    resp = _login(passwd_app, "admin", "wrong-pass")
    assert resp.status_code == 401


def test_brute_force_lockout(passwd_app):
    for _ in range(5):
        resp = _login(passwd_app, "admin", "wrong-pass")
        assert resp.status_code == 401
    # 正确密码也会被锁（防在线爆破）
    resp = _login(passwd_app, "admin", "init-pass-123")
    assert resp.status_code == 429


def test_login_rejects_cross_mode(monkeypatch, passwd_app):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "external_ticket")
    resp = _login(passwd_app, "admin", "init-pass-123")
    assert resp.status_code == 501


def test_access_code_admin_api(passwd_app):
    assert _login(passwd_app, "admin", "init-pass-123").status_code == 200
    csrf = passwd_app.get("/auth/csrf").json()["csrf_token"]

    create = passwd_app.post(
        "/auth/admin/access-codes",
        json={
            "label": "visit-a",
            "permissions": ["joblens:read"],
            "linked_username": "alice",
            "ttl_hours": 1,
        },
        headers={"X-CSRF-Token": csrf},
    )
    assert create.status_code == 200
    code = create.json()["code"]
    assert code.startswith("jl_")

    listing = passwd_app.get("/auth/admin/access-codes")
    assert listing.status_code == 200
    assert len(listing.json()["codes"]) == 1
    assert "code_hash" not in listing.json()["codes"][0]

    # 用分发码登录 → 受限身份
    resp = _login(passwd_app, "", code)
    assert resp.status_code == 200
    me = passwd_app.get("/auth/me")
    assert me.json()["username"] == "alice"
    assert me.json()["is_admin"] is False

    # 受限身份不能调管理 API（无 CSRF 头也拦）
    forbidden = passwd_app.post(
        "/auth/admin/access-codes",
        json={"label": "x", "permissions": ["joblens:read"]},
        headers={"X-CSRF-Token": "anything"},
    )
    assert forbidden.status_code == 403

    # 分发码不允许授予 admin 权限
    admin_code = passwd_app.post(
        "/auth/admin/access-codes",
        json={"label": "bad", "permissions": ["joblens:admin"]},
        headers={"X-CSRF-Token": csrf},
    )
    # 当前 client 已是受限身份，应 403（权限不足）而非创建成功
    assert admin_code.status_code == 403


def test_admin_change_password(passwd_app):
    assert _login(passwd_app, "admin", "init-pass-123").status_code == 200
    csrf = passwd_app.get("/auth/csrf").json()["csrf_token"]
    resp = passwd_app.put(
        "/auth/admin/password",
        json={"current_password": "init-pass-123", "new_password": "new-strong-pass-456"},
        headers={"X-CSRF-Token": csrf},
    )
    assert resp.status_code == 200
    assert _login(passwd_app, "admin", "init-pass-123").status_code == 401
    assert _login(passwd_app, "admin", "new-strong-pass-456").status_code == 200


def test_admin_api_requires_csrf(passwd_app):
    assert _login(passwd_app, "admin", "init-pass-123").status_code == 200
    resp = passwd_app.post(
        "/auth/admin/access-codes",
        json={"label": "no-csrf", "permissions": ["joblens:read"]},
    )
    assert resp.status_code == 403
