"""
JobLens Backend — FastAPI 独立服务入口（无 FastINK 依赖）。

启动方式：
    python main.py
    或
    uvicorn main:app --host 0.0.0.0 --port 8000
"""
from __future__ import annotations

import json
import logging
import os
import sys
import time
import uuid
from collections.abc import Awaitable, Callable, Mapping, MutableMapping
from contextlib import asynccontextmanager
from http.cookies import SimpleCookie
from typing import Optional, Tuple, cast
from urllib.parse import parse_qsl, urlencode

from fastapi import FastAPI
from fastapi.middleware.cors import CORSMiddleware

from ..clusters import resolver as cluster_resolver
from ..tap.client import tap_health
from ..auth.state import SESSION_COOKIE_NAME, fallback_user, session_store
from ..auth.routes import auth_router
from ..auth.oidc import oidc_router
from ..auth.passwd import passwd_router, passwd_store
from ..config import get_auth_mode, validate_auth_config
from ..api.dashboards import dashboard_router
from ..api.joblens import router as joblens_router
from ..api.collectors import collector_router
from ..api.share import router as share_router
from ..api.relay import router as relay_router
from ..api.agent import router as agent_router

# 日志配置
LOG_LEVEL = os.environ.get("LOG_LEVEL", "INFO").upper()
logging.basicConfig(
    level=getattr(logging, LOG_LEVEL, logging.INFO),
    format="%(asctime)s [%(levelname)s] %(name)s: %(message)s",
    stream=sys.stdout,
)
logger = logging.getLogger("joblens")

ASGIMessage = MutableMapping[str, object]
ASGIReceive = Callable[[], Awaitable[ASGIMessage]]
ASGISend = Callable[[ASGIMessage], Awaitable[None]]
ASGIApp = Callable[[MutableMapping[str, object], ASGIReceive, ASGISend], Awaitable[None]]

SENSITIVE_LOG_KEYS = (
    "authorization",
    "cookie",
    "csrf",
    "jwt",
    "password",
    "secret",
    "session",
    "ticket",
    "token",
)


def _header_value(headers: list[tuple[bytes, bytes]], name: bytes) -> str:
    for key, value in headers:
        if key.lower() == name:
            return value.decode("latin-1", errors="replace")
    return ""


def _redact_value(key: str, value: str) -> str:
    if any(sensitive in key.lower() for sensitive in SENSITIVE_LOG_KEYS):
        return "[REDACTED]"
    if len(value) > 256:
        return value[:256] + "..."
    return value


def _safe_query(query_string: bytes) -> str:
    if not query_string:
        return ""
    pairs = parse_qsl(query_string.decode("utf-8", errors="replace"), keep_blank_values=True)
    return urlencode([(key, _redact_value(key, value)) for key, value in pairs], doseq=True)


def _safe_response_meta(body: bytes, content_type: str) -> Tuple[Optional[str], Optional[str]]:
    if "application/json" not in content_type.lower() or len(body) > 65536:
        return None, None
    try:
        parsed = cast(object, json.loads(body.decode("utf-8")))
    except Exception:
        return None, None
    if not isinstance(parsed, dict):
        return None, None
    payload = cast(Mapping[str, object], parsed)
    status = payload.get("status")
    msg = payload.get("msg") or payload.get("detail")
    safe_status = str(status) if status is not None else None
    safe_msg = _redact_value("msg", str(msg)) if msg is not None else None
    return safe_status, safe_msg


def _request_user_state(headers: list[tuple[bytes, bytes]]) -> tuple[str, str, str]:
    mode = get_auth_mode()
    if mode in {"disabled", "dev"}:
        user = fallback_user()
        return mode, user.username, "fallback"

    cookie_header = _header_value(headers, b"cookie")
    if not cookie_header:
        return mode, "", "missing_session"

    cookies = SimpleCookie()
    try:
        cookies.load(cookie_header)
    except Exception:
        return mode, "", "invalid_cookie"

    morsel = cookies.get(SESSION_COOKIE_NAME)
    session_id = morsel.value if morsel else ""
    user = session_store.get_user(session_id)
    if user:
        return mode, user.username, "session"
    return mode, "", "invalid_session"


_TOKEN_PATH_PREFIXES = ("/api/v2/share/", "/api/v2/agent/")


def _redact_token_path(path: str) -> str:
    """对 token 位于 URL 路径的端点做日志脱敏（token 段替换为 ***）。

    仅影响日志输出，不改变实际路由（scope["path"] 本身不被修改）。
    """
    for prefix in _TOKEN_PATH_PREFIXES:
        if path.startswith(prefix):
            remainder = path[len(prefix):]
            if not remainder:
                return path
            segments = remainder.split("/")
            segments[0] = "***"
            return prefix + "/".join(segments)
    return path


class RequestLoggingMiddleware:
    app: ASGIApp

    def __init__(self, app: ASGIApp) -> None:
        self.app = app

    async def __call__(self, scope: MutableMapping[str, object], receive: ASGIReceive, send: ASGISend) -> None:
        if scope.get("type") != "http":
            await self.app(scope, receive, send)
            return

        start_time = time.perf_counter()
        method = str(scope.get("method", ""))
        path = _redact_token_path(str(scope.get("path", "")))
        raw_headers = scope.get("headers", [])
        headers = cast(list[tuple[bytes, bytes]], raw_headers)
        request_id = _header_value(headers, b"x-request-id") or uuid.uuid4().hex
        client = scope.get("client") or ("", "")
        client_tuple = cast(tuple[object, ...], client)
        client_host = str(client_tuple[0]) if client_tuple else ""
        client_port = str(client_tuple[1]) if len(client_tuple) > 1 else ""
        query_string = scope.get("query_string", b"")
        query = _safe_query(query_string if isinstance(query_string, bytes) else b"")
        user_agent = _redact_value("user_agent", _header_value(headers, b"user-agent"))
        auth_mode, username, auth_state = _request_user_state(headers)
        response_status: Optional[int] = None
        response_headers: list[tuple[bytes, bytes]] = []
        response_body_parts: list[bytes] = []
        response_body_size = 0

        logger.info(
            "request_started request_id=%s method=%s path=%s query=%s client=%s:%s auth_mode=%s auth_state=%s username=%s user_agent=%s",
            request_id,
            method,
            path,
            query,
            client_host,
            client_port,
            auth_mode,
            auth_state,
            username,
            user_agent,
        )

        async def send_wrapper(message: ASGIMessage) -> None:
            nonlocal response_status, response_headers, response_body_size
            if message["type"] == "http.response.start":
                response_status = int(cast(int, message["status"]))
                response_headers = cast(list[tuple[bytes, bytes]], message.get("headers", []))
                message["headers"] = response_headers + [(b"x-request-id", request_id.encode())]
            elif message["type"] == "http.response.body":
                raw_body = message.get("body", b"")
                body = raw_body if isinstance(raw_body, bytes) else b""
                response_body_size += len(body)
                if body and response_body_size <= 65536:
                    response_body_parts.append(body)
            await send(message)

        try:
            await self.app(scope, receive, send_wrapper)
        except Exception:
            duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
            logger.exception(
                "request_failed request_id=%s method=%s path=%s query=%s client=%s:%s auth_mode=%s auth_state=%s username=%s duration_ms=%s",
                request_id,
                method,
                path,
                query,
                client_host,
                client_port,
                auth_mode,
                auth_state,
                username,
                duration_ms,
            )
            raise

        duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
        content_type = _header_value(response_headers, b"content-type")
        app_status, app_msg = _safe_response_meta(b"".join(response_body_parts), content_type)
        log_method = logger.warning if response_status and response_status >= 400 else logger.info
        if app_status and app_status not in {"200", "S00", "PluginStatus.SUCCESS"}:
            log_method = logger.warning
        log_method(
            "request_finished request_id=%s method=%s path=%s query=%s client=%s:%s auth_mode=%s auth_state=%s username=%s status_code=%s app_status=%s app_msg=%s duration_ms=%s response_bytes=%s",
            request_id,
            method,
            path,
            query,
            client_host,
            client_port,
            auth_mode,
            auth_state,
            username,
            response_status,
            app_status,
            app_msg,
            duration_ms,
            response_body_size,
        )


@asynccontextmanager
async def lifespan(_app: FastAPI):
    """
    应用生命周期管理。
    启动时验证认证配置与 TAP 连通性，关闭时清理资源。
    """
    # 启动时：校验认证配置（防止生产环境误用 disabled/dev 导致裸奔或伪造 admin）
    validate_auth_config()
    # passwd 模式：首次启动建 admin 号（env 密码或随机生成一次性打印）
    if get_auth_mode() == "passwd":
        passwd_store.seed_admin_if_empty()
    # 启动时：验证 TAP 连通性
    try:
        tap_resp = tap_health()
        logger.info(f"TAP health check passed: {tap_resp.get('message', 'ok')}")
    except Exception as e:
        logger.warning(f"TAP health check failed at startup: {e}. Service will continue but may be degraded.")

    try:
        cluster_resolver.validate_cluster_mappings()
    except Exception:
        logger.exception("集群映射配置校验失败，后端启动中止")
        raise

    from ..config import get_tap_base_url
    from ..tap.stream_client import stream_lifespan

    async with stream_lifespan(get_tap_base_url()) as stream_client:
        _app.state.tap_stream = stream_client
        yield

    # 关闭时：清理资源
    logger.info("JobLens backend shutting down.")


app = FastAPI(
    title="JobLens Backend",
    description="JobLens — 独立版计算作业监控后端服务",
    version="2.0.0",
    lifespan=lifespan,
)

from ..api.streaming import router as streaming_router

app.include_router(streaming_router, prefix="/api/v2")

# CORS 中间件配置
raw_origins = os.environ.get("CORS_ALLOWED_ORIGINS", "")
ALLOWED_ORIGINS = [origin.strip() for origin in raw_origins.split(",") if origin.strip()]
if "*" in ALLOWED_ORIGINS:
    raise RuntimeError("CORS_ALLOWED_ORIGINS 不能包含 '*'；带凭证请求必须配置明确 Origin")
app.add_middleware(
    CORSMiddleware,
    allow_origins=ALLOWED_ORIGINS,
    allow_credentials=True,
    allow_methods=["*"],
    allow_headers=["*"],
)

app.add_middleware(RequestLoggingMiddleware)

# 挂载 API 路由 — 所有端点位于 /api/v2/joblens/*
app.include_router(auth_router)
app.include_router(oidc_router)
app.include_router(passwd_router)
app.include_router(joblens_router, prefix="/api/v2")
app.include_router(dashboard_router, prefix="/api/v2/joblens")
app.include_router(collector_router, prefix="/api/v2/joblens")
app.include_router(share_router, prefix="/api/v2")
app.include_router(relay_router, prefix="/api/v2")
app.include_router(agent_router, prefix="/api/v2")


# 开发模式直接运行
if __name__ == "__main__":
    import uvicorn

    host = os.environ.get("HOST", "0.0.0.0")
    port = int(os.environ.get("PORT", "8000"))

    logger.info(f"Starting JobLens backend on {host}:{port}")
    uvicorn.run("main:app", host=host, port=port, reload=True)
