"""监控时长只来自授权范围内的真实样本聚合。"""

import pytest
import requests
from fastapi import FastAPI, Request
from pydantic import JsonValue

from backend.clusters.resolver import ClusterConfig
from backend.tap import router
from backend.tests.test_stream_http import serve


@pytest.mark.parametrize("scenario", ["multiple", "single", "empty", "failure", "invalid", "reversed", "missing"])
def test_duration_when_authorized_samples_are_aggregated(
    monkeypatch: pytest.MonkeyPatch, scenario: str,
) -> None:
    # 给定：两个授权 tag 与一个不允许查询的 tag；不同采集器的全局首末值由 TAP 聚合。
    config = ClusterConfig("c", "c", "condor", ["a", "b", "private"],
                           group_schedd_map={"physics": "a", "other": "b"})
    tap = FastAPI()
    calls: list[str] = []

    def raw(request: Request) -> JsonValue:
        assert request.query_params["size"] == "1"
        assert request.query_params["full_range"] == "true"
        collector = request.query_params["collector"]
        count = int(scenario != "empty" and collector == "cpumem")
        return {"code": 0, "data": {
            "records": [{"collector": collector}] if count else [],
            "pagination": {"total": count},
        }}

    def check(request: Request) -> JsonValue:
        assert request.query_params["cluster_name"] == "c"
        assert request.query_params["job_id"] == "j"
        tag = request.query_params["cluster_tag"]
        assert tag in {"a", "b"}
        calls.append(tag)
        if scenario == "failure" and tag == "b":
            return {"code": 502}
        first = "2026-09-01T10:00:00Z" if tag == "a" else "2026-09-01T17:00:00+08:00"
        last = "2026-09-01T11:00:00Z"
        if scenario == "single":
            first = last
        if scenario == "invalid":
            first = "not-a-time"
        if scenario == "reversed":
            first = "2026-09-02T00:00:00Z"
        time: JsonValue = {} if scenario == "missing" else {"first_seen": first, "last_seen": last, "duration_sec": 999999}
        return {"code": 0, "data": {"exists": True, "time": time}}

    tap.add_api_route("/data/raw", raw)
    tap.add_api_route("/data/check-job", check)
    with serve(tap) as url:
        monkeypatch.setenv("TAP_BASE_URL", url)
        # 当：实际 HTTP 客户端执行现有路由。
        result = router.tap_check_job_by_cluster(config, "j", ["physics", "other"])
    # 则：跨 tag 取最早与最晚之差，失败不得利用已成功 tag 的部分范围。
    assert result["code"] == 0
    time = result["data"]["time"]
    if scenario in {"multiple", "single"}:
        assert time["duration_sec"] == (7200 if scenario == "multiple" else 0)
        assert set(calls) == {"a", "b"}
    else:
        assert time == {}
    assert result["data"]["exists"] is (scenario != "empty")


def test_duration_when_transport_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    # 给定：真实 HTTP 客户端在请求边界发生超时。
    def timeout(*args: JsonValue, **kwargs: JsonValue) -> JsonValue:
        raise requests.Timeout()

    from backend.tap.monitoring_time import monitoring_time
    monkeypatch.setattr(requests, "get", timeout)
    # 当：请求采样时间范围。
    result = monitoring_time("c", "j", ["a"])
    # 则：不产生历史时间或时长。
    assert result == {}
