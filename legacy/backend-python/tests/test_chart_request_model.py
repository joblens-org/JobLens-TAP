"""图级查询描述（ChartRequest）与 TAP 分支合并的契约测试（todo #4）。

覆盖三类断言：
1. ChartRequest 验证矩阵（mode 组合、桶宽/点数边界、outputs 已知性与 collector 组、时间窗）。
2. TAP 分支复用：相同 (collector, fields, from, to) 的图合并为一个上游分支；
   区间或字段集不同则拆分。分支数通过 plan_branches 描述符与 fake client 的
   messages() 打开次数双 seams 观察（可观察计数，非内部 mock 断言）。
3. legacy 平铺 body（jobId/sections/outputs/max_points/since）兼容：仍映射为
   单个合成图并正常出流（v1 fixture 语义不变，stale_state 防回退）。
"""
import json
from contextlib import asynccontextmanager

import anyio
import httpx
import pytest
from fastapi import FastAPI, Request
from pydantic import ValidationError
from starlette.responses import StreamingResponse

from backend.api.joblens import get_is_admin, get_username
from backend.api.streaming import router
from backend.clusters.resolver import ClusterConfig
from backend.db.engine import reset_db
from backend.services.detail_collectors import collector_messages, plan_branches
from backend.services.detail_models import ChartRequest, DetailSelection, instant
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery, stream_lifespan
from backend.tap.stream_protocol import Done, DoneData, Meta
from backend.tests.test_stream_http import serve


def _chart_body(chart_id: str, *, from_time: str = "2026-01-01T00:00:00Z", to: str = "2026-01-01T00:01:00Z", **overrides) -> dict:
    body = {
        "chart_id": chart_id,
        "outputs": {"job_cpu": "resources"},
        "metrics": ["job_cpu"],
        "from": from_time,
        "to": to,
        "mode": "auto",
        "bucket_width_ms": 1000,
        "target_points": 100,
    }
    return {**body, **overrides}


# ---------------------------------------------------------------------------
# 1. 模型验证矩阵
# ---------------------------------------------------------------------------


def test_chart_request_accepts_valid_auto_raw_bucket_variants() -> None:
    auto = ChartRequest.model_validate(_chart_body("a"))
    assert auto.mode == "auto" and auto.bucket_width_ms == 1000 and auto.target_points == 100
    # raw：不要求桶宽/点数；附带桶宽也必须被接受（不得改变 raw 行为，仅透传保存）
    raw = ChartRequest.model_validate(_chart_body("a", mode="raw", bucket_width_ms=None, target_points=None))
    assert raw.bucket_width_ms is None and raw.target_points is None
    raw_with_width = ChartRequest.model_validate(_chart_body("a", mode="raw"))
    assert raw_with_width.bucket_width_ms == 1000
    bucket = ChartRequest.model_validate(_chart_body("a", mode="bucket"))
    assert bucket.mode == "bucket"
    # metrics 是信息性字段：必须被接受并原样保留，不得被静默丢弃
    assert ChartRequest.model_validate(_chart_body("a", metrics=["job_cpu"])).metrics == ["job_cpu"]
    assert ChartRequest.model_validate(_chart_body("a", metrics=None)).metrics is None


def test_chart_request_from_alias_roundtrip() -> None:
    chart = ChartRequest.model_validate(_chart_body("a"))
    assert chart.from_ == "2026-01-01T00:00:00Z"
    assert chart.model_dump(by_alias=True)["from"] == "2026-01-01T00:00:00Z"
    # 字段名构造（内部调用）同样可用
    inside = ChartRequest(chart_id="a", outputs={"job_cpu": "resources"}, from_="2026-01-01T00:00:00Z", to="2026-01-01T00:01:00Z", mode="raw")
    assert inside.from_ == "2026-01-01T00:00:00Z"


@pytest.mark.parametrize("overrides", [
    # 桶宽必须为正（与 mode 无关：存在即校验）
    {"mode": "raw", "bucket_width_ms": 0},
    {"mode": "raw", "bucket_width_ms": -1000},
    {"mode": "bucket", "bucket_width_ms": 0},
    # target_points 边界 [2, 10000]
    {"mode": "raw", "target_points": 1},
    {"mode": "raw", "target_points": 0},
    {"mode": "raw", "target_points": 10001},
    # mode=bucket 必须带正桶宽
    {"mode": "bucket", "bucket_width_ms": None, "target_points": None},
    # mode=auto 要求桶宽与目标点数同时给出（后端需要两者才能判定）
    {"mode": "auto", "bucket_width_ms": None, "target_points": 100},
    {"mode": "auto", "bucket_width_ms": 1000, "target_points": None},
    # outputs 必须已知、非空、section 必须与 registry 反查一致
    {"mode": "raw", "outputs": {"invented": "resources"}},
    {"mode": "raw", "outputs": {"job_cpu": "not-a-section"}},
    {"mode": "raw", "outputs": {}},
    # 时间窗：倒挂/不可解析必须被拒（与现行 invalid time window 语义一致）
    {"mode": "raw", "from": "2026-01-01T00:01:00Z", "to": "2026-01-01T00:00:00Z"},
    {"mode": "raw", "from": "2026-01-01T00:00:00Z", "to": "2026-01-01T00:00:00Z"},
    {"mode": "raw", "from": "not-a-timestamp"},
])
def test_chart_request_rejects_malformed_input(overrides: dict) -> None:
    with pytest.raises(ValidationError):
        ChartRequest.model_validate(_chart_body("a", **overrides))


def test_chart_request_rejects_blank_chart_id() -> None:
    with pytest.raises(ValidationError):
        ChartRequest.model_validate(_chart_body("a", mode="raw") | {"chart_id": ""})


def test_chart_request_outputs_must_share_compatible_collector_group() -> None:
    # 同 collector 组（cpumem: job_cpu+job_mem / new_io_usage: job_io+job_io_latency）合法
    ChartRequest.model_validate(_chart_body("a", mode="raw", outputs={"job_cpu": "resources", "job_mem": "resources"}))
    ChartRequest.model_validate(_chart_body("a", mode="raw", outputs={"job_io": "fileio", "job_io_latency": "fileio"}))
    # 跨 collector 组合沿用 legacy 反查语义：允许（分支层按 collector 拆分），但 section 必须各自正确
    ChartRequest.model_validate(_chart_body("a", mode="raw", outputs={"job_cpu": "resources", "job_net": "network"}))


# ---------------------------------------------------------------------------
# 2. TAP 分支复用（seam 1：plan_branches 纯函数描述符）
# ---------------------------------------------------------------------------


def test_plan_branches_merges_identical_charts_into_one_branch() -> None:
    first = ChartRequest.model_validate(_chart_body("a", mode="raw"))
    second = ChartRequest.model_validate(_chart_body("b", mode="raw"))
    plans = plan_branches([first, second])
    assert len(plans) == 1
    assert plans[0].collector == "cpumem"
    assert plans[0].fields == ("summary.cpuPercent",)
    assert plans[0].chart_ids == ("a", "b")
    assert plans[0].from_time and plans[0].to_time == "2026-01-01T00:01:00Z"


def test_plan_branches_splits_by_range_and_merges_same_collector() -> None:
    first = ChartRequest.model_validate(_chart_body("a", mode="raw"))
    # 不同时间区间 → 两个分支
    other_range = ChartRequest.model_validate(_chart_body("b", mode="raw", to="2026-01-01T00:02:00Z"))
    assert len(plan_branches([first, other_range])) == 2
    # 同采集器同窗口不同 outputs → 合并为一个分支，字段取并集，记录扇出到两图
    other_outputs = ChartRequest.model_validate(_chart_body("b", mode="raw", outputs={"job_mem": "resources"}))
    plans = plan_branches([first, other_outputs])
    assert len(plans) == 1
    assert plans[0].collector == "cpumem"
    assert plans[0].fields == ("summary.cpuPercent", "summary.mem_rss_kb")
    assert plans[0].chart_ids == ("a", "b")


def test_plan_branches_applies_since_lookback_like_legacy_query() -> None:
    chart = ChartRequest.model_validate(_chart_body("a", mode="raw"))
    plans = plan_branches([chart], since="2026-01-01T00:00:30Z")
    assert len(plans) == 1
    # 与 raw_parameters 相同规则：from 下调 max(60s, since-lookback) → since-60s
    assert instant(plans[0].from_time) == pytest.approx(instant("2025-12-31T23:59:30Z"))
    assert plans[0].to_time == "2026-01-01T00:01:00Z"


def test_plan_branches_splits_one_chart_across_collectors() -> None:
    # 单图 outputs 跨 collector（cpu + net）→ 按 collector 拆为两个分支（TAP 单采集器约束）
    chart = ChartRequest.model_validate(_chart_body("a", mode="raw", outputs={"job_cpu": "resources", "job_net": "network"}))
    plans = plan_branches([chart])
    assert {plan.collector for plan in plans} == {"cpumem", "net"}
    assert all(plan.chart_ids == ("a",) for plan in plans)


# ---------------------------------------------------------------------------
# 2b. TAP 分支复用（seam 2：fake client 的 messages() 打开计数）
# ---------------------------------------------------------------------------


class CountingClient:
    """最小 StreamClient 替身：只记录 collector_messages 打开的上游分支参数。"""

    def __init__(self) -> None:
        self.opened: list[dict[str, str]] = []

    async def messages(self, query: StreamQuery):
        self.opened.append(dict(query.params))
        yield Meta(type="meta", data={})
        yield Done(type="done", data=DoneData(complete=True, truncated=False, stop_reason="exhausted", returned=0))


def _drain(client: CountingClient, selection: DetailSelection) -> list:
    query = StreamQuery(
        QueryIdentity("u", "c", "detail"),
        (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:01:00Z")),
    )

    async def consume() -> list:
        return [message async for message in collector_messages(client, query, selection)]

    return anyio.run(consume)


def test_collector_messages_opens_one_upstream_branch_for_identical_charts() -> None:
    charts = tuple(ChartRequest.model_validate(_chart_body(cid, mode="raw")) for cid in ("a", "b", "c"))
    client = CountingClient()
    pairs = _drain(client, DetailSelection(outputs={"job_cpu": "resources"}, charts=charts))
    # 可观察计数：上游分支只打开一次；首个 meta 带分支上下文、聚合 Done 无（plan=None）
    assert len(client.opened) == 1
    assert client.opened[0]["collector"] == "cpumem"
    assert client.opened[0]["fields"] == "data.summary.cpuPercent"
    assert [(plan.chart_ids if plan else None, message.type) for plan, message in pairs] == [
        (("a", "b", "c"), "meta"),
        (None, "done"),
    ]
    assert pairs[-1][1].data.complete is True


def test_collector_messages_opens_two_upstream_branches_for_distinct_charts() -> None:
    first = ChartRequest.model_validate(_chart_body("a", mode="raw"))
    second = ChartRequest.model_validate(_chart_body("b", mode="raw", to="2026-01-01T00:02:00Z"))
    client = CountingClient()
    _drain(client, DetailSelection(outputs={"job_cpu": "resources"}, charts=(first, second)))
    assert len(client.opened) == 2
    assert sorted(branch["to"] for branch in client.opened) == ["2026-01-01T00:01:00Z", "2026-01-01T00:02:00Z"]


def test_collector_messages_without_charts_falls_back_to_merged_outputs() -> None:
    # 防御路径：selection 未携带 charts（旧调用形态）时按 outputs+查询窗口构造单图分支，
    # 字段集为全部 selected outputs 的并集——与 v1 单分支行为一致。
    client = CountingClient()
    _drain(client, DetailSelection(outputs={"job_cpu": "resources", "job_mem": "resources"}))
    assert len(client.opened) == 1
    assert client.opened[0]["fields"] == "data.summary.cpuPercent,data.summary.mem_rss_kb"


# ---------------------------------------------------------------------------
# 3. HTTP 层：charts 请求体 + legacy 平铺 body 兼容
# ---------------------------------------------------------------------------


def _configure_streaming(monkeypatch: pytest.MonkeyPatch, tmp_path) -> None:
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "http.db"))
    reset_db()
    from backend.api import streaming

    monkeypatch.setattr(
        streaming.cluster_resolver,
        "get_cluster_config",
        lambda name: ClusterConfig(name=name, display_name=name, tags=["ops"], type="slurm"),
    )

    async def _visible(*args):
        return True

    monkeypatch.setattr(streaming.job_service, "job_visible_to_user", _visible)
    monkeypatch.setattr(streaming, "_effective_user_groups", lambda *args: [])
    return streaming


def _tap_app(hits: list[str]) -> FastAPI:
    tap = FastAPI()

    @tap.get("/data/raw/stream")
    async def raw(request: Request):
        hits.append(request.query_params.get("collector", ""))
        async def chunks():
            yield b'{"type":"meta","data":{}}\n'
            if request.query_params.get("collector") == "cpumem":
                yield b'{"type":"records","data":{"records":[{"collector":"cpumem","time":"2026-01-01T00:00:02Z","data":{"summary":{"cpuPercent":42}}},{"collector":"cpumem","time":"2026-01-01T00:00:01Z","data":{"summary":{"cpuPercent":10}}}],"returned":2}}\n'
                yield b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"done","returned":2}}\n'
                return
            yield b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"done","returned":0}}\n'
        return StreamingResponse(chunks(), media_type="application/x-ndjson")

    return tap


def _bff_app(tap_url: str) -> FastAPI:
    @asynccontextmanager
    async def lifespan(app: FastAPI):
        async with stream_lifespan(tap_url) as client:
            app.state.tap_stream = client
            yield

    app = FastAPI(lifespan=lifespan)
    app.dependency_overrides[get_username] = lambda: "alice"
    app.dependency_overrides[get_is_admin] = lambda: False
    app.include_router(router, prefix="/api/v2")
    return app


_LEGACY_BODY = {
    "jobId": "j",
    "cluster_name": "c",
    "start_time": "2026-01-01T00:00:00Z",
    "end_time": "2026-01-01T00:00:03Z",
    "outputs": ["job_cpu"],
    "max_points": 2,
}

_STREAM_PATH = "/api/v2/joblens/job_monitor_data/stream"


def test_monitor_stream_legacy_flat_body_still_streams_as_single_chart(tmp_path, monkeypatch) -> None:
    _configure_streaming(monkeypatch, tmp_path)
    hits: list[str] = []
    with serve(_tap_app(hits)) as tap_url, serve(_bff_app(tap_url)) as url:
        with httpx.Client(base_url=url, timeout=5) as client:
            frames = [json.loads(line) for line in client.post(_STREAM_PATH, json=_LEGACY_BODY).iter_lines()]
    assert frames[0]["type"] == "meta"
    assert frames[-1]["type"] == "done" and frames[-1]["data"]["complete"] is True
    cpu = [f for f in frames if f["type"] == "section" and f["data"]["output"] == "job_cpu"]
    assert {f["data"]["aggregation"] for f in cpu} == {"min", "max"}
    # legacy 单图 → 恰好一次上游 cpumem 分支
    assert hits.count("cpumem") == 1


def test_monitor_stream_accepts_charts_and_reuses_branch_for_identical_charts(tmp_path, monkeypatch) -> None:
    _configure_streaming(monkeypatch, tmp_path)
    hits: list[str] = []
    with serve(_tap_app(hits)) as tap_url, serve(_bff_app(tap_url)) as url:
        with httpx.Client(base_url=url, timeout=5) as client:
            body = {
                **_LEGACY_BODY,
                "charts": [
                    _chart_body("cpu-1", mode="auto", from_time="2026-01-01T00:00:00Z", to="2026-01-01T00:00:03Z"),
                    {"chart_id": "cpu-2", "outputs": {"job_cpu": "resources"}, "metrics": ["job_cpu"],
                     "from": "2026-01-01T00:00:00Z", "to": "2026-01-01T00:00:03Z",
                     "bucket_width_ms": 1000, "target_points": 50, "mode": "auto"},
                ],
            }
            frames = [json.loads(line) for line in client.post(_STREAM_PATH, json=body).iter_lines()]
            assert frames[-1]["type"] == "done" and frames[-1]["data"]["complete"] is True
            # 相同 collector/fields/区间 → TAP 只收到一次 cpumem 分支（可观察计数）
            assert hits.count("cpumem") == 1
            # 不同区间 → 两次分支
            hits.clear()
            body = {
                **_LEGACY_BODY,
                "charts": [
                    _chart_body("cpu-1", mode="auto", from_time="2026-01-01T00:00:00Z", to="2026-01-01T00:00:03Z"),
                    _chart_body("cpu-2", mode="auto", from_time="2026-01-01T00:00:00Z", to="2026-01-01T00:00:02Z"),
                ],
            }
            frames = [json.loads(line) for line in client.post(_STREAM_PATH, json=body).iter_lines()]
            assert frames[-1]["data"]["complete"] is True
            assert hits.count("cpumem") == 2


def test_monitor_stream_rejects_malformed_charts_at_api_layer(tmp_path, monkeypatch) -> None:
    _configure_streaming(monkeypatch, tmp_path)
    hits: list[str] = []
    with serve(_tap_app(hits)) as tap_url, serve(_bff_app(tap_url)) as url:
        with httpx.Client(base_url=url, timeout=5) as client:
            same = _chart_body("dup", mode="raw")
            cases = [
                # 重复 chart_id → 422
                {"charts": [same, dict(same)]},
                # 空 charts 列表 → 422
                {"charts": []},
                # 未知 output / 未知 section / 空 outputs → 422（模型校验）
                {"charts": [_chart_body("a", mode="raw", outputs={"invented": "resources"})]},
                {"charts": [_chart_body("a", mode="raw", outputs={"job_cpu": "wrong"})]},
                {"charts": [_chart_body("a", mode="raw", outputs={})]},
                # 图窗口倒挂 → 422（与现行 invalid time window 一致）
                {"charts": [_chart_body("a", mode="raw", from_time="2026-01-01T00:00:02Z", to="2026-01-01T00:00:01Z")]},
                # 图窗口超出顶层 [start_time, end_time] → 422
                {"charts": [_chart_body("a", mode="raw", from_time="2025-12-31T00:00:00Z", to="2026-01-01T00:00:01Z")]},
            ]
            for charts in cases:
                body = {**_LEGACY_BODY, **charts}
                assert client.post(_STREAM_PATH, json=body).status_code == 422, charts
            # 未打开任何上游分支（malformed_input 不触达 TAP）
            assert hits == []
