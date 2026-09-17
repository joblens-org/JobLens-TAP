from __future__ import annotations

import json
import os
import sys
from typing import List, Optional, Tuple

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend import config
from backend.db.engine import get_db, reset_db


@pytest.fixture(autouse=True)
def _isolated_db(tmp_path, monkeypatch):
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "share_storage_test.db"))
    reset_db()
    yield
    reset_db()


def _table_columns(table_name: str) -> List[Tuple[str, str, int, Optional[str], int]]:
    db = get_db()
    with db._get_connection() as conn:
        cursor = conn.cursor()
        cursor.execute(f"PRAGMA table_info({table_name})")
        return [(row[1], row[2], row[3], row[4], row[5]) for row in cursor.fetchall()]


def test_share_and_agent_token_tables_exist_with_expected_columns():
    share_columns = _table_columns("share_tokens")
    agent_columns = _table_columns("agent_tokens")

    assert share_columns == [
        ("id", "INTEGER", 0, None, 1),
        ("token", "TEXT", 1, None, 0),
        ("cluster_name", "TEXT", 1, None, 0),
        ("job_id", "TEXT", 1, None, 0),
        ("user_groups", "TEXT", 1, "'[]'", 0),
        ("created_by", "TEXT", 1, "''", 0),
        ("created_at", "TEXT", 1, None, 0),
        ("expires_at", "TEXT", 1, None, 0),
        ("revoked", "INTEGER", 1, "0", 0),
        ("access_count", "INTEGER", 1, "0", 0),
        ("last_accessed_at", "TEXT", 0, None, 0),
    ]
    assert agent_columns == [
        ("username", "TEXT", 0, None, 1),
        ("token", "TEXT", 1, None, 0),
        ("user_groups", "TEXT", 1, "'[]'", 0),
        ("created_at", "TEXT", 1, None, 0),
        ("expires_at", "TEXT", 1, None, 0),
        ("revoked", "INTEGER", 1, "0", 0),
        ("last_used_at", "TEXT", 0, None, 0),
    ]


def test_create_share_token_reuses_active_canonical_match_and_touch_updates_count():
    db = get_db()

    first = db.create_share_token(
        "cluster-a",
        "123.0",
        ["ops", "analysis", "ops"],
        "alice",
        168,
    )
    second = db.create_share_token(
        "cluster-a",
        "123.0",
        ["analysis", "ops"],
        "alice",
        168,
    )

    assert second == first
    assert first["token"]
    assert json.loads(first["user_groups"]) == ["analysis", "ops"]
    assert first["access_count"] == 0
    assert first["last_accessed_at"] is None

    db.touch_share_token(first["token"])
    touched = db.get_share_token_by_token(first["token"])
    assert touched is not None
    assert touched["access_count"] == 1
    assert touched["last_accessed_at"] is not None


def test_create_share_token_inserts_new_row_when_existing_is_revoked_or_expired():
    db = get_db()
    active = db.create_share_token("cluster-a", "123.0", ["ops"], "alice", 168)

    with db._get_connection() as conn:
        conn.execute("UPDATE share_tokens SET revoked = 1 WHERE token = ?", (active["token"],))
        conn.commit()
    after_revoked = db.create_share_token("cluster-a", "123.0", ["ops"], "alice", 168)
    assert after_revoked["token"] != active["token"]

    with db._get_connection() as conn:
        conn.execute("UPDATE share_tokens SET expires_at = ? WHERE token = ?", ("2000-01-01T00:00:00+00:00", after_revoked["token"]))
        conn.commit()
    after_expired = db.create_share_token("cluster-a", "123.0", ["ops"], "alice", 168)
    assert after_expired["token"] != after_revoked["token"]


def test_agent_token_upsert_rotates_single_username_row_and_revoke_marks_row():
    db = get_db()
    first = db.upsert_agent_token("alice", ["ops", "analysis", "ops"], 720)
    second = db.upsert_agent_token("alice", ["analysis"], 720)

    assert second["username"] == "alice"
    assert second["token"] != first["token"]
    assert json.loads(second["user_groups"]) == ["analysis"]

    with db._get_connection() as conn:
        cursor = conn.cursor()
        cursor.execute("SELECT COUNT(*) FROM agent_tokens WHERE username = ?", ("alice",))
        assert cursor.fetchone()[0] == 1

    db.revoke_agent_token("alice")
    revoked = db.get_agent_token("alice")
    assert revoked is not None
    assert revoked["revoked"] == 1


def test_ttl_getters_validate_positive_integer_and_public_base_url(monkeypatch):
    monkeypatch.delenv("JOBLENS_SHARE_TTL_HOURS", raising=False)
    monkeypatch.delenv("JOBLENS_AGENT_TOKEN_TTL_HOURS", raising=False)
    assert config.get_share_ttl_hours() == 168
    assert config.get_agent_token_ttl_hours() == 720

    for env_name, getter in [
        ("JOBLENS_SHARE_TTL_HOURS", config.get_share_ttl_hours),
        ("JOBLENS_AGENT_TOKEN_TTL_HOURS", config.get_agent_token_ttl_hours),
    ]:
        for invalid_value in ["0", "-1", "abc"]:
            monkeypatch.setenv(env_name, invalid_value)
            with pytest.raises(RuntimeError):
                getter()

    monkeypatch.setenv("JOBLENS_FRONTEND_PUBLIC_BASE_URL", "https://frontend.example/")
    monkeypatch.delenv("JOBLENS_PUBLIC_BASE_URL", raising=False)
    assert config.get_public_base_url() == "https://frontend.example"
    monkeypatch.setenv("JOBLENS_PUBLIC_BASE_URL", "https://public.example///")
    assert config.get_public_base_url() == "https://public.example"


def test_reset_db_honors_new_sqlite_path(tmp_path, monkeypatch):
    first_path = str(tmp_path / "first.db")
    second_path = str(tmp_path / "second.db")

    monkeypatch.setenv("SQLITE_DB_PATH", first_path)
    reset_db()
    first_db = get_db()
    first_db.create_share_token("cluster-a", "123.0", ["ops"], "alice", 168)

    monkeypatch.setenv("SQLITE_DB_PATH", second_path)
    reset_db()
    second_db = get_db()

    assert second_db.db_path == second_path
    assert second_db.get_share_token_by_token("missing") is None
