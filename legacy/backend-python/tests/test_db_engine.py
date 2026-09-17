"""db.engine 单例行为测试：同实例复用、路径运行时解析、reset 生效。"""
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend.db.engine import get_db, reset_db


@pytest.fixture(autouse=True)
def _isolated_db(tmp_path, monkeypatch):
    # 每个用例用独立 DB 路径 + reset，避免相互污染
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "engine_test.db"))
    reset_db()
    yield
    reset_db()


def test_get_db_returns_singleton():
    a = get_db()
    b = get_db()
    assert a is b


def test_get_db_uses_env_path_at_first_call(tmp_path, monkeypatch):
    # 路径必须在首次 get_db() 调用时解析（而非 import 时固化）
    target = str(tmp_path / "runtime_path.db")
    monkeypatch.setenv("SQLITE_DB_PATH", target)
    reset_db()
    db = get_db()
    assert db.db_path == target


def test_reset_db_forces_new_instance():
    a = get_db()
    reset_db()
    b = get_db()
    assert a is not b


def test_db_can_add_and_read_record():
    db = get_db()
    rid = db.add_record({
        "owner": "alice", "jobId": "1.0", "nodeIp": "node01",
        "startTime": "2026-08-23 10:00:00",
        "monitorStartTime": "2026-08-23 10:05:00",
    })
    assert rid > 0
    rec = db.get_record_by_username_and_job_id("alice", "1.0")
    assert rec is not None and rec["owner"] == "alice"
