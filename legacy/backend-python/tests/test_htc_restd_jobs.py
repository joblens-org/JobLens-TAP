"""
HTCondor RESTD 作业查询适配器单元测试（全覆盖）

测试范围：
- A. helpers 单元测试（_convert_job_status, _ts_to_shanghai, _escape_classad_str）
- B. config 开关测试（get_condor_backend）
- C. _map_job_classad 键集等价测试
- D. _map_exist_classad 键集等价测试
- E. get_user_jobs_by_cluster / get_user_jobs_multi 集成测试（mock httpx）
- F. job_is_exist / job_is_exist_by_cluster 测试（mock httpx）
- G. find_condorjob_slot_multi 测试（mock httpx）
- H. 逗号 pool 透传测试
"""

import os
import sys
import re
from unittest.mock import AsyncMock, patch, MagicMock

# 添加项目根目录到路径
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest
import httpx

from backend.schedulers.htc_restd_jobs import (
    _convert_job_status,
    _ts_to_shanghai,
    _escape_classad_str,
    _map_job_classad,
    _map_exist_classad,
    get_user_jobs,
    job_is_exist,
    get_user_jobs_multi,
    get_user_jobs_by_cluster,
    job_is_exist_by_cluster,
    find_condorjob_slot_multi,
)
from backend.config import get_condor_backend, get_slurm_backend
from backend.clusters.resolver import ClusterConfig


# =============================================================================
# Mock ClassAd 数据
# =============================================================================

RUNNING_CLASSAD = {
    "owner": "wzycc",
    "clusterid": 4,
    "procid": 0,
    "jobstatus": 2,
    "qdate": 1786633755,
    "jobstartdate": 1786633800,
    "remotehost": "slot1@node01.example.com",
    "hepjob_realgroup": "juno",
    "hepjob_jobtype": "container",
    "hepjob_requestos": "linux",
    "holdreason": "",
}

IDLE_CLASSAD = {
    "owner": "wzycc",
    "clusterid": 5,
    "procid": 0,
    "jobstatus": 1,
    "qdate": 1786633755,
    "jobstartdate": None,
    "remotehost": None,
    "hepjob_realgroup": "juno",
    "hepjob_jobtype": "container",
    "hepjob_requestos": "linux",
    "holdreason": "",
}

HOLDING_CLASSAD = {
    "owner": "wzycc",
    "clusterid": 6,
    "procid": 0,
    "jobstatus": 5,
    "qdate": 1786633755,
    "jobstartdate": 1786633800,
    "remotehost": None,
    "hepjob_realgroup": "juno",
    "hepjob_jobtype": "container",
    "hepjob_requestos": "linux",
    "holdreason": "some reason",
}

OTHER_CLASSAD = {
    "owner": "wzycc",
    "clusterid": 7,
    "procid": 0,
    "jobstatus": 3,  # 其他状态
    "qdate": 1786633755,
    "jobstartdate": None,
    "remotehost": None,
    "hepjob_realgroup": "juno",
    "hepjob_jobtype": "container",
    "hepjob_requestos": "linux",
    "holdreason": "",
}


# =============================================================================
# A. helpers 单元测试
# =============================================================================

class TestConvertJobStatus:
    """_convert_job_status 参数化测试"""

    def test_status_1_returns_idle(self):
        assert _convert_job_status(1) == "IDLE"

    def test_status_2_returns_running(self):
        assert _convert_job_status(2) == "RUNNING"

    def test_status_5_returns_holding(self):
        assert _convert_job_status(5) == "HOLDING"

    def test_status_3_returns_other(self):
        assert _convert_job_status(3) == "OTHER"

    def test_status_99_returns_other(self):
        assert _convert_job_status(99) == "OTHER"


class TestTsToShanghai:
    """_ts_to_shanghai 时间戳转换测试"""

    def test_positive_timestamp_returns_formatted_string(self):
        result = _ts_to_shanghai(1786633755)
        assert re.match(r"^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$", result)

    def test_none_returns_empty_string(self):
        assert _ts_to_shanghai(None) == ""

    def test_zero_returns_empty_string(self):
        assert _ts_to_shanghai(0) == ""

    def test_string_timestamp_converts_successfully(self):
        result = _ts_to_shanghai("1786633755")
        assert re.match(r"^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$", result)


class TestEscapeClassadStr:
    """_escape_classad_str 字符串转义测试"""

    def test_simple_string_returns_quoted(self):
        assert _escape_classad_str("wzycc") == '"wzycc"'

    def test_string_with_quotes_escapes_them(self):
        assert _escape_classad_str('say "hello"') == '"say \\"hello\\""'


# =============================================================================
# B. config 开关测试（get_condor_backend）
# =============================================================================

class TestGetCondorBackend:
    """get_condor_backend 环境变量测试"""

    def test_unset_env_returns_restd(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.delenv("JOBLENS_CONDOR_BACKEND", raising=False)
        assert get_condor_backend() == "restd"

    def test_restd_env_returns_restd(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "restd")
        assert get_condor_backend() == "restd"

    def test_uppercase_restd_returns_lowercase(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "RESTD")
        assert get_condor_backend() == "restd"

    def test_invalid_value_returns_command(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "invalid")
        assert get_condor_backend() == "command"

    def test_empty_string_returns_command(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "")
        assert get_condor_backend() == "command"

    def test_explicit_command_returns_command(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_CONDOR_BACKEND", "command")
        assert get_condor_backend() == "command"


class TestGetSlurmBackend:
    def test_unset_env_returns_restd(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.delenv("JOBLENS_SLURM_BACKEND", raising=False)
        assert get_slurm_backend() == "restd"

    def test_restd_env_returns_restd(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "restd")
        assert get_slurm_backend() == "restd"

    def test_uppercase_restd_returns_lowercase(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "RESTD")
        assert get_slurm_backend() == "restd"

    def test_invalid_value_returns_command(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "invalid")
        assert get_slurm_backend() == "command"

    def test_empty_string_returns_command(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "")
        assert get_slurm_backend() == "command"

    def test_explicit_command_returns_command(self, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setenv("JOBLENS_SLURM_BACKEND", "command")
        assert get_slurm_backend() == "command"


# =============================================================================
# C. _map_job_classad 键集等价测试
# =============================================================================

class TestMapJobClassad:
    """_map_job_classad 键集等价测试（最重要的回归锚点）"""

    EXPECTED_KEYS = {
        "jobId", "jobType", "jobSubmitTime", "jobStatus", "jobStartTime",
        "JobNodeList", "jobrunos", "jobtimelimit", "hold_reason", "owner",
        "HepJob_RealGroup", "HepJob_JobType", "schedd",
    }

    def test_running_mock_has_13_keys(self):
        result = _map_job_classad(RUNNING_CLASSAD, "schedd01")
        assert set(result.keys()) == self.EXPECTED_KEYS

    def test_idle_mock_has_empty_job_start_time_and_node_list(self):
        result = _map_job_classad(IDLE_CLASSAD, "schedd01")
        assert set(result.keys()) == self.EXPECTED_KEYS
        assert result["jobStartTime"] == ""
        assert result["JobNodeList"] == ""
        assert result["jobStatus"] == "IDLE"

    def test_holding_mock_has_job_start_time_empty_node_list_and_hold_reason(self):
        result = _map_job_classad(HOLDING_CLASSAD, "schedd01")
        assert set(result.keys()) == self.EXPECTED_KEYS
        assert result["jobStartTime"] != ""
        assert result["JobNodeList"] == ""
        assert result["hold_reason"] == "some reason"
        assert result["jobStatus"] == "HOLDING"

    def test_other_mock_has_all_13_keys_empty_start_time_and_node_list(self):
        result = _map_job_classad(OTHER_CLASSAD, "schedd01")
        assert set(result.keys()) == self.EXPECTED_KEYS
        assert result["jobStartTime"] == ""
        assert result["JobNodeList"] == ""
        assert result["jobStatus"] == "OTHER"


# =============================================================================
# D. _map_exist_classad 键集等价测试
# =============================================================================

class TestMapExistClassad:
    """_map_exist_classad 键集等价测试"""

    EXPECTED_KEYS = {
        "jobId", "jobSubmitTime", "jobStatus", "jobStartTime", "JobNodeList", "owner",
    }

    def test_running_mock_has_6_keys(self):
        result = _map_exist_classad(RUNNING_CLASSAD)
        assert set(result.keys()) == self.EXPECTED_KEYS


# =============================================================================
# E. get_user_jobs_by_cluster / get_user_jobs_multi 集成测试（mock httpx）
# =============================================================================

@pytest.mark.asyncio
class TestGetUserJobsMulti:
    """get_user_jobs_multi 集成测试"""

    async def test_single_schedd_success_sorts_descending_and_partial_false(self):
        """单 schedd 成功：mock 返回两个 job（不同 qdate），断言排序降序、partial is False、errors==[]"""
        mock_jobs = [
            {"jobid": "4.0", "classad": {**RUNNING_CLASSAD, "qdate": 1786633755}},
            {"jobid": "5.0", "classad": {**RUNNING_CLASSAD, "qdate": 1786633760}},
        ]

        with patch("backend.schedulers.htc_restd_jobs._restd_get_jobs", new_callable=AsyncMock) as mock_get:
            mock_get.return_value = mock_jobs
            result = await get_user_jobs_multi(
                username="wzycc",
                schedds=["schedd01"],
                pool="cm01:9618",
            )

        assert result["partial"] is False
        assert result["errors"] == []
        assert len(result["jobs"]) == 2
        # 按提交时间降序排序
        submit_times = [job["jobSubmitTime"] for job in result["jobs"]]
        assert submit_times == sorted(submit_times, reverse=True)

    async def test_multi_schedd_one_fails_partial_true_and_errors_not_empty(self):
        """多 schedd 一个失败：mock 其中一个 schedd 抛 httpx.ConnectError，断言 partial is True、errors 非空、成功 schedd 的 jobs 仍在"""

        async def mock_get_jobs(schedd, params):
            if schedd == "schedd01":
                raise httpx.ConnectError("Connection failed")
            return [{"jobid": "4.0", "classad": RUNNING_CLASSAD}]

        with patch("backend.schedulers.htc_restd_jobs._restd_get_jobs", side_effect=mock_get_jobs):
            result = await get_user_jobs_multi(
                username="wzycc",
                schedds=["schedd01", "schedd02"],
                pool="cm01:9618",
            )

        assert result["partial"] is True
        assert len(result["errors"]) > 0
        assert any(e["schedd"] == "schedd01" for e in result["errors"])
        assert len(result["jobs"]) == 1  # schedd02 的 job 仍在


@pytest.mark.asyncio
class TestGetUserJobsByCluster:
    """get_user_jobs_by_cluster 集成测试"""

    async def test_empty_pool_raises_value_error(self):
        """config.pool 为空 → get_user_jobs_by_cluster 抛 ValueError"""
        config = ClusterConfig(
            name="test",
            display_name="test",
            type="condor",
            tags=[],
            pool="",
            group_schedd_map={},
            slurm_conf=None,
        )

        with pytest.raises(ValueError, match="pool is required"):
            await get_user_jobs_by_cluster(config, username="wzycc")


# =============================================================================
# F. job_is_exist / job_is_exist_by_cluster 测试（mock httpx）
# =============================================================================

@pytest.mark.asyncio
class TestJobIsExist:
    """job_is_exist 测试"""

    async def test_mock_returns_one_job_has_6_keys(self):
        """mock 返回 1 个 job → 6 键等价"""
        mock_jobs = [{"jobid": "4.0", "classad": RUNNING_CLASSAD}]

        with patch("backend.schedulers.htc_restd_jobs._restd_get_jobs", new_callable=AsyncMock) as mock_get:
            mock_get.return_value = mock_jobs
            result = await job_is_exist(
                username="wzycc",
                jobid="4.0",
                schedd="schedd01",
                pool="cm01:9618",
            )

        assert len(result) == 1
        assert set(result[0].keys()) == {"jobId", "jobSubmitTime", "jobStatus", "jobStartTime", "JobNodeList", "owner"}

    async def test_mock_returns_empty_list_returns_empty(self):
        """mock 返回空列表 → 返回 []（作业不存在）"""
        with patch("backend.schedulers.htc_restd_jobs._restd_get_jobs", new_callable=AsyncMock) as mock_get:
            mock_get.return_value = []
            result = await job_is_exist(
                username="wzycc",
                jobid="4.0",
                schedd="schedd01",
                pool="cm01:9618",
            )

        assert result == []


@pytest.mark.asyncio
class TestJobIsExistByCluster:
    """job_is_exist_by_cluster 测试"""

    async def test_config_no_pool_raises_value_error(self):
        """job_is_exist_by_cluster(config_no_pool, ...) → 抛 ValueError"""
        config = ClusterConfig(
            name="test",
            display_name="test",
            type="condor",
            tags=[],
            pool="",
            group_schedd_map={},
            slurm_conf=None,
        )

        with pytest.raises(ValueError, match="pool is required"):
            await job_is_exist_by_cluster(config, username="wzycc", jobid="4.0")


# =============================================================================
# G. find_condorjob_slot_multi 测试（mock httpx）
# =============================================================================

@pytest.mark.asyncio
class TestFindCondorjobSlotMulti:
    """find_condorjob_slot_multi 测试"""

    async def test_mock_has_remotehost_returns_slot_node_schedd(self):
        """mock 有 remotehost "slot1@node01" → 返回 ("slot1", "node01", schedd)"""
        mock_job = {
            "jobid": "4.0",
            "classad": {**RUNNING_CLASSAD, "remotehost": "slot1@node01"},
        }

        with patch("backend.schedulers.htc_restd_jobs._restd_get_job", new_callable=AsyncMock) as mock_get:
            mock_get.return_value = mock_job
            result = await find_condorjob_slot_multi(
                schedds=["schedd01"],
                jobid="4.0",
                pool="cm01:9618",
            )

        assert result == ("slot1", "node01", "schedd01")

    async def test_mock_all_schedds_no_remotehost_returns_none(self):
        """mock 所有 schedd 无 remotehost → 返回 None"""
        mock_job_no_remote = {
            "jobid": "4.0",
            "classad": {**RUNNING_CLASSAD, "remotehost": ""},
        }

        with patch("backend.schedulers.htc_restd_jobs._restd_get_job", new_callable=AsyncMock) as mock_get:
            mock_get.return_value = mock_job_no_remote
            result = await find_condorjob_slot_multi(
                schedds=["schedd01", "schedd02"],
                jobid="4.0",
                pool="cm01:9618",
            )

        assert result is None


# =============================================================================
# H. 逗号 pool 透传测试
# =============================================================================

@pytest.mark.asyncio
class TestCommaPoolPassthrough:
    """逗号 pool 透传测试"""

    async def test_comma_pool_passed_to_restd_get_jobs_unchanged(self):
        """config.pool = "cm01:9618,cm02:9618"，mock 验证传给 _restd_get_jobs 的 params["pool"] 等于原样"""
        captured_params = {}

        async def capture_params(schedd, params):
            captured_params["pool"] = params.get("pool")
            return []

        with patch("backend.schedulers.htc_restd_jobs._restd_get_jobs", side_effect=capture_params):
            await get_user_jobs(
                username="wzycc",
                schedd="schedd01",
                pool="cm01:9618,cm02:9618",
            )

        assert captured_params["pool"] == "cm01:9618,cm02:9618"
