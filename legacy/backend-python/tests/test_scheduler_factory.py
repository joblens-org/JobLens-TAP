"""scheduler factory 选择逻辑测试：按 cluster type + backend env 选对 Provider。"""
import os
import sys
from unittest.mock import AsyncMock, patch

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend.clusters.resolver import ClusterConfig
from backend.schedulers.factory import (
    get_provider,
    CondorRestdProvider,
    CondorCmdProvider,
    SlurmRestdProvider,
    SlurmCmdProvider,
)


def _condor_cfg():
    return ClusterConfig(name="c", display_name="c", type="condor", tags=["t"], pool="p")


def _slurm_cfg():
    return ClusterConfig(name="s", display_name="s", type="slurm", tags=["t"], slurm_conf="/x.conf")


def test_condor_restd_by_default(monkeypatch):
    monkeypatch.delenv("JOBLENS_CONDOR_BACKEND", raising=False)
    assert isinstance(get_provider(_condor_cfg()), CondorRestdProvider)


def test_condor_command_when_env_command(monkeypatch):
    monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "command")
    assert isinstance(get_provider(_condor_cfg()), CondorCmdProvider)


def test_slurm_restd_by_default(monkeypatch):
    monkeypatch.delenv("JOBLENS_SLURM_BACKEND", raising=False)
    assert isinstance(get_provider(_slurm_cfg()), SlurmRestdProvider)


def test_slurm_command_when_env_command(monkeypatch):
    monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "command")
    assert isinstance(get_provider(_slurm_cfg()), SlurmCmdProvider)


def test_unsupported_type_raises():
    with pytest.raises(ValueError):
        get_provider(ClusterConfig(name="x", display_name="x", type="k8s", tags=[]))


@pytest.mark.asyncio
async def test_provider_delegates_get_user_jobs(monkeypatch):
    monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "restd")
    cfg = _condor_cfg()
    fake = {"jobs": [{"jobId": "1.0"}], "partial": False}
    with patch("backend.schedulers.htc_restd_jobs.get_user_jobs_by_cluster",
               new=AsyncMock(return_value=fake)) as m:
        result = await get_provider(cfg).get_user_jobs(cfg, "alice", ["juno"])
    assert result == fake
    m.assert_awaited_once_with(cfg, "alice", user_groups=["juno"])


@pytest.mark.asyncio
async def test_provider_delegates_job_exists(monkeypatch):
    monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "restd")
    cfg = _slurm_cfg()
    fake = [{"jobId": "5.0", "owner": "alice"}]
    with patch("backend.schedulers.slurm_restd_jobs.job_is_exist_by_cluster",
               new=AsyncMock(return_value=fake)) as m:
        result = await get_provider(cfg).job_exists(cfg, "alice", "5.0", [])
    assert result == fake
    m.assert_awaited_once_with(cfg, "alice", "5.0", user_groups=[])
