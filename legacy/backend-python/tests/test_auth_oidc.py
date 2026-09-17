"""oidc 认证模式：state 存储与端到端流程测试（HTTP 打桩）。"""
from __future__ import annotations

import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest


@pytest.fixture(autouse=True)
def temp_db(tmp_path, monkeypatch):
    monkeypatch.setenv("DB_PATH", str(tmp_path / "auth_oidc_test.db"))
    from backend.auth import state as auth_state

    auth_state.session_store._reset()
    yield
    auth_state.session_store._reset()


def test_oidc_state_roundtrip():
    from backend.auth.state import session_store

    state, code_verifier, nonce = session_store.create_oidc_state("/joblens")
    assert len(state) >= 32
    assert len(code_verifier) >= 40
    assert len(nonce) >= 16
    loaded = session_store.consume_oidc_state(state)
    assert loaded is not None
    assert loaded["next_path"] == "/joblens"
    assert loaded["code_verifier"] == code_verifier
    assert loaded["nonce"] == nonce
    # 一次性消费：第二次取不到
    assert session_store.consume_oidc_state(state) is None


def test_oidc_state_rejects_forged():
    from backend.auth.state import session_store

    assert session_store.consume_oidc_state("forged-state-0123456789abcdef") is None


# ------------------------------------------------------------------
# 端点级测试（打桩 issuer HTTP：discovery / jwks / token）
# ------------------------------------------------------------------

import json
import time

import jwt as pyjwt
from cryptography.hazmat.primitives.asymmetric import rsa
from fastapi import FastAPI
from fastapi.testclient import TestClient

from backend.auth import oidc as auth_oidc

_RSA_KEY = rsa.generate_private_key(public_exponent=65537, key_size=2048)
_TEST_JWK = json.loads(pyjwt.algorithms.RSAAlgorithm.to_jwk(_RSA_KEY.public_key()))
_TEST_JWK["kid"] = "test-key-1"
_TEST_JWKS = {"keys": [_TEST_JWK]}


def _make_id_token(groups: list[str], nonce: str | None) -> str:
    return pyjwt.encode(
        {
            "iss": "https://sso.example",
            "aud": "joblens",
            "sub": "u-123",
            "preferred_username": "alice",
            "groups": groups,
            "nonce": nonce,
            "exp": int(time.time()) + 300,
        },
        _RSA_KEY,
        algorithm="RS256",
        headers={"kid": "test-key-1"},
    )


_TEST_TOKEN_SET = {"id_token": _make_id_token(["ink-admin", "phys"], None)}


@pytest.fixture()
def oidc_app(tmp_path, monkeypatch):
    monkeypatch.setenv("DB_PATH", str(tmp_path / "oidc_api_test.db"))
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "oidc")
    monkeypatch.setenv("JOBLENS_AUTH_COOKIE_SECURE", "false")
    monkeypatch.setenv("JOBLENS_AUTH_PUBLIC_BASE_URL", "http://testserver")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_ISSUER", "https://sso.example")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_CLIENT_ID", "joblens")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_REDIRECT_URI", "http://testserver/auth/oidc/callback")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_ADMIN_GROUPS", '["ink-admin"]')

    from backend.auth import state as auth_state

    auth_state.session_store._reset()

    monkeypatch.setattr(
        auth_oidc,
        "_fetch_discovery",
        lambda: {
            "authorization_endpoint": "https://sso.example/authorize",
            "token_endpoint": "https://sso.example/token",
            "jwks_uri": "https://sso.example/jwks",
        },
    )
    monkeypatch.setattr(auth_oidc, "_fetch_jwks", lambda: _TEST_JWKS)

    from backend.auth.routes import auth_router

    app = FastAPI()
    app.include_router(auth_router)
    app.include_router(auth_oidc.oidc_router)
    client = TestClient(app)
    yield client
    auth_state.session_store._reset()


def test_oidc_login_redirects_with_pkce(oidc_app):
    resp = oidc_app.get("/auth/oidc/login", params={"next": "/joblens"}, follow_redirects=False)
    assert resp.status_code == 307
    loc = resp.headers["location"]
    assert loc.startswith("https://sso.example/authorize")
    assert "code_challenge_method=S256" in loc
    assert "state=" in loc
    assert "nonce=" in loc


def test_oidc_callback_establishes_session(oidc_app, monkeypatch):
    login = oidc_app.get("/auth/oidc/login", follow_redirects=False)
    state = login.headers["location"].split("state=")[1].split("&")[0]
    monkeypatch.setattr(
        auth_oidc,
        "_exchange_code",
        lambda code, verifier: {"id_token": _make_id_token(["ink-admin", "phys"], None)},
    )
    cb = oidc_app.get(
        "/auth/oidc/callback", params={"code": "c0", "state": state}, follow_redirects=False
    )
    assert cb.status_code == 307  # RedirectResponse 默认 307，与 external_ticket 行为一致
    me = oidc_app.get("/auth/me")
    assert me.status_code == 200
    assert me.json()["username"] == "alice"
    assert me.json()["is_admin"] is True


def test_oidc_callback_non_admin_gets_user_role(oidc_app, monkeypatch):
    login = oidc_app.get("/auth/oidc/login", follow_redirects=False)
    state = login.headers["location"].split("state=")[1].split("&")[0]
    monkeypatch.setattr(
        auth_oidc,
        "_exchange_code",
        lambda code, verifier: {"id_token": _make_id_token(["phys"], None)},
    )
    cb = oidc_app.get(
        "/auth/oidc/callback", params={"code": "c0", "state": state}, follow_redirects=False
    )
    assert cb.status_code == 307  # RedirectResponse 默认 307，与 external_ticket 行为一致
    me = oidc_app.get("/auth/me")
    assert me.json()["username"] == "alice"
    assert me.json()["is_admin"] is False
    assert "joblens:user" in me.json()["permissions"]


def test_oidc_callback_rejects_unknown_state(oidc_app, monkeypatch):
    monkeypatch.setattr(
        auth_oidc, "_exchange_code", lambda code, verifier: _TEST_TOKEN_SET
    )
    cb = oidc_app.get(
        "/auth/oidc/callback",
        params={"code": "c0", "state": "forged-state-0123456789abcdef"},
    )
    assert cb.status_code == 400


def test_oidc_callback_rejects_bad_issuer_token(oidc_app, monkeypatch):
    login = oidc_app.get("/auth/oidc/login", follow_redirects=False)
    state = login.headers["location"].split("state=")[1].split("&")[0]
    bad_token = pyjwt.encode(
        {
            "iss": "https://evil.example",
            "aud": "joblens",
            "sub": "u-123",
            "exp": int(time.time()) + 300,
        },
        _RSA_KEY,
        algorithm="RS256",
        headers={"kid": "test-key-1"},
    )
    monkeypatch.setattr(
        auth_oidc, "_exchange_code", lambda code, verifier: {"id_token": bad_token}
    )
    cb = oidc_app.get("/auth/oidc/callback", params={"code": "c0", "state": state})
    assert cb.status_code == 401


def test_oidc_login_rejects_cross_mode(monkeypatch, oidc_app):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "passwd")
    resp = oidc_app.get("/auth/oidc/login")
    assert resp.status_code == 501
