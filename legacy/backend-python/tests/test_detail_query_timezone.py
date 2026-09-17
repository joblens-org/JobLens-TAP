"""查询时间端点须使用一致的 UTC 表示，且保持原瞬间与回看边界。"""

import pytest

from backend.services.detail_query import raw_parameters


@pytest.mark.parametrize(
    "window,expected",
    [
        (
            ("2026-09-13T00:30:00+08:00", "2026-09-12T13:30:00-04:00"),
            ("2026-09-12T16:30:00+00:00", "2026-09-12T17:30:00+00:00"),
        ),
        (
            ("2026-09-13T00:30:00+08:00", "2026-09-12T12:30:00-04:00"),
            ("2026-09-12T16:30:00+00:00", "2026-09-12T16:30:00+00:00"),
        ),
        (
            ("2026-09-12T16:30:00Z", "2026-09-12T17:30:00Z"),
            ("2026-09-12T16:30:00+00:00", "2026-09-12T17:30:00+00:00"),
        ),
    ],
    ids=["mixed-offsets-cross-date", "same-instant", "zulu"],
)
def test_raw_parameters_normalizes_both_endpoints_when_offsets_differ(
    window: tuple[str, str], expected: tuple[str, str]
) -> None:
    # 给定：带显式时区的窗口及独立计算的 UTC 期望。
    outputs = {"job_cpu": "resources"}
    # 当：构造 TAP 参数。
    params = raw_parameters(outputs, window, None)
    # 则：两个端点均规范化，未改变瞬间。
    assert (params["from"], params["to"]) == expected


@pytest.mark.parametrize(
    "since,expected_start",
    [
        ("2026-09-12T12:45:00-04:00", "2026-09-12T16:44:00+00:00"),
        ("2026-09-12T12:30:30-04:00", "2026-09-12T16:30:00+00:00"),
    ],
    ids=["lookback", "clamped-to-window"],
)
def test_raw_parameters_preserves_lookback_when_since_has_another_offset(
    since: str, expected_start: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    # 给定：固定回看预算，不受宿主环境覆盖影响。
    monkeypatch.setenv("JOBLENS_STREAM_LOOKBACK_SECONDS", "60")
    window = ("2026-09-13T00:30:00+08:00", "2026-09-13T01:30:00+08:00")
    # 当：构造增量参数。
    params = raw_parameters({"job_cpu": "resources"}, window, since)
    # 则：保留原有回看规则，结束端点也使用 UTC。
    assert (params["from"], params["to"]) == (
        expected_start, "2026-09-12T17:30:00+00:00"
    )
