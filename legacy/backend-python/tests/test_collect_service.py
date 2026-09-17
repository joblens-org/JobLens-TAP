"""collect_service.trigger_collect 的 best-effort 幂等语义测试。

契约（计划已固化）：pre-check 失败时不阻断采集（best-effort 幂等，非严格幂等）；
pre-check 成功且新 IO 已就绪时不重复触发。
"""
from __future__ import annotations

import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.clusters.resolver import ClusterConfig
from backend.services import collect_service


def _condor_config() -> ClusterConfig:
    return ClusterConfig(
        name="cluster-a",
        display_name="cluster-a",
        type="condor",
        tags=["tag1"],
        fallback_schedd="scheduler@host",
    )


def test_precheck_exception_still_triggers_collect(monkeypatch):
    monkeypatch.setattr(
        collect_service.cluster_resolver, "get_cluster_config", lambda name: _condor_config()
    )
    monkeypatch.setattr(collect_service, "trigger_string", lambda: "cpumem")

    def boom(**kwargs):
        raise RuntimeError("pre-check service down")

    monkeypatch.setattr(collect_service, "tap_check_job_by_cluster", boom)
    triggered: list[dict[str, str]] = []
    monkeypatch.setattr(
        collect_service,
        "tap_trigger_collect",
        lambda **kwargs: triggered.append(kwargs) or {"code": 0, "data": {"status": "success"}},
    )

    result = collect_service.trigger_collect("cluster-a", "1.0", [])

    assert result["status"] == "200"
    assert len(triggered) == 1


def test_already_monitoring_skips_trigger(monkeypatch):
    monkeypatch.setattr(
        collect_service.cluster_resolver, "get_cluster_config", lambda name: _condor_config()
    )
    monkeypatch.setattr(collect_service, "trigger_string", lambda: "cpumem")
    monkeypatch.setattr(
        collect_service,
        "tap_check_job_by_cluster",
        lambda **kwargs: {"code": 0, "data": {"exists": True, "new_io_ready": True, "time": {"duration_sec": 42}}},
    )
    triggered: list[dict[str, str]] = []
    monkeypatch.setattr(
        collect_service,
        "tap_trigger_collect",
        lambda **kwargs: triggered.append(kwargs) or {"code": 0, "data": {}},
    )

    result = collect_service.trigger_collect("cluster-a", "1.0", [])

    data = result["data"]
    assert isinstance(data, dict)
    assert data["already_monitoring"] is True
    assert triggered == []
