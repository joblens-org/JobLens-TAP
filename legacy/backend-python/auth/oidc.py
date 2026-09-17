"""oidc 模式：authorization code + PKCE(S256) 轻量客户端。

对接 fastink 的 OIDC provider（discovery 可发现）。public client 不管理
client_secret，身份信任来自 ID token 的 RS256 验签 + state/nonce 双校验。
"""
from __future__ import annotations

import base64
import hashlib
import logging
import time
from urllib.parse import urlencode

import jwt as pyjwt
import requests
from fastapi import APIRouter, HTTPException, Query
from fastapi.responses import RedirectResponse

# 别名导入：OIDC 流程的局部变量/参数名即 "state"，需避免与模块名遮蔽
from . import state as auth_state
from .routes import _safe_next_path, _set_cookie
from ..config import get_auth_mode, get_auth_oidc_settings

logger = logging.getLogger(__name__)
oidc_router = APIRouter()

_discovery_cache: dict[str, tuple[float, dict]] = {}
_jwks_cache: dict[str, tuple[float, dict]] = {}
_CACHE_TTL = 300


def _fetch_discovery() -> dict:
    settings = get_auth_oidc_settings()
    issuer = str(settings["issuer"])
    now = time.monotonic()
    cached = _discovery_cache.get(issuer)
    if cached and cached[0] > now:
        return cached[1]
    resp = requests.get(
        f"{issuer}/.well-known/openid-configuration",
        timeout=settings["timeout"],
        verify=bool(settings["tls_verify"]),
    )
    resp.raise_for_status()
    doc = resp.json()
    _discovery_cache[issuer] = (now + _CACHE_TTL, doc)
    return doc


def _fetch_jwks() -> dict:
    settings = get_auth_oidc_settings()
    uri = _fetch_discovery()["jwks_uri"]
    now = time.monotonic()
    cached = _jwks_cache.get(uri)
    if cached and cached[0] > now:
        return cached[1]
    resp = requests.get(
        uri, timeout=settings["timeout"], verify=bool(settings["tls_verify"])
    )
    resp.raise_for_status()
    doc = resp.json()
    _jwks_cache[uri] = (now + _CACHE_TTL, doc)
    return doc


def _exchange_code(code: str, code_verifier: str) -> dict:
    settings = get_auth_oidc_settings()
    doc = _fetch_discovery()
    resp = requests.post(
        doc["token_endpoint"],
        data={
            "grant_type": "authorization_code",
            "code": code,
            "redirect_uri": settings["redirect_uri"],
            "client_id": settings["client_id"],
            "code_verifier": code_verifier,
        },
        timeout=settings["timeout"],
        verify=bool(settings["tls_verify"]),
    )
    resp.raise_for_status()
    return resp.json()


def _pick_jwk(id_token: str) -> dict:
    header = pyjwt.get_unverified_header(id_token)
    kid = header.get("kid")
    for jwk in _fetch_jwks().get("keys", []):
        if jwk.get("kid") == kid:
            return jwk
    # 密钥可能刚轮换：强制刷新一次 JWKS 再找
    settings = get_auth_oidc_settings()
    _jwks_cache.pop(_fetch_discovery()["jwks_uri"], None)
    for jwk in _fetch_jwks().get("keys", []):
        if jwk.get("kid") == kid:
            return jwk
        raise HTTPException(status_code=401, detail="Unable to match signing key kid")


def _verify_id_token(id_token: str, nonce: str) -> dict:
    settings = get_auth_oidc_settings()
    try:
        claims = pyjwt.decode(
            id_token,
            key=pyjwt.PyJWK.from_dict(_pick_jwk(id_token)).key,
            algorithms=["RS256"],
            audience=str(settings["client_id"]),
            issuer=str(settings["issuer"]),
            options={"require": ["exp", "iss", "aud", "sub"]},
        )
    except pyjwt.PyJWTError as exc:
        logger.warning("id_token 验签失败: %s", type(exc).__name__)
        raise HTTPException(status_code=401, detail="id_token validation failed") from exc
    if nonce and claims.get("nonce") not in (None, nonce):
        logger.warning("id_token nonce mismatch")
        raise HTTPException(status_code=401, detail="nonce mismatch")
    return claims


def _identity_from_claims(claims: dict) -> auth_state.UserIdentity:
    settings = get_auth_oidc_settings()
    groups = [str(g) for g in claims.get("groups", []) or []]
    admin_groups = {str(g) for g in settings["admin_groups"]}
    is_admin = bool(admin_groups & set(groups))
    permissions = ["joblens:user", "joblens:read"]
    if is_admin:
        permissions.append(auth_state.ADMIN_PERMISSION)
    return auth_state.UserIdentity.from_mapping(
        {
            "username": str(claims.get("preferred_username") or claims.get("sub") or ""),
            "permissions": permissions,
            "groups": groups,
            "identity": ["admin", "user"] if is_admin else ["user"],
        }
    )


@oidc_router.get("/auth/oidc/login")
async def oidc_login(next: str = Query(default="/joblens")):
    if get_auth_mode() != "oidc":
        raise HTTPException(status_code=501, detail="OIDC login is not supported in the current authentication mode")
    settings = get_auth_oidc_settings()
    doc = _fetch_discovery()
    state, code_verifier, nonce = auth_state.session_store.create_oidc_state(
        _safe_next_path(next)
    )
    challenge = (
        base64.urlsafe_b64encode(hashlib.sha256(code_verifier.encode()).digest())
        .rstrip(b"=")
        .decode()
    )
    query = urlencode(
        {
            "response_type": "code",
            "client_id": settings["client_id"],
            "redirect_uri": settings["redirect_uri"],
            "scope": settings["scopes"],
            "state": state,
            "nonce": nonce,
            "code_challenge": challenge,
            "code_challenge_method": "S256",
        }
    )
    return RedirectResponse(f"{doc['authorization_endpoint']}?{query}")


@oidc_router.get("/auth/oidc/callback")
async def oidc_callback(
    code: str = Query(min_length=1), state: str = Query(min_length=16)
):
    if get_auth_mode() != "oidc":
        raise HTTPException(status_code=501, detail="OIDC callback is not supported in the current authentication mode")
    stored = auth_state.session_store.consume_oidc_state(state)
    if not stored:
        raise HTTPException(status_code=400, detail="Invalid or expired state")
    token_set = _exchange_code(code, stored["code_verifier"])
    claims = _verify_id_token(token_set.get("id_token", ""), stored["nonce"])
    user = _identity_from_claims(claims)
    if not user.username:
        raise HTTPException(status_code=401, detail="ID token is missing the username claim")
    session_id, csrf_token = auth_state.session_store.create_session(user)
    response = RedirectResponse(stored["next_path"])
    _set_cookie(response, auth_state.SESSION_COOKIE_NAME, session_id)
    _set_cookie(response, auth_state.CSRF_COOKIE_NAME, csrf_token)
    response.headers["Referrer-Policy"] = "no-referrer"
    response.headers["Cache-Control"] = "no-store"
    return response
