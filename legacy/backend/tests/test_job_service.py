"""job_service 编排逻辑测试：缓存命中/穿透、筛选分页、可见性。"""
import os
import sys
from unittest.mock import AsyncMock, MagicMock, patch

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import anyio
import pytest

from backend.clusters.resolver import ClusterConfig
from backend.services import job_service
from backend.services.job_query import VisibilityCache


def _job(**kw):
    base = {
        "jobId": "1.0", "jobStatus": "RUNNING",
        "jobSubmitTime": "2026-08-23 10:00:00", "jobStartTime": "",
        "JobNodeList": "", "owner": "alice",
        "HepJob_RealGroup": "juno", "HepJob_JobType": "container",
    }
    base.update(kw)
    return base


def _cfg():
    return ClusterConfig(name="c", display_name="c", type="condor", tags=["t"], pool="p")


def _provider_returning(jobs):
    provider = MagicMock()
    provider.get_user_jobs = AsyncMock(return_value={"jobs": jobs, "partial": False})
    return provider


@pytest.fixture(autouse=True)
def _clear_cache():
    job_service._JOB_QUERY_CACHE._store.clear()
    job_service._VISIBILITY_CACHE.clear()
    yield
    job_service._JOB_QUERY_CACHE._store.clear()
    job_service._VISIBILITY_CACHE.clear()


@pytest.mark.asyncio
async def test_query_jobs_page_and_stats():
    jobs = [_job(jobId=f"{i}.0") for i in range(1, 26)]
    with patch.object(job_service, "get_provider", return_value=_provider_returning(jobs)):
        result = await job_service.query_jobs(
            config=_cfg(), username="alice", groups_list=[],
            cluster_name="c", page=2, limit=10,
            sort_by="jobId", sort_order="asc",
            status=None, service_node=None, job_id=None, work_node=None,
            submit_time_start=None, submit_time_end=None,
            start_time_start=None, start_time_end=None,
            force_refresh=False,
        )
    assert result["total"] == 25
    assert len(result["joblist"]) == 10
    assert result["stats"]["total"] == 25


@pytest.mark.asyncio
async def test_query_jobs_cache_prevents_second_call():
    provider = _provider_returning([_job()])
    with patch.object(job_service, "get_provider", return_value=provider):
        kw = dict(config=_cfg(), username="alice", groups_list=[], cluster_name="c",
                  page=1, limit=10, sort_by="jobSubmitTime", sort_order="desc",
                  status=None, service_node=None, job_id=None, work_node=None,
                  submit_time_start=None, submit_time_end=None,
                  start_time_start=None, start_time_end=None, force_refresh=False)
        await job_service.query_jobs(**kw)
        await job_service.query_jobs(**kw)
    assert provider.get_user_jobs.await_count == 1


@pytest.mark.asyncio
async def test_query_jobs_force_refresh_bypasses_cache():
    provider = _provider_returning([_job()])
    with patch.object(job_service, "get_provider", return_value=provider):
        base = dict(config=_cfg(), username="alice", groups_list=[], cluster_name="c",
                    page=1, limit=10, sort_by="jobSubmitTime", sort_order="desc",
                    status=None, service_node=None, job_id=None, work_node=None,
                    submit_time_start=None, submit_time_end=None,
                    start_time_start=None, start_time_end=None)
        await job_service.query_jobs(**base, force_refresh=False)
        await job_service.query_jobs(**base, force_refresh=True)
    assert provider.get_user_jobs.await_count == 2


def _db_returning(record):
    db = MagicMock()
    db.get_record_by_username_and_job_id.return_value = record
    return db


def _provider_with_job_exists(result):
    provider = MagicMock()
    provider.job_exists = AsyncMock(return_value=result)
    return provider


async def _visible(provider, db, *, groups_list=None, cluster="c", jobid="1.0",
                   groups_str=None):
    with patch.object(job_service, "get_db", return_value=db), patch.object(
        job_service, "get_provider", return_value=provider
    ):
        return await job_service.job_visible_to_user(
            _cfg(), "alice", jobid, cluster, groups_list or [], groups_str
        )


@pytest.mark.asyncio
async def test_job_visible_short_circuits_on_local_record_without_scheduler_call():
    """有历史记录即可见：语义是「或」，不得再打调度器（否则白等一次 RESTD）。"""
    provider = _provider_with_job_exists([])
    visible = await _visible(provider, _db_returning({"jobId": "1.0"}))
    assert visible is True
    assert provider.job_exists.await_count == 0


@pytest.mark.asyncio
async def test_job_visible_queries_scheduler_when_no_local_record():
    provider = _provider_with_job_exists([{"jobId": "1.0"}])
    visible = await _visible(provider, _db_returning(None))
    assert visible is True
    assert provider.job_exists.await_count == 1


@pytest.mark.asyncio
async def test_job_visible_false_when_neither_record_nor_scheduler():
    provider = _provider_with_job_exists([])
    visible = await _visible(provider, _db_returning(None))
    assert visible is False
    assert provider.job_exists.await_count == 1


@pytest.mark.asyncio
async def test_job_visible_positive_result_cached_within_ttl():
    provider = _provider_with_job_exists([{"jobId": "1.0"}])
    assert await _visible(provider, _db_returning(None)) is True
    assert await _visible(provider, _db_returning(None)) is True
    assert provider.job_exists.await_count == 1


@pytest.mark.asyncio
async def test_job_visible_negative_result_not_cached_beyond_short_ttl():
    cache = VisibilityCache(positive_ttl_seconds=30, negative_ttl_seconds=0)
    provider = _provider_with_job_exists([])
    with patch.object(job_service, "_VISIBILITY_CACHE", cache):
        assert await _visible(provider, _db_returning(None)) is False
        assert await _visible(provider, _db_returning(None)) is False
    assert provider.job_exists.await_count == 2


@pytest.mark.asyncio
async def test_job_visible_cache_key_includes_groups():
    provider = _provider_with_job_exists([{"jobId": "1.0"}])
    await _visible(provider, _db_returning(None), groups_list=["g1"], groups_str="g1")
    await _visible(provider, _db_returning(None), groups_list=["g2"], groups_str="g2")
    assert provider.job_exists.await_count == 2


@pytest.mark.asyncio
async def test_job_visible_single_flight_coalesces_concurrent_misses():
    started = anyio.Event()
    release = anyio.Event()
    calls = 0

    async def fake_job_exists(*_args, **_kwargs):
        nonlocal calls
        calls += 1
        started.set()
        await release.wait()
        return [{"jobId": "1.0"}]

    provider = MagicMock()
    provider.job_exists = AsyncMock(side_effect=fake_job_exists)
    results: list[bool] = []

    async def call() -> None:
        results.append(
            await job_service.job_visible_to_user(
                _cfg(), "alice", "1.0", "c", [], None
            )
        )

    with patch.object(job_service, "get_db", return_value=_db_returning(None)), patch.object(
        job_service, "get_provider", return_value=provider
    ):
        async with anyio.create_task_group() as tg:
            for _ in range(5):
                tg.start_soon(call)
            await started.wait()
            release.set()

    assert calls == 1
    assert results == [True] * 5
