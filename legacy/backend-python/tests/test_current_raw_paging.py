import pytest
from typing import TypedDict, NotRequired

from backend.clusters.resolver import ClusterConfig
from backend.tap import router


class QueryParams(TypedDict):
    config: ClusterConfig
    cluster_name: str
    job: str
    collector: str
    size: NotRequired[int]


@pytest.mark.parametrize("size", [1, 2, 3])
def test_pages_cross_collector_boundary_without_drops(monkeypatch, size):
    # 给定：当前采集器各有不同数量的数据，旧 IO 不得被访问。
    calls = []
    rows = {"cpumem": [1, 2], "new_io_usage": [3, 4, 5]}

    def raw(**params):
        calls.append(params)
        source = rows[params["collector"]]
        start = int(params["cursor"] or 0)
        page = source[start:start + params["size"]]
        end = start + len(page)
        return {"code": 0, "data": {"records": [{"collector": params["collector"], "id": value} for value in page],
            "pagination": {"total": len(source), "has_more": end < len(source), "next_cursor": str(end)}}}

    monkeypatch.setattr(router, "tap_query_raw", raw)
    config = ClusterConfig("c", "c", "slurm", ["tag"])
    params: QueryParams = {"config": config, "cluster_name": "c", "job": "j", "collector": "cpumem,new_io_usage", "size": size}
    cursor = None
    observed = []
    # 当：沿每页游标消费到终点。
    for _ in range(10):
        result = router.tap_query_raw_by_cluster(**params, cursor=cursor)
        assert result["code"] == 0
        data = result["data"]
        observed.extend(row["id"] for row in data["records"])
        assert data["pagination"]["returned"] == len(data["records"])
        if not data["pagination"]["has_more"]:
            break
        cursor = data["pagination"]["next_cursor"]
    # 则：无丢失、重复或旧采集器，范围变更与损坏游标被拒绝。
    assert observed == [1, 2, 3, 4, 5]
    assert {call["collector"] for call in calls} == set(rows)
    changed: QueryParams = {**params, "job": "other"}
    assert router.tap_query_raw_by_cluster(**changed, cursor=cursor)["code"] == 400
    assert router.tap_query_raw_by_cluster(**params, cursor="expired")["code"] == 400
    assert isinstance(cursor, str)
    decoded = router.RawCollectorCursor.model_validate_json(cursor)
    expired = decoded.model_copy(update={"expires": 0}).model_dump_json()
    assert router.tap_query_raw_by_cluster(**params, cursor=expired)["code"] == 400


def test_stalled_upstream_cursor_is_error(monkeypatch):
    config = ClusterConfig("c", "c", "slurm", ["tag"])
    monkeypatch.setattr(router, "tap_query_raw", lambda **params: {"code": 0, "data": {
        "records": [], "pagination": {"has_more": True, "next_cursor": "same"}}})
    params: QueryParams = {"config": config, "cluster_name": "c", "job": "j", "collector": "new_io_usage"}
    first = router.tap_query_raw_by_cluster(**params)
    second = router.tap_query_raw_by_cluster(**params, cursor=first["data"]["pagination"]["next_cursor"])
    assert second["code"] == 502
