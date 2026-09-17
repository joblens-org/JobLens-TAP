"""models.job 单元测试：作业模型的构造、别名兼容、统计。"""
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.models.job import Job, JobStats, JobQueryResult


def _raw_job(**kw):
    base = {
        "jobId": "1.0", "jobStatus": "RUNNING",
        "jobSubmitTime": "2026-08-23 10:00:00", "jobStartTime": "",
        "JobNodeList": "", "owner": "alice",
        "HepJob_RealGroup": "juno", "HepJob_JobType": "container",
    }
    base.update(kw)
    return base


def test_job_from_raw_dict_preserves_fields():
    job = Job.model_validate(_raw_job())
    assert job.jobId == "1.0"
    assert job.jobStatus == "RUNNING"
    assert job.owner == "alice"
    assert job.HepJob_RealGroup == "juno"


def test_job_roundtrip_dict_keeps_original_keys():
    # 转回 dict 必须保留原始键名（前端契约依赖 jobId/JobNodeList 等驼峰键）
    raw = _raw_job(JobNodeList="slot1@node01")
    job = Job.model_validate(raw)
    out = job.model_dump()
    assert out["jobId"] == "1.0"
    assert out["JobNodeList"] == "slot1@node01"
    assert out["HepJob_RealGroup"] == "juno"


def test_job_tolerates_extra_fields():
    # 适配器可能返回额外字段（如 schedd、hold_reason），不能丢
    job = Job.model_validate(_raw_job(schedd="schedd-1", hold_reason="x"))
    out = job.model_dump()
    assert out.get("schedd") == "schedd-1"


def test_job_defaults_for_missing_optional():
    job = Job.model_validate({"jobId": "5.0", "jobStatus": "IDLE"})
    assert job.jobId == "5.0"
    assert job.owner == ""


def test_job_stats_zero_default():
    stats = JobStats()
    assert stats.total == 0
    assert stats.running == 0
    assert stats.model_dump() == {
        "total": 0, "running": 0, "idle": 0,
        "holding": 0, "completed": 0, "other": 0,
    }


def test_job_query_result_holds_jobs_and_flags():
    jobs = [Job.model_validate(_raw_job())]
    result = JobQueryResult(jobs=jobs, partial=True)
    assert len(result.jobs) == 1
    assert result.partial is True
    assert result.errors == []
