"""job_query 纯逻辑单元测试。"""
import os
import sys
import time

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend.services.job_query import (
    filter_jobs,
    sort_jobs,
    paginate,
    compute_stats,
    build_cache_key,
    JobQueryCache,
)


def _job(**kw):
    base = {
        "jobId": "1.0",
        "jobStatus": "RUNNING",
        "jobSubmitTime": "2026-08-23 10:00:00",
        "jobStartTime": "",
        "JobNodeList": "",
        "owner": "alice",
        "HepJob_RealGroup": "juno",
        "HepJob_JobType": "container",
    }
    base.update(kw)
    return base


# ---- filter_jobs ----

def test_filter_by_status():
    jobs = [_job(jobStatus="RUNNING"), _job(jobStatus="IDLE")]
    out = filter_jobs(jobs, status="RUNNING", service_node=None, user_group=None)
    assert len(out) == 1 and out[0]["jobStatus"] == "RUNNING"


def test_filter_by_user_group():
    jobs = [_job(HepJob_RealGroup="juno"), _job(HepJob_RealGroup="lhaaso")]
    out = filter_jobs(jobs, status=None, service_node=None, user_group="lhaaso")
    assert len(out) == 1 and out[0]["HepJob_RealGroup"] == "lhaaso"


def test_filter_by_service_node_short_hostname():
    jobs = [
        _job(JobNodeList="slot1@node01.example.com"),
        _job(JobNodeList="slot2@node02.example.com"),
        _job(JobNodeList=""),
    ]
    out = filter_jobs(jobs, status=None, service_node="node01", user_group=None)
    assert len(out) == 1 and out[0]["JobNodeList"].startswith("slot1@node01")


def test_filter_none_returns_all():
    jobs = [_job(), _job()]
    out = filter_jobs(jobs, status=None, service_node=None, user_group=None)
    assert len(out) == 2


def test_filter_by_job_id_substring():
    jobs = [_job(jobId="4.0"), _job(jobId="4.1"), _job(jobId="40.0"), _job(jobId="5.0")]
    out = filter_jobs(jobs, status=None, service_node=None, user_group=None, job_id="4")
    assert sorted(j["jobId"] for j in out) == ["4.0", "4.1", "40.0"]


def test_filter_by_job_id_exact_substring():
    jobs = [_job(jobId="4.0"), _job(jobId="40.0")]
    out = filter_jobs(jobs, status=None, service_node=None, user_group=None, job_id="4.0")
    assert [j["jobId"] for j in out] == ["4.0"]


def test_filter_by_work_node_substring_case_insensitive():
    jobs = [
        _job(JobNodeList="slot1@Node01.example.com"),
        _job(JobNodeList="slot2@node02.example.com"),
        _job(JobNodeList=""),
    ]
    out = filter_jobs(jobs, status=None, service_node=None, user_group=None, work_node="node01")
    assert len(out) == 1 and out[0]["JobNodeList"].startswith("slot1@Node01")


def test_filter_by_submit_time_range():
    jobs = [
        _job(jobId="1.0", jobSubmitTime="2026-08-23 09:00:00"),
        _job(jobId="2.0", jobSubmitTime="2026-08-23 12:00:00"),
        _job(jobId="3.0", jobSubmitTime="2026-08-23 15:00:00"),
    ]
    out = filter_jobs(
        jobs, status=None, service_node=None, user_group=None,
        submit_time_start="2026-08-23 10:00:00", submit_time_end="2026-08-23 13:00:00",
    )
    assert [j["jobId"] for j in out] == ["2.0"]


def test_filter_by_submit_time_start_only():
    jobs = [
        _job(jobId="1.0", jobSubmitTime="2026-08-23 09:00:00"),
        _job(jobId="2.0", jobSubmitTime="2026-08-23 12:00:00"),
    ]
    out = filter_jobs(
        jobs, status=None, service_node=None, user_group=None,
        submit_time_start="2026-08-23 10:00:00",
    )
    assert [j["jobId"] for j in out] == ["2.0"]


def test_filter_by_start_time_excludes_empty():
    jobs = [
        _job(jobId="1.0", jobStartTime="2026-08-23 11:00:00"),
        _job(jobId="2.0", jobStartTime=""),
    ]
    out = filter_jobs(
        jobs, status=None, service_node=None, user_group=None,
        start_time_start="2026-08-23 10:00:00", start_time_end="2026-08-23 12:00:00",
    )
    assert [j["jobId"] for j in out] == ["1.0"]


def test_filter_combined_dimensions():
    jobs = [
        _job(jobId="4.0", jobStatus="RUNNING", JobNodeList="slot1@node01.x", jobSubmitTime="2026-08-23 10:00:00"),
        _job(jobId="4.1", jobStatus="IDLE", JobNodeList="", jobSubmitTime="2026-08-23 10:00:00"),
        _job(jobId="5.0", jobStatus="RUNNING", JobNodeList="slot1@node01.x", jobSubmitTime="2026-08-23 10:00:00"),
    ]
    out = filter_jobs(
        jobs, status="RUNNING", service_node=None, user_group=None,
        job_id="4", work_node="node01",
    )
    assert [j["jobId"] for j in out] == ["4.0"]


# ---- sort_jobs ----

def test_sort_jobid_numeric_not_lexical():
    jobs = [_job(jobId="2.0"), _job(jobId="10.0"), _job(jobId="1.0")]
    out = sort_jobs(jobs, sort_by="jobId", sort_order="asc")
    assert [j["jobId"] for j in out] == ["1.0", "2.0", "10.0"]


def test_sort_submit_time_desc_default():
    jobs = [
        _job(jobSubmitTime="2026-08-23 09:00:00"),
        _job(jobSubmitTime="2026-08-23 11:00:00"),
    ]
    out = sort_jobs(jobs, sort_by="jobSubmitTime", sort_order="desc")
    assert out[0]["jobSubmitTime"] == "2026-08-23 11:00:00"


def test_sort_invalid_field_falls_back_to_submit_desc():
    jobs = [
        _job(jobId="1.0", jobSubmitTime="2026-08-23 09:00:00"),
        _job(jobId="2.0", jobSubmitTime="2026-08-23 11:00:00"),
    ]
    out = sort_jobs(jobs, sort_by="not_a_field", sort_order="asc")
    # 非法字段回退到 jobSubmitTime desc
    assert out[0]["jobSubmitTime"] == "2026-08-23 11:00:00"


# ---- paginate ----

def test_paginate_slices_correct_page():
    jobs = [_job(jobId=f"{i}.0") for i in range(1, 26)]
    page = paginate(jobs, page=2, limit=10)
    assert len(page) == 10 and page[0]["jobId"] == "11.0"


def test_paginate_out_of_range_returns_empty():
    jobs = [_job()]
    assert paginate(jobs, page=5, limit=10) == []


# ---- compute_stats ----

def test_compute_stats_counts_by_status():
    jobs = [
        _job(jobStatus="RUNNING"), _job(jobStatus="RUNNING"),
        _job(jobStatus="IDLE"), _job(jobStatus="HOLDING"),
        _job(jobStatus="OTHER"),
    ]
    stats = compute_stats(jobs)
    assert stats == {
        "total": 5, "running": 2, "idle": 1,
        "holding": 1, "completed": 0, "other": 1,
    }


# ---- build_cache_key ----

def test_cache_key_stable_regardless_of_group_order():
    k1 = build_cache_key("ihep_condor", "alice", ["juno", "lhaaso"])
    k2 = build_cache_key("ihep_condor", "alice", ["lhaaso", "juno"])
    assert k1 == k2


def test_cache_key_differs_by_user():
    assert build_cache_key("c", "alice", []) != build_cache_key("c", "bob", [])


# ---- JobQueryCache ----

def test_cache_hit_within_ttl():
    cache = JobQueryCache(ttl_seconds=100)
    cache.set("k", {"jobs": [_job()], "partial": False})
    got = cache.get("k")
    assert got is not None and len(got["jobs"]) == 1


def test_cache_miss_after_ttl():
    cache = JobQueryCache(ttl_seconds=0)
    cache.set("k", {"jobs": [_job()], "partial": False})
    time.sleep(0.01)
    assert cache.get("k") is None


def test_cache_invalidate():
    cache = JobQueryCache(ttl_seconds=100)
    cache.set("k", {"jobs": [_job()], "partial": False})
    cache.invalidate("k")
    assert cache.get("k") is None


def test_cache_ttl_default(monkeypatch):
    from backend.config import get_job_query_cache_ttl
    monkeypatch.delenv("JOBLENS_JOB_QUERY_CACHE_TTL", raising=False)
    assert get_job_query_cache_ttl() == 20


def test_cache_ttl_from_env(monkeypatch):
    from backend.config import get_job_query_cache_ttl
    monkeypatch.setenv("JOBLENS_JOB_QUERY_CACHE_TTL", "5")
    assert get_job_query_cache_ttl() == 5


def test_cache_ttl_invalid_falls_back(monkeypatch):
    from backend.config import get_job_query_cache_ttl
    monkeypatch.setenv("JOBLENS_JOB_QUERY_CACHE_TTL", "abc")
    assert get_job_query_cache_ttl() == 20
