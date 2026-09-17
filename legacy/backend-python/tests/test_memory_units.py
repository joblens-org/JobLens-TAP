"""内存适配统一输出字节，避免 KiB 被当成 bytes 展示。"""

from __future__ import annotations

import pytest

from backend.tap.transforms import (
    adapt_raw_to_monitor_data,
    adapt_timeseries_to_sectioned_data,
    build_sectioned_from_raw,
)


@pytest.mark.parametrize(
    ("kib", "expected_bytes"),
    [(1604524, 1643032576), (1024.5, 1049088), (0, 0), (None, None)],
)
@pytest.mark.parametrize("aggregated", [False, True])
def test_memory_is_bytes_in_both_response_shapes(
    kib: float | None, expected_bytes: float | None, aggregated: bool,
) -> None:
    # 给定：TAP 内存单位为 KiB，聚合可能产生小数或空桶。
    timestamp = "2026-09-11T13:10:15+0800"
    if aggregated:
        response = {"data": {"records": [
            {"metric": "mem", "timestamp": timestamp, "value": kib},
            {"metric": "cpu", "timestamp": timestamp, "value": 99.5},
        ]}}
        # 执行：通过聚合响应适配入口。
        result = adapt_timeseries_to_sectioned_data(response, ["resources"])
    else:
        response = {"data": {"records": [{
            "collector": "cpumem", "time": timestamp,
            "data": {"summary": {"mem_rss_kb": kib, "cpuPercent": 99.5}},
        }]}}
        # 执行：通过原始响应适配和分组入口。
        result = build_sectioned_from_raw(
            adapt_raw_to_monitor_data(response), ["resources"],
        )
    # 验证：顶层与分组均只换算一次，保留时间戳且不影响 CPU。
    assert result["job_mem"] == {"timestamp": [timestamp], "value": [expected_bytes]}
    assert result["sections"]["resources"]["job_mem"] == result["job_mem"]
    assert result["job_cpu"]["value"] == [99.5]
