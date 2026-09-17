from __future__ import annotations

import os
import sys
from typing import cast
from unittest.mock import AsyncMock, patch

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from backend.api import joblens as router_mod
from backend.services import job_service as job_service_mod
from backend.services import monitor_service as monitor_service_mod
from backend.clusters.resolver import ClusterConfig


@pytest.fixture(autouse=True)
def _clear_visibility_cache():
    job_service_mod._VISIBILITY_CACHE.clear()
    yield
    job_service_mod._VISIBILITY_CACHE.clear()


class EmptyMonitorRecordDB:
    def get_record_by_username_and_job_id(
        self,
        owner: str,
        jobId: str,
        cluster_name: str | None = None,
        user_groups: str | None = None,
    ) -> None:
        _ = (owner, jobId, cluster_name, user_groups)
        return None


def _client(username: str, is_admin: bool) -> TestClient:
    app = FastAPI()
    app.include_router(router_mod.router, prefix="/api/v2")
    app.dependency_overrides[router_mod.get_username] = lambda: username
    app.dependency_overrides[router_mod.get_is_admin] = lambda: is_admin
    return TestClient(app)


def _cluster_config() -> ClusterConfig:
    return ClusterConfig(name="c", display_name="c", type="condor", tags=["tag"], pool="pool")


def _monitor_payload(**extra: object) -> dict[str, object]:
    payload: dict[str, object] = {
        "jobId": "123.0",
        "cluster_name": "c",
        "start_time": "2026-08-24T10:00:00+08:00",
        "end_time": "2026-08-24T11:00:00+08:00",
    }
    payload.update(extra)
    return payload


@pytest.mark.asyncio
async def test_non_admin_cannot_query_other_user_monitor_data() -> None:
    backend_mock = AsyncMock(return_value=[])

    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=_cluster_config()), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.job_is_exist_by_cluster", new=backend_mock), \
         patch("backend.services.job_service.get_db", return_value=EmptyMonitorRecordDB()), \
         patch.object(monitor_service_mod, "tap_query_raw_by_cluster") as tap_query:
        response = _client("alice", False).post(
            "/api/v2/joblens/job_monitor_data",
            json=_monitor_payload(target_username="bob", user_groups=["bob-group"]),
        )

    resp = cast(dict[str, object], response.json())
    assert resp["status"] == "403"
    backend_mock.assert_awaited_once_with(_cluster_config(), "alice", "123.0", user_groups=[])
    tap_query.assert_not_called()


@pytest.mark.asyncio
async def test_owner_can_query_own_monitor_data() -> None:
    monitor_data = {"job_cpu": {"timestamp": ["2026-08-24T10:00:00+08:00"], "value": [1]}}
    backend_mock = AsyncMock(return_value=[{"jobId": "123.0", "owner": "alice"}])

    with patch.object(router_mod.cluster_resolver, "get_cluster_config", return_value=_cluster_config()), \
         patch.object(router_mod, "_effective_user_groups", return_value=[]), \
         patch("backend.schedulers.htc_restd_jobs.job_is_exist_by_cluster", new=backend_mock), \
         patch("backend.services.job_service.get_db", return_value=EmptyMonitorRecordDB()), \
         patch.object(monitor_service_mod, "tap_query_raw_by_cluster", return_value={"code": 0, "data": {}}), \
         patch.object(monitor_service_mod, "adapt_raw_to_monitor_data", return_value=monitor_data):
        response = _client("alice", False).post(
            "/api/v2/joblens/job_monitor_data",
            json=_monitor_payload(),
        )

    resp = cast(dict[str, object], response.json())
    assert resp["status"] == "200"
    assert resp["data"] == monitor_data
    backend_mock.assert_awaited_once_with(_cluster_config(), "alice", "123.0", user_groups=[])
