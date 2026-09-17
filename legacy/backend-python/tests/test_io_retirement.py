"""旧 IO 不再构成任何可用采样。"""
from backend.collectors.registry import COLLECTOR_REGISTRY
from backend.tap.transforms import adapt_raw_to_monitor_data


def test_legacy_only_has_no_io_samples():
    # 前提：历史数据只有旧采集器。
    records = [{"collector": "io", "time": "2026-09-12T00:00:00Z",
                "data": {"summary": {"read_speed": 999}}}]
    # 操作：适配历史响应。
    result = adapt_raw_to_monitor_data({"data": {"records": records}})
    # 结果：不伪造新 IO 数据。
    assert result["job_io"]["timestamp"] == []


def test_registry_excludes_retired_collector():
    assert "io" not in COLLECTOR_REGISTRY
