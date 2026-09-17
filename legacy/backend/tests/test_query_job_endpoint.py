"""query_htc_job 端点集成测试：缓存 + 服务端筛选/排序/分页 + 响应结构。"""
import os
import sys
from typing import Optional, TypedDict
from unittest.mock import AsyncMock, patch

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend.api import joblens as router_mod
from backend.clusters.resolver import ClusterConfig
from backend.services import job_service


def _job(**kw):
    base = {
        "jobId": "1.0", "jobStatus": "RUNNING",
        "jobSubmitTime": "2026-08-23 10:00:00", "jobStartTime": "",
        "JobNodeList": "", "owner": "alice",
        "HepJob_RealGroup": "juno", "HepJob_JobType": "container",
    }
    base.update(kw)
    return base


@pytest.fixture(autouse=True)
def _clear_cache():
    # 每个用例前清空进程内缓存，避免相互污染
    job_service._JOB_QUERY_CACHE._store.clear()
    yield
    job_service._JOB_QUERY_CACHE._store.clear()


def _mk_request():
    from unittest.mock import MagicMock
    req = MagicMock()
    return req


# 注：直接调用 query_htc_job（绕过 FastAPI 路由）时，Query(...) 默认值不会被
# 解析为标量，故此处显式传入可选参数的标量默认值，使端点函数可被直接调用。
# 空串 "" 作为「不过滤」标记：router 中 if status:/if not value: 等均按 falsy 处理，
# 且与 : str 形参注解一致（避免传 None 与 str 形参冲突）。
class _DefaultKw(TypedDict):
    target_username: str
    user_groups: str
    sort_by: str
    sort_order: str
    status: str
    service_node: str
    job_id: Optional[str]
    work_node: Optional[str]
    submit_time_start: Optional[str]
    submit_time_end: Optional[str]
    start_time_start: Optional[str]
    start_time_end: Optional[str]
    force_refresh: bool


_DEFAULT_KW: _DefaultKw = {
    "target_username": "",
    "user_groups": "",
    "sort_by": "jobSubmitTime",
    "sort_order": "desc",
    "status": "",
    "service_node": "",
    "job_id": None,
    "work_node": None,
    "submit_time_start": None,
    "submit_time_end": None,
    "start_time_start": None,
    "start_time_end": None,
    "force_refresh": False,
}


@pytest.mark.asyncio
async def test_response_has_no_total_job_list():
    jobs = [_job(jobId=f"{i}.0") for i in range(1, 6)]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
                      new=AsyncMock(return_value={"jobs": jobs, "partial": False})):
        resp = await router_mod.query_htc_job(
            request=_mk_request(), username="alice", is_admin=False,
            cluster_name="c", page=1, limit=10,
            **_DEFAULT_KW,
        )
    data = resp["data"]
    assert "totalJobList" not in data
    assert "joblist" in data and "total" in data and "stats" in data
    assert data["total"] == 5


@pytest.mark.asyncio
async def test_server_side_pagination():
    jobs = [_job(jobId=f"{i}.0", jobSubmitTime=f"2026-08-23 10:00:{i:02d}") for i in range(1, 26)]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
                      new=AsyncMock(return_value={"jobs": jobs, "partial": False})):
        resp = await router_mod.query_htc_job(
            request=_mk_request(), username="alice", is_admin=False,
            cluster_name="c", page=2, limit=10,
            **_DEFAULT_KW,
        )
    assert len(resp["data"]["joblist"]) == 10
    assert resp["data"]["total"] == 25


@pytest.mark.asyncio
async def test_cache_prevents_second_backend_call():
    jobs = [_job()]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    backend_mock = AsyncMock(return_value={"jobs": jobs, "partial": False})
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster", new=backend_mock):
        await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                       cluster_name="c", page=1, limit=10,
                                       **_DEFAULT_KW)
        # 第二次翻页应命中缓存，不再调用适配器
        await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                       cluster_name="c", page=1, limit=10,
                                       **_DEFAULT_KW)
    assert backend_mock.await_count == 1


@pytest.mark.asyncio
async def test_force_refresh_bypasses_cache():
    jobs = [_job()]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    backend_mock = AsyncMock(return_value={"jobs": jobs, "partial": False})
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster", new=backend_mock):
        await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                       cluster_name="c", page=1, limit=10,
                                       **_DEFAULT_KW)
        await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                       cluster_name="c", page=1, limit=10,
                                       **{**_DEFAULT_KW, "force_refresh": True})
    assert backend_mock.await_count == 2


@pytest.mark.asyncio
async def test_status_filter_and_stats():
    jobs = [_job(jobStatus="RUNNING"), _job(jobStatus="IDLE"), _job(jobStatus="RUNNING")]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
                      new=AsyncMock(return_value={"jobs": jobs, "partial": False})):
        resp = await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                              cluster_name="c", page=1, limit=10,
                                              **{**_DEFAULT_KW, "status": "RUNNING"})
    assert resp["data"]["total"] == 2
    assert resp["data"]["stats"]["running"] == 2
    assert resp["data"]["stats"]["idle"] == 0


@pytest.mark.asyncio
async def test_job_id_substring_search():
    jobs = [_job(jobId="4.0"), _job(jobId="4.1"), _job(jobId="40.0"), _job(jobId="5.0")]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
                      new=AsyncMock(return_value={"jobs": jobs, "partial": False})):
        resp = await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                              cluster_name="c", page=1, limit=10,
                                              **{**_DEFAULT_KW, "job_id": "4"})
    assert resp["data"]["total"] == 3


@pytest.mark.asyncio
async def test_work_node_substring_search():
    jobs = [
        _job(jobId="1.0", JobNodeList="slot1@node01.example.com"),
        _job(jobId="2.0", JobNodeList="slot1@node02.example.com"),
    ]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
                      new=AsyncMock(return_value={"jobs": jobs, "partial": False})):
        resp = await router_mod.query_htc_job(request=_mk_request(), username="alice", is_admin=False,
                                              cluster_name="c", page=1, limit=10,
                                              **{**_DEFAULT_KW, "work_node": "node02"})
    assert resp["data"]["total"] == 1
    assert resp["data"]["joblist"][0]["jobId"] == "2.0"


@pytest.mark.asyncio
async def test_submit_time_range_search():
    jobs = [
        _job(jobId="1.0", jobSubmitTime="2026-08-23 09:00:00"),
        _job(jobId="2.0", jobSubmitTime="2026-08-23 12:00:00"),
        _job(jobId="3.0", jobSubmitTime="2026-08-23 15:00:00"),
    ]
    cfg = ClusterConfig(name="c", display_name="c", type="condor", tags=["s1"], pool="p")
    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=cfg), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
                      new=AsyncMock(return_value={"jobs": jobs, "partial": False})):
        resp = await router_mod.query_htc_job(
            request=_mk_request(), username="alice", is_admin=False,
            cluster_name="c", page=1, limit=10,
            **{**_DEFAULT_KW,
               "submit_time_start": "2026-08-23 10:00:00",
               "submit_time_end": "2026-08-23 13:00:00"})
    assert resp["data"]["total"] == 1
    assert resp["data"]["joblist"][0]["jobId"] == "2.0"
