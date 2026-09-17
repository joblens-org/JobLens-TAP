"""passwd 模式：管理员账号 + 分发密码（access code）凭证存储与校验。

设计要点：
  - 密码只存 scrypt 哈希（hashlib 标准库），格式 scrypt$N$r$p$salt_b64$hash_b64
  - access code 形如 jl_<token_urlsafe(18)>，可重复使用直至过期或吊销
  - 与 joblens_sessions 同库（get_db_path），WAL + BEGIN IMMEDIATE 跨 worker 一致
  - 防爆破：auth_login_throttle 按 key 计数，连续失败锁定
"""
from __future__ import annotations

import base64
import hashlib
import json
import logging
import os
import secrets
import sqlite3
import threading
from datetime import datetime, timedelta, timezone
from typing import Optional

from fastapi import APIRouter, HTTPException, Request
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field

from . import state as auth_state
from .routes import _set_cookie
from ..config import (
    get_admin_password,
    get_auth_mode,
    get_auth_public_base_url,
    get_db_path,
)

logger = logging.getLogger(__name__)

_SCRYPT_N = 2 ** 14
_SCRYPT_R = 8
_SCRYPT_P = 1
_DKLEN = 32

ADMIN_USERNAME = "admin"
DEFAULT_ADMIN_PERMISSIONS = ["joblens:admin", "joblens:user", "joblens:read"]


def hash_password(password: str) -> str:
    salt = secrets.token_bytes(16)
    digest = hashlib.scrypt(
        password.encode("utf-8"),
        salt=salt,
        n=_SCRYPT_N,
        r=_SCRYPT_R,
        p=_SCRYPT_P,
        dklen=_DKLEN,
    )
    return "scrypt${}${}${}${}${}".format(
        _SCRYPT_N,
        _SCRYPT_R,
        _SCRYPT_P,
        base64.b64encode(salt).decode(),
        base64.b64encode(digest).decode(),
    )


def verify_password(password: str, stored: str) -> bool:
    try:
        scheme, n, r, p, salt_b64, hash_b64 = stored.split("$")
        if scheme != "scrypt":
            return False
        expected = base64.b64decode(hash_b64)
        digest = hashlib.scrypt(
            password.encode("utf-8"),
            salt=base64.b64decode(salt_b64),
            n=int(n),
            r=int(r),
            p=int(p),
            dklen=len(expected),
        )
        return secrets.compare_digest(digest, expected)
    except (ValueError, TypeError):
        return False


class PasswdStore:
    """auth_users / auth_access_codes / auth_login_throttle 三表存储。"""

    _MAX_FAILS = 5
    _LOCK_SECONDS = 900

    def __init__(self) -> None:
        self._local = threading.local()
        self._init_lock = threading.Lock()

    def _get_connection(self) -> sqlite3.Connection:
        if not hasattr(self._local, "conn"):
            with self._init_lock:
                if not hasattr(self._local, "conn"):
                    path = get_db_path()
                    parent = os.path.dirname(path)
                    if parent:
                        os.makedirs(parent, exist_ok=True)
                    conn = sqlite3.connect(
                        path,
                        check_same_thread=False,
                        timeout=10.0,
                        isolation_level=None,
                    )
                    conn.row_factory = sqlite3.Row
                    conn.execute("PRAGMA journal_mode=WAL")
                    conn.execute("PRAGMA synchronous=NORMAL")
                    self._init_schema(conn)
                    self._local.conn = conn
                    logger.info("PasswdStore initialized: db_path=%s", path)
        return self._local.conn

    def _init_schema(self, conn: sqlite3.Connection) -> None:
        conn.execute(
            """
            CREATE TABLE IF NOT EXISTS auth_users (
                username      TEXT PRIMARY KEY,
                password_hash TEXT NOT NULL,
                permissions   TEXT NOT NULL,
                created_at    REAL NOT NULL,
                updated_at    REAL NOT NULL
            )
            """
        )
        conn.execute(
            """
            CREATE TABLE IF NOT EXISTS auth_access_codes (
                id              INTEGER PRIMARY KEY AUTOINCREMENT,
                code_hash       TEXT NOT NULL UNIQUE,
                label           TEXT NOT NULL DEFAULT '',
                permissions     TEXT NOT NULL,
                linked_username TEXT,
                created_by      TEXT NOT NULL,
                created_at      REAL NOT NULL,
                expires_at      REAL,
                revoked         INTEGER NOT NULL DEFAULT 0
            )
            """
        )
        conn.execute(
            """
            CREATE TABLE IF NOT EXISTS auth_login_throttle (
                key          TEXT PRIMARY KEY,
                fails        INTEGER NOT NULL DEFAULT 0,
                locked_until REAL
            )
            """
        )

    def _reset(self) -> None:
        """重置内部状态（测试用）。"""
        if hasattr(self._local, "conn"):
            try:
                self._local.conn.close()
            except Exception:
                pass
            del self._local.conn

    # ------------------------------------------------------------------
    # admin 种子
    # ------------------------------------------------------------------

    def seed_admin_if_empty(self) -> None:
        conn = self._get_connection()
        row = conn.execute(
            "SELECT 1 FROM auth_users WHERE username = ?", (ADMIN_USERNAME,)
        ).fetchone()
        if row is not None:
            return
        password = get_admin_password()
        generated = False
        if not password:
            password = secrets.token_urlsafe(15)
            generated = True
        now = datetime.now(timezone.utc).timestamp()
        conn.execute("BEGIN IMMEDIATE")
        try:
            conn.execute(
                "INSERT INTO auth_users "
                "(username, password_hash, permissions, created_at, updated_at) "
                "VALUES (?, ?, ?, ?, ?)",
                (
                    ADMIN_USERNAME,
                    hash_password(password),
                    json.dumps(DEFAULT_ADMIN_PERMISSIONS),
                    now,
                    now,
                ),
            )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            logger.error("seed_admin failed", exc_info=True)
            raise
        if generated:
            # 一次性打印：不落库、不再显示，运维必须立即登录修改
            logger.error(
                "【一次性】joblens 管理员初始密码: %s （请立即登录并修改；此密码不再显示）",
                password,
            )
        else:
            logger.info("admin 用户已按 JOBLENS_ADMIN_PASSWORD 初始化")

    # ------------------------------------------------------------------
    # 用户校验
    # ------------------------------------------------------------------

    def authenticate_user(self, username: str, password: str) -> dict | None:
        conn = self._get_connection()
        row = conn.execute(
            "SELECT * FROM auth_users WHERE username = ?", (username,)
        ).fetchone()
        if row is None or not verify_password(password, row["password_hash"]):
            return None
        return {
            "username": row["username"],
            "permissions": json.loads(row["permissions"]),
            "groups": [],
            "identity": ["admin"] if row["username"] == ADMIN_USERNAME else ["user"],
        }

    def update_admin_password(self, current: str, new: str) -> bool:
        conn = self._get_connection()
        row = conn.execute(
            "SELECT password_hash FROM auth_users WHERE username = ?",
            (ADMIN_USERNAME,),
        ).fetchone()
        if row is None or not verify_password(current, row["password_hash"]):
            return False
        now = datetime.now(timezone.utc).timestamp()
        conn.execute(
            "UPDATE auth_users SET password_hash = ?, updated_at = ? WHERE username = ?",
            (hash_password(new), now, ADMIN_USERNAME),
        )
        return True

    # ------------------------------------------------------------------
    # access code
    # ------------------------------------------------------------------

    def create_access_code(
        self,
        label: str,
        permissions: list[str],
        linked_username: str | None,
        created_by: str,
        ttl_hours: float | None,
    ) -> str:
        code = "jl_" + secrets.token_urlsafe(18)
        now = datetime.now(timezone.utc)
        expires_at = (
            (now + timedelta(hours=ttl_hours)).timestamp() if ttl_hours else None
        )
        conn = self._get_connection()
        conn.execute("BEGIN IMMEDIATE")
        try:
            conn.execute(
                "INSERT INTO auth_access_codes "
                "(code_hash, label, permissions, linked_username, created_by, "
                "created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
                (
                    hash_password(code),
                    label or "",
                    json.dumps(permissions),
                    linked_username,
                    created_by,
                    now.timestamp(),
                    expires_at,
                ),
            )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            logger.error("create_access_code failed: label=%s", label, exc_info=True)
            raise
        return code

    def authenticate_access_code(self, code: str) -> dict | None:
        conn = self._get_connection()
        now = datetime.now(timezone.utc).timestamp()
        rows = conn.execute(
            "SELECT * FROM auth_access_codes WHERE revoked = 0 AND "
            "(expires_at IS NULL OR expires_at > ?)",
            (now,),
        ).fetchall()
        for row in rows:
            if verify_password(code, row["code_hash"]):
                return {
                    "username": row["linked_username"] or row["label"] or f"code-{row['id']}",
                    "permissions": json.loads(row["permissions"]),
                    "groups": [],
                    "identity": ["user"],
                }
        return None

    def list_access_codes(self) -> list[dict]:
        conn = self._get_connection()
        rows = conn.execute(
            "SELECT id, label, permissions, linked_username, created_by, "
            "created_at, expires_at, revoked FROM auth_access_codes ORDER BY id DESC"
        ).fetchall()
        result = []
        for row in rows:
            item = dict(row)
            item["permissions"] = json.loads(item["permissions"])
            result.append(item)
        return result

    def revoke_access_code(self, code_id: int) -> bool:
        conn = self._get_connection()
        cur = conn.execute(
            "UPDATE auth_access_codes SET revoked = 1 WHERE id = ? AND revoked = 0",
            (code_id,),
        )
        return cur.rowcount > 0

    # ------------------------------------------------------------------
    # 防爆破
    # ------------------------------------------------------------------

    def check_throttle(self, key: str) -> bool:
        conn = self._get_connection()
        row = conn.execute(
            "SELECT locked_until FROM auth_login_throttle WHERE key = ?", (key,)
        ).fetchone()
        return bool(
            row
            and row["locked_until"]
            and row["locked_until"] > datetime.now(timezone.utc).timestamp()
        )

    def record_failure(self, key: str) -> None:
        conn = self._get_connection()
        conn.execute("BEGIN IMMEDIATE")
        try:
            row = conn.execute(
                "SELECT fails FROM auth_login_throttle WHERE key = ?", (key,)
            ).fetchone()
            fails = (row["fails"] + 1) if row else 1
            locked_until = (
                (
                    datetime.now(timezone.utc)
                    + timedelta(seconds=self._LOCK_SECONDS)
                ).timestamp()
                if fails >= self._MAX_FAILS
                else None
            )
            conn.execute(
                "INSERT INTO auth_login_throttle (key, fails, locked_until) "
                "VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET "
                "fails = excluded.fails, locked_until = excluded.locked_until",
                (key, fails, locked_until),
            )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            logger.error("record_failure failed: key=%s", key, exc_info=True)
            raise

    def record_success(self, key: str) -> None:
        conn = self._get_connection()
        conn.execute("DELETE FROM auth_login_throttle WHERE key = ?", (key,))


passwd_store = PasswdStore()

# ==================================================================
# HTTP 端点（passwd 模式）
# ==================================================================

passwd_router = APIRouter()

_VALID_CODE_PERMISSIONS = {"joblens:user", "joblens:read"}
_MAX_ACTIVE_CODES = 50


class LoginRequest(BaseModel):
    username: str = Field(default="", max_length=64)
    password: str = Field(min_length=1, max_length=256)


class AccessCodeCreate(BaseModel):
    # pydantic 字段注解在 Python 3.9 的 CI runner 上即时求值，PEP 604 联合
    # （str | None）需 3.10+，故此处必须用 Optional[]
    label: str = Field(default="", max_length=64)
    permissions: list[str] = Field(default_factory=lambda: ["joblens:read"])
    linked_username: Optional[str] = Field(default=None, max_length=64)
    ttl_hours: Optional[float] = Field(default=None, gt=0, le=24 * 365)


class PasswordChange(BaseModel):
    current_password: str = Field(min_length=1, max_length=256)
    new_password: str = Field(min_length=10, max_length=256)


def _check_origin(request: Request) -> None:
    # 登录前无 session，无法用 session CSRF；用 Origin 头防跨站提交
    origin = request.headers.get("origin", "")
    if not origin:
        return
    expected = get_auth_public_base_url().rstrip("/").split("/auth")[0].rstrip("/")
    if origin != expected:
        logger.warning("cross-origin login rejected: origin=%s", origin)
        raise HTTPException(status_code=403, detail="cross-origin login rejected")


def _require_admin(request: Request) -> None:
    user = auth_state.get_user_from_request(request)
    if not user or not user.is_admin:
        raise HTTPException(status_code=403, detail="Admin privileges required")


def _require_admin_csrf(request: Request) -> None:
    # CSRF 只用于状态改变操作（POST/PUT）；GET 无副作用仅验 admin
    _require_admin(request)
    session_id = request.cookies.get(auth_state.SESSION_COOKIE_NAME)
    provided = request.headers.get("x-csrf-token", "")
    if not auth_state.session_store.validate_csrf(session_id, provided):
        raise HTTPException(status_code=403, detail="CSRF validation failed")


@passwd_router.post("/auth/passwd/login")
async def passwd_login(body: LoginRequest, request: Request):
    if get_auth_mode() != "passwd":
        raise HTTPException(status_code=501, detail="Password login is not supported in the current authentication mode")
    _check_origin(request)
    client_host = request.client.host if request.client else "?"
    throttle_key = f"{(body.username or 'code')[:64]}:{client_host}"
    if passwd_store.check_throttle(throttle_key):
        raise HTTPException(status_code=429, detail="Too many attempts. Please try again in 15 minutes.")

    identity: dict | None = None
    if body.username == ADMIN_USERNAME:
        identity = passwd_store.authenticate_user(ADMIN_USERNAME, body.password)
    if identity is None:
        identity = passwd_store.authenticate_access_code(body.password)
    if identity is None:
        passwd_store.record_failure(throttle_key)
        raise HTTPException(status_code=401, detail="Invalid username or password")

    passwd_store.record_success(throttle_key)
    user = auth_state.UserIdentity.from_mapping(identity)
    session_id, csrf_token = auth_state.session_store.create_session(user)
    resp = JSONResponse({"status": "ok", "user": user.to_dict()})
    _set_cookie(resp, auth_state.SESSION_COOKIE_NAME, session_id)
    _set_cookie(resp, auth_state.CSRF_COOKIE_NAME, csrf_token)
    return resp


@passwd_router.post("/auth/admin/access-codes")
async def create_access_code(body: AccessCodeCreate, request: Request):
    _require_admin_csrf(request)
    invalid = [p for p in body.permissions if p not in _VALID_CODE_PERMISSIONS]
    if invalid:
        raise HTTPException(status_code=400, detail=f"Invalid permissions: {invalid}")
    active = [c for c in passwd_store.list_access_codes() if not c["revoked"]]
    if len(active) >= _MAX_ACTIVE_CODES:
        raise HTTPException(
            status_code=409, detail=f"Active access code limit reached ({_MAX_ACTIVE_CODES}). Please revoke one first."
        )
    admin = auth_state.get_user_from_request(request)
    code = passwd_store.create_access_code(
        label=body.label,
        permissions=body.permissions,
        linked_username=body.linked_username,
        created_by=admin.username if admin else "?",
        ttl_hours=body.ttl_hours,
    )
    logger.info(
        "access code created: label=%s linked=%s by=%s",
        body.label, body.linked_username, admin.username if admin else "?",
    )
    return {"code": code, "label": body.label, "note": "The plaintext password is returned only once. Please distribute and save it now."}


@passwd_router.get("/auth/admin/access-codes")
async def list_access_codes(request: Request):
    _require_admin(request)
    return {"codes": passwd_store.list_access_codes()}


@passwd_router.post("/auth/admin/access-codes/{code_id}/revoke")
async def revoke_access_code(code_id: int, request: Request):
    _require_admin_csrf(request)
    if not passwd_store.revoke_access_code(code_id):
        raise HTTPException(status_code=404, detail="Access code does not exist or has been revoked")
    return {"status": "revoked"}


@passwd_router.put("/auth/admin/password")
async def change_admin_password(body: PasswordChange, request: Request):
    _require_admin_csrf(request)
    if not passwd_store.update_admin_password(body.current_password, body.new_password):
        raise HTTPException(status_code=401, detail="Current password is incorrect")
    session_id = request.cookies.get(auth_state.SESSION_COOKIE_NAME)
    auth_state.session_store.delete_session(session_id)
    return {"status": "changed", "note": "Password changed. Please sign in again."}
