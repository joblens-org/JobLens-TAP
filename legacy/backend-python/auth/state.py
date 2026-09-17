from __future__ import annotations

import json
import logging
import os
import secrets
import sqlite3
import threading
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from typing import TypedDict

from fastapi import Request

from ..config import get_auth_mode, get_auth_session_ttl_seconds, get_db_path


logger = logging.getLogger(__name__)


SESSION_COOKIE_NAME = "__Host-joblens_session"
CSRF_COOKIE_NAME = "__Host-joblens_csrf"
ADMIN_PERMISSION = "joblens:admin"


class SessionRecord(TypedDict):
    user: dict[str, object]
    csrf_token: str
    expires_at: datetime


class LoginStateRecord(TypedDict):
    next: str
    expires_at: datetime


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


@dataclass
class UserIdentity:
    username: str
    permissions: list[str]
    groups: list[str]
    identity: list[str]
    is_admin: bool

    @classmethod
    def from_mapping(cls, data: Mapping[str, object]) -> "UserIdentity":
        permissions = _string_list(data.get("permissions", []))
        groups = _string_list(data.get("groups", []))
        identity = _string_list(data.get("identity", []))
        username = data.get("username", "")
        is_admin_value = data.get("is_admin", False)
        return cls(
            username=str(username),
            permissions=permissions,
            groups=groups,
            identity=identity,
            is_admin=ADMIN_PERMISSION in permissions or bool(is_admin_value),
        )

    def to_dict(self) -> dict[str, object]:
        return {
            "username": self.username,
            "permissions": self.permissions,
            "groups": self.groups,
            "identity": self.identity,
            "is_admin": self.is_admin,
        }


def _dev_user() -> UserIdentity:
    return UserIdentity(
        username="dev-user",
        permissions=[ADMIN_PERMISSION, "joblens:read", "joblens:user"],
        groups=["dev-group"],
        identity=["admin", "user"],
        is_admin=True,
    )


def _disabled_user() -> UserIdentity:
    return UserIdentity(
        username="anonymous",
        permissions=["joblens:read", "joblens:user"],
        groups=[],
        identity=["anonymous"],
        is_admin=False,
    )


def fallback_user() -> UserIdentity:
    return _dev_user() if get_auth_mode() == "dev" else _disabled_user()


class SqliteSessionStore:
    """SQLite 后端的 session / login_state 存储。

    多 worker / 多进程安全：WAL 模式 + busy_timeout + 文件锁。
    复用 db.monitor_db 的 DB_PATH（同库不同表）。
    接口与原 MemorySessionStore 完全一致。
    """

    def __init__(self, db_path: str | None = None) -> None:
        self._db_path_arg = db_path
        self._local = threading.local()
        self._init_lock = threading.Lock()

    def _get_connection(self) -> sqlite3.Connection:
        if not hasattr(self._local, "conn"):
            with self._init_lock:
                if not hasattr(self._local, "conn"):
                    path = self._resolve_db_path()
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
                    conn.execute("PRAGMA cache_size=-2000")
                    self._init_schema(conn)
                    self._local.conn = conn
                    logger.info("SessionStore initialized: db_path=%s", path)
        return self._local.conn

    def _resolve_db_path(self) -> str:
        if self._db_path_arg:
            return self._db_path_arg
        env_path = os.environ.get("SQLITE_DB_PATH", "").strip()
        if env_path:
            return env_path
        return get_db_path()

    def _init_schema(self, conn: sqlite3.Connection) -> None:
        conn.execute(
            """
            CREATE TABLE IF NOT EXISTS joblens_sessions (
                session_id   TEXT PRIMARY KEY,
                user_json    TEXT NOT NULL,
                csrf_token   TEXT NOT NULL,
                expires_at   REAL NOT NULL
            )
            """
        )
        conn.execute(
            "CREATE INDEX IF NOT EXISTS idx_sessions_expires "
            "ON joblens_sessions(expires_at)"
        )
        conn.execute(
            """
            CREATE TABLE IF NOT EXISTS joblens_login_states (
                state        TEXT PRIMARY KEY,
                next_path    TEXT NOT NULL,
                expires_at   REAL NOT NULL
            )
            """
        )
        conn.execute(
            "CREATE INDEX IF NOT EXISTS idx_login_states_expires "
            "ON joblens_login_states(expires_at)"
        )
        conn.execute(
            """
            CREATE TABLE IF NOT EXISTS joblens_oidc_states (
                state         TEXT PRIMARY KEY,
                code_verifier TEXT NOT NULL,
                nonce         TEXT NOT NULL,
                next_path     TEXT NOT NULL,
                expires_at    REAL NOT NULL
            )
            """
        )
        conn.execute(
            "CREATE INDEX IF NOT EXISTS idx_oidc_states_expires "
            "ON joblens_oidc_states(expires_at)"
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
    # OIDC 登录态（authorization code + PKCE 的 state / verifier / nonce）
    # ------------------------------------------------------------------

    _OIDC_STATE_TTL_SECONDS = 300

    def create_oidc_state(self, next_path: str) -> tuple[str, str, str]:
        state = secrets.token_urlsafe(32)
        code_verifier = secrets.token_urlsafe(48)
        nonce = secrets.token_urlsafe(24)
        now = datetime.now(timezone.utc)
        expires_at = now + timedelta(seconds=self._OIDC_STATE_TTL_SECONDS)
        conn = self._get_connection()
        conn.execute("BEGIN IMMEDIATE")
        try:
            conn.execute(
                "DELETE FROM joblens_oidc_states WHERE expires_at <= ?",
                (now.timestamp(),),
            )
            conn.execute(
                "INSERT INTO joblens_oidc_states "
                "(state, code_verifier, nonce, next_path, expires_at) "
                "VALUES (?, ?, ?, ?, ?)",
                (state, code_verifier, nonce, next_path, expires_at.timestamp()),
            )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            logger.error("create_oidc_state failed", exc_info=True)
            raise
        return state, code_verifier, nonce

    def consume_oidc_state(self, state: str) -> dict[str, str] | None:
        now = datetime.now(timezone.utc)
        conn = self._get_connection()
        conn.execute("BEGIN IMMEDIATE")
        try:
            row = conn.execute(
                "SELECT * FROM joblens_oidc_states WHERE state = ?", (state,)
            ).fetchone()
            if row is not None:
                # 匹配即删除（一次性消费，与 login_state 的 pop 语义一致）
                conn.execute(
                    "DELETE FROM joblens_oidc_states WHERE state = ?", (state,)
                )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            logger.error("consume_oidc_state failed", exc_info=True)
            raise
        if row is None or row["expires_at"] <= now.timestamp():
            return None
        return {
            "code_verifier": row["code_verifier"],
            "nonce": row["nonce"],
            "next_path": row["next_path"],
        }

    def create_session(self, user: UserIdentity) -> tuple[str, str]:
        session_id = secrets.token_urlsafe(32)
        csrf_token = secrets.token_urlsafe(32)
        now = datetime.now(timezone.utc)
        expires_at = now + timedelta(seconds=get_auth_session_ttl_seconds())
        conn = self._get_connection()
        conn.execute("BEGIN")
        try:
            conn.execute(
                "DELETE FROM joblens_sessions WHERE expires_at <= ?",
                (now.timestamp(),),
            )
            conn.execute(
                "INSERT INTO joblens_sessions "
                "(session_id, user_json, csrf_token, expires_at) "
                "VALUES (?, ?, ?, ?)",
                (
                    session_id,
                    json.dumps(user.to_dict(), ensure_ascii=False),
                    csrf_token,
                    expires_at.timestamp(),
                ),
            )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            raise
        logger.info("Session created: username=%s", user.username)
        return session_id, csrf_token

    def get_user(self, session_id: str | None) -> UserIdentity | None:
        if not session_id:
            return None
        now = datetime.now(timezone.utc)
        conn = self._get_connection()
        row = conn.execute(
            "SELECT * FROM joblens_sessions WHERE session_id = ?",
            (session_id,),
        ).fetchone()
        if row is None:
            logger.debug("Session lookup failed: no record found")
            return None
        expires_at = datetime.fromtimestamp(row["expires_at"], tz=timezone.utc)
        if expires_at <= now:
            conn.execute(
                "DELETE FROM joblens_sessions WHERE session_id = ?",
                (session_id,),
            )
            logger.info("Session expired and removed")
            return None
        user = UserIdentity.from_mapping(json.loads(row["user_json"]))
        logger.debug("Session lookup succeeded: username=%s", user.username)
        return user

    def get_csrf_token(self, session_id: str | None) -> str | None:
        if not session_id:
            return None
        new_token = secrets.token_urlsafe(32)
        now = datetime.now(timezone.utc)
        conn = self._get_connection()
        # 一条 UPDATE 完成验证 + 刷新（WHERE expires_at > now 保证 session 有效）
        cur = conn.execute(
            "UPDATE joblens_sessions SET csrf_token = ? "
            "WHERE session_id = ? AND expires_at > ?",
            (new_token, session_id, now.timestamp()),
        )
        if cur.rowcount == 0:
            conn.execute(
                "DELETE FROM joblens_sessions WHERE expires_at <= ?",
                (now.timestamp(),),
            )
            logger.debug("CSRF token request failed: invalid session")
            return None
        logger.debug("CSRF token refreshed for session")
        return new_token

    def validate_csrf(self, session_id: str | None, token: str | None) -> bool:
        if not session_id or not token:
            logger.warning("CSRF validation failed: missing session or token")
            return False
        now = datetime.now(timezone.utc)
        conn = self._get_connection()
        row = conn.execute(
            "SELECT csrf_token FROM joblens_sessions "
            "WHERE session_id = ? AND expires_at > ?",
            (session_id, now.timestamp()),
        ).fetchone()
        if row is None:
            logger.warning("CSRF validation failed: invalid session")
            return False
        expected = row["csrf_token"]
        valid = secrets.compare_digest(expected, token)
        if valid:
            logger.debug("CSRF validation succeeded")
        else:
            logger.warning("CSRF validation failed: token mismatch")
        return valid

    def delete_session(self, session_id: str | None) -> None:
        if not session_id:
            return
        conn = self._get_connection()
        cur = conn.execute(
            "DELETE FROM joblens_sessions WHERE session_id = ?",
            (session_id,),
        )
        if cur.rowcount > 0:
            logger.info("Session deleted")

    def create_login_state(self, next_path: str) -> str:
        state = secrets.token_urlsafe(32)
        now = datetime.now(timezone.utc)
        expires_at = now + timedelta(minutes=5)
        conn = self._get_connection()
        conn.execute("BEGIN")
        try:
            conn.execute(
                "DELETE FROM joblens_login_states WHERE expires_at <= ?",
                (now.timestamp(),),
            )
            conn.execute(
                "INSERT INTO joblens_login_states (state, next_path, expires_at) "
                "VALUES (?, ?, ?)",
                (state, next_path, expires_at.timestamp()),
            )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            raise
        logger.debug("Login state created")
        return state

    def consume_login_state(self, state: str | None) -> str | None:
        if not state:
            return None
        now = datetime.now(timezone.utc)
        conn = self._get_connection()
        # BEGIN IMMEDIATE 拿写锁，保证「读+删」原子（一次性消费）
        conn.execute("BEGIN IMMEDIATE")
        try:
            row = conn.execute(
                "SELECT * FROM joblens_login_states WHERE state = ?",
                (state,),
            ).fetchone()
            if row is not None:
                conn.execute(
                    "DELETE FROM joblens_login_states WHERE state = ?",
                    (state,),
                )
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            raise
        if row is None:
            logger.warning("Login state consumption failed: state not found")
            return None
        expires_at = datetime.fromtimestamp(row["expires_at"], tz=timezone.utc)
        if expires_at <= now:
            logger.warning("Login state consumption failed: state expired")
            return None
        logger.debug("Login state consumed successfully")
        return str(row["next_path"])


session_store = SqliteSessionStore()


def get_user_from_request(request: Request) -> UserIdentity | None:
    mode = get_auth_mode()
    if mode in {"disabled", "dev"}:
        user = fallback_user()
        logger.debug("get_user_from_request using fallback: mode=%s username=%s", mode, user.username)
        return user

    user = session_store.get_user(request.cookies.get(SESSION_COOKIE_NAME))
    if user:
        logger.debug("get_user_from_request from session: username=%s", user.username)
    else:
        logger.debug("get_user_from_request: no valid session")
    return user


def get_username_from_request(request: Request) -> str:
    user = get_user_from_request(request)
    return user.username if user else ""


def get_is_admin_from_request(request: Request) -> bool:
    user = get_user_from_request(request)
    return bool(user and user.is_admin)
