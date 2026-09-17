from __future__ import annotations

import logging
from collections.abc import Sequence
from typing import Annotated, cast
from urllib.parse import urlencode

import requests
import urllib3
from fastapi import APIRouter, HTTPException, Query, Request, Response
from fastapi.responses import RedirectResponse

# exchange_ticket 直连内网 fastink nginx（IP + HTTPS），证书 hostname 不匹配，
# verify=False 跳过校验；抑制 urllib3 InsecureRequestWarning 噪音日志。
urllib3.disable_warnings(urllib3.exceptions.InsecureRequestWarning)

from .state import (
    CSRF_COOKIE_NAME,
    SESSION_COOKIE_NAME,
    UserIdentity,
    fallback_user,
    get_user_from_request,
    session_store,
)
from ..config import (
    get_auth_cookie_secure,
    get_auth_exchange_url,
    get_auth_launch_url_template,
    get_auth_mode,
    get_auth_public_base_url,
    get_auth_redirect_param_name,
    get_auth_service_name,
    get_auth_service_secret,
    get_auth_session_ttl_seconds,
    get_frontend_public_base_url,
)


logger = logging.getLogger(__name__)
auth_router = APIRouter()


def _string_list(value: object) -> list[str]:
    if isinstance(value, str):
        return [value]
    if isinstance(value, Sequence):
        values: list[str] = []
        for item in value:
            if isinstance(item, str):
                values.append(item)
            elif isinstance(item, (int, float, bool)):
                values.append(str(item))
        return values
    return []


def _frontend_auth_mode() -> str:
    mode = get_auth_mode()
    return "dev" if mode == "disabled" else mode


def _set_cookie(response: Response, name: str, value: str) -> None:
    response.set_cookie(
        key=name,
        value=value,
        max_age=get_auth_session_ttl_seconds(),
        httponly=True,
        secure=get_auth_cookie_secure(),
        samesite="lax",
        path="/",
    )


def _clear_cookie(response: Response, name: str) -> None:
    response.delete_cookie(
        key=name,
        httponly=True,
        secure=get_auth_cookie_secure(),
        samesite="lax",
        path="/",
    )


def _safe_next_path(next_path: str) -> str:
    """校验登录回跳路径，防止开放重定向（CWE-601）。

    只允许同源相对路径：必须以 / 开头，且不能以 // 或 /\\ 开头
    （//evil.com 会被浏览器当作协议相对 URL 跳转到外部站点）。
    """
    if not next_path or not isinstance(next_path, str):
        return "/joblens"
    if not next_path.startswith("/") or next_path.startswith("//") or next_path.startswith("/\\"):
        return "/joblens"
    return next_path


def _extract_user_identity(payload: dict[str, object]) -> UserIdentity:
    data_value = payload.get("data", payload)
    data = cast(dict[str, object], data_value) if isinstance(data_value, dict) else payload
    username_value = data.get("username") or data.get("user_id")
    return UserIdentity.from_mapping(
        {
            "username": str(username_value or ""),
            "permissions": _string_list(data.get("permissions", [])),
            "groups": _string_list(data.get("groups", [])),
            "identity": _string_list(data.get("identity", [])),
        }
    )


def _exchange_ticket(ticket: str) -> UserIdentity:
    exchange_url = get_auth_exchange_url()
    service_secret = get_auth_service_secret()
    if not exchange_url or not service_secret:
        logger.error("Auth exchange config missing: exchange_url=%s has_secret=%s",
                     bool(exchange_url), bool(service_secret))
        raise HTTPException(status_code=500, detail="External auth exchange configuration is missing")

    # 只记录 scheme/host/path，不记录 query（可能含 ticket/secret）
    from urllib.parse import urlparse
    _parsed = urlparse(exchange_url)
    _safe_url = f"{_parsed.scheme}://{_parsed.netloc}{_parsed.path}"

    logger.info("Starting ticket exchange: url=%s", _safe_url)
    try:
        response = requests.post(
            exchange_url,
            json={"ticket": ticket, "service_secret": service_secret},
            headers={"X-FastINK-Service-Secret": service_secret},
            timeout=10,
            verify=False,
        )
        response.raise_for_status()
        payload = cast(dict[str, object], response.json())
    except Exception as exc:
        logger.warning(
            "Ticket exchange failed: error_type=%s url=%s error=%s",
            type(exc).__name__, _safe_url, exc,
            exc_info=True,
        )
        raise HTTPException(status_code=401, detail="Ticket exchange failed") from exc

    status = str(payload.get("status", "S00"))
    if status != "S00":
        logger.warning("Ticket exchange rejected: status=%s", status)
        raise HTTPException(status_code=401, detail=payload.get("msg", "Ticket exchange rejected"))

    user = _extract_user_identity(payload)
    if not user.username:
        logger.warning("Ticket exchange response missing username")
        raise HTTPException(status_code=401, detail="Ticket exchange response missing username")
    logger.info("Ticket exchange succeeded: username=%s", user.username)
    return user


@auth_router.get("/auth/mode")
async def auth_mode() -> dict[str, str]:
    return {"auth_mode": _frontend_auth_mode()}


@auth_router.get("/auth/me")
async def auth_me(request: Request) -> dict[str, object]:
    mode = get_auth_mode()
    if mode in {"disabled", "dev"}:
        user = fallback_user()
        logger.debug("auth_me using fallback: mode=%s username=%s", mode, user.username)
        return user.to_dict()
    user = get_user_from_request(request)
    if not user:
        logger.warning("auth_me failed: no valid session")
        raise HTTPException(status_code=401, detail="No valid session")
    logger.debug("auth_me succeeded: username=%s", user.username)
    return user.to_dict()


@auth_router.get("/auth/csrf")
async def auth_csrf(request: Request, response: Response) -> dict[str, str]:
    mode = get_auth_mode()
    if mode in {"disabled", "dev"}:
        logger.warning("CSRF request rejected: mode=%s does not require CSRF", mode)
        raise HTTPException(status_code=501, detail="CSRF is not required in the current authentication mode")
    session_id = request.cookies.get(SESSION_COOKIE_NAME)
    token = session_store.get_csrf_token(session_id)
    if not token:
        logger.warning("CSRF request failed: no valid session")
        raise HTTPException(status_code=401, detail="No valid session")
    _set_cookie(response, CSRF_COOKIE_NAME, token)
    logger.debug("CSRF token issued")
    return {"csrf_token": token}


@auth_router.post("/auth/logout")
async def auth_logout(request: Request, response: Response) -> dict[str, str]:
    session_id = request.cookies.get(SESSION_COOKIE_NAME)
    logger.info("Logout requested")
    session_store.delete_session(session_id)
    _clear_cookie(response, SESSION_COOKIE_NAME)
    _clear_cookie(response, CSRF_COOKIE_NAME)
    logger.info("Logout completed")
    return {"status": "logged_out"}


@auth_router.get("/auth/external/start")
async def auth_external_start(next: Annotated[str, Query()] = "/joblens"):
    mode = get_auth_mode()
    if mode in {"disabled", "dev"}:
        logger.warning("External auth start rejected: mode=%s does not support external login", mode)
        raise HTTPException(status_code=501, detail="External login is not supported in the current authentication mode")
    launch_template = get_auth_launch_url_template()
    if not launch_template:
        logger.error("External auth start failed: launch_template missing")
        raise HTTPException(status_code=500, detail="External auth launch configuration is missing")

    state = session_store.create_login_state(_safe_next_path(next))
    callback_url = f"{get_auth_public_base_url()}/auth/external/callback"
    launch_url = launch_template.format(service_name=get_auth_service_name())
    separator = "&" if "?" in launch_url else "?"
    query = urlencode({"state": state, get_auth_redirect_param_name(): callback_url})
    logger.info("External auth started: callback=%s", callback_url)
    return RedirectResponse(f"{launch_url}{separator}{query}")


@auth_router.get("/auth/external/callback")
async def auth_external_callback(
    ticket: Annotated[str, Query()],
    state: Annotated[str, Query()],
):
    mode = get_auth_mode()
    if mode in {"disabled", "dev"}:
        logger.warning("External auth callback rejected: mode=%s does not support external callback", mode)
        raise HTTPException(status_code=501, detail="External callback is not supported in the current authentication mode")
    next_path = session_store.consume_login_state(state)
    if not next_path:
        logger.warning("External auth callback failed: invalid or expired state")
        raise HTTPException(status_code=400, detail="Invalid or expired state")

    logger.info("External auth callback: exchanging ticket")
    user = _exchange_ticket(ticket)
    session_id, csrf_token = session_store.create_session(user)
    logger.info("External auth callback succeeded: username=%s", user.username)
    frontend_public_base_url = get_frontend_public_base_url()
    redirect_target = f"{frontend_public_base_url}{next_path}" if frontend_public_base_url else next_path
    response = RedirectResponse(redirect_target)
    _set_cookie(response, SESSION_COOKIE_NAME, session_id)
    _set_cookie(response, CSRF_COOKIE_NAME, csrf_token)
    response.headers["Referrer-Policy"] = "no-referrer"
    response.headers["Cache-Control"] = "no-store"
    response.headers["Pragma"] = "no-cache"
    return response
