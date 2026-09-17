import pytest

from backend.clusters.resolver import ClusterConfig
from backend.services import collect_service
from backend.tap import router


@pytest.mark.parametrize("new_io_present", [False, True])
def test_cpu_history_skips_trigger_only_when_new_io_ready(monkeypatch, new_io_present):
    # 给定：CPU 与旧 IO 有历史，GPU 始终没有样本。
    config = ClusterConfig("c", "c", "condor", ["tag"], fallback_schedd="tag")
    monkeypatch.setattr(collect_service.cluster_resolver, "get_cluster_config", lambda name: config)
    queried = []
    triggered = []

    def raw(**params):
        name = params["collector"]
        queried.append(name)
        count = 7 if name in {"cpumem", "io"} or (name == "new_io_usage" and new_io_present) else 0
        return {"code": 0, "data": {"records": [{"collector": name}] if count else [],
                                     "pagination": {"total": count}}}

    monkeypatch.setattr(router, "tap_query_raw", raw)
    monkeypatch.setattr(router, "monitoring_time", lambda *args: {})
    monkeypatch.setattr(collect_service, "tap_trigger_collect",
                        lambda **params: triggered.append(params) or {"code": 0, "data": {}})
    # 当：仅调用本地服务，远端触发被替身截获。
    result = collect_service.trigger_collect("c", "1.0", [])
    # 则：新 IO 缺失必须触发，已有新 IO 不因可选 GPU 缺失重复触发。
    assert result["status"] == "200"
    assert "io" not in queried
    assert len(triggered) == (0 if new_io_present else 1)
    data = result["data"]
    assert isinstance(data, dict)
    if triggered:
        assert "new_io_usage_collector" in triggered[0]["collector"].split(",")
        assert "io_collector" not in triggered[0]["collector"].split(",")
        assert not data.get("already_monitoring", False)
    else:
        assert data["already_monitoring"] is True


@pytest.mark.parametrize("data", [
    {"records": [{"collector": "io"}], "pagination": {"total": 9}},
    {"records": [{"collector": "unknown"}], "pagination": {"total": 9}},
    {"records": [{}], "pagination": {"total": 9}},
    {"records": [], "pagination": {"total": 9}},
    {"records": [], "pagination": {"total": -1}},
    {"records": [], "pagination": {"total": "9"}},
    {"records": [], "pagination": {"total": True}},
    {"records": []},
    {},
])
def test_sync_presence_rejects_invalid_response(monkeypatch, data):
    # 给定：上游响应缺失、非法计数或错误采集器。
    config = ClusterConfig("c", "c", "slurm", ["tag"])
    monkeypatch.setattr(router, "tap_query_raw", lambda **params: {"code": 0, "data": data})
    # 当：同步检查存在性。
    result = router.tap_check_job_by_cluster(config, "j")
    # 则：失败不可伪装成成功存在或成功为空。
    assert result["code"] == 502
    assert not result.get("data", {}).get("exists", False)


@pytest.mark.parametrize("ready_tags", [[], ["a"], ["a", "b"]])
def test_readiness_requires_new_io_on_each_distinct_tag(monkeypatch, ready_tags):
    config = ClusterConfig("c", "c", "condor", ["a", "a", "b"])
    calls = []

    def raw(**params):
        calls.append((params["cluster"], params["collector"]))
        count = int(params["collector"] == "cpumem" or (
            params["collector"] == "new_io_usage" and params["cluster"].split(":")[1] in ready_tags))
        return {"code": 0, "data": {"records": [{"collector": params["collector"]}] if count else [],
                                    "pagination": {"total": count}}}

    monkeypatch.setattr(router, "tap_query_raw", raw)
    monkeypatch.setattr(router, "monitoring_time", lambda *args: {})
    result = router.tap_check_job_by_cluster(config, "j")
    assert result["data"]["exists"] is True
    assert result["data"]["new_io_ready"] is (len(ready_tags) == 2)
    assert len(calls) == len(set(calls)) == 10
