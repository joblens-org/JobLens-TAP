"""record_service 记录编排测试：幂等添加、是否已记录、用户记录列表。"""
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend.db import reset_db
from backend.services import record_service


@pytest.fixture(autouse=True)
def _isolated_db(tmp_path, monkeypatch):
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "record_test.db"))
    reset_db()
    yield
    reset_db()


def _job_info(**kw):
    base = {
        "jobId": "1.0", "owner": "alice", "nodeIp": "node01",
        "startTime": "2026-08-23 10:00:00",
        "monitorStartTime": "2026-08-23 10:05:00",
    }
    base.update(kw)
    return base


def test_add_monitor_record_creates_then_idempotent():
    r1 = record_service.add_monitor_record(
        username="alice", is_admin=False, job_info=_job_info(),
        tgt_username="", cluster_name="c", user_groups_list=[],
    )
    assert r1["created"] is True
    # 再次添加同一作业 → 幂等，不重复创建
    r2 = record_service.add_monitor_record(
        username="alice", is_admin=False, job_info=_job_info(),
        tgt_username="", cluster_name="c", user_groups_list=[],
    )
    assert r2["created"] is False


def test_add_monitor_record_admin_uses_tgt_username():
    record_service.add_monitor_record(
        username="admin", is_admin=True, job_info=_job_info(owner="bob"),
        tgt_username="bob", cluster_name="c", user_groups_list=[],
    )
    # 以 bob 身份可查到
    assert record_service.is_job_recorded("bob", "1.0", "c", None) is True
    assert record_service.is_job_recorded("admin", "1.0", "c", None) is False


def test_is_job_recorded_false_when_absent():
    assert record_service.is_job_recorded("alice", "999.0", "c", None) is False


def test_get_user_records_returns_list():
    record_service.add_monitor_record(
        username="alice", is_admin=False, job_info=_job_info(jobId="2.0"),
        tgt_username="", cluster_name="c", user_groups_list=[],
    )
    records = record_service.get_user_records("alice", is_admin=False, tgt_username="", user_groups=None)
    assert isinstance(records, list)
    assert len(records) == 1
    assert records[0]["jobId"] == "2.0"
