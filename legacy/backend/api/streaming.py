import json
from collections.abc import AsyncGenerator
from contextlib import aclosing
from datetime import datetime, timezone
from hashlib import sha256
from typing import Annotated, assert_never

import anyio
from fastapi import APIRouter, Depends, HTTPException, Query, Request
from pydantic import BaseModel, ConfigDict, Field, JsonValue

from ..clusters import resolver as cluster_resolver
from ..clusters.resolver import resolve_tags
from ..collectors.registry import COLLECTOR_REGISTRY
from ..tap.collector_selection import CollectorSelectionError, selected_collectors
from ..services.raw_collectors import current_raw_messages
from ..services.detail_protocol import PROTOCOL_VERSION
from ..services.detail_models import ChartRequest
from ..db.engine import get_db
from ..services import job_service
from ..services.stream_detail import DetailSelection, detail_stream, instant
from ..services.detail_aggregation import selected_detail_stream
from ..services.detail_query import raw_parameters
from ..tap.stream_config import StreamSettings
from ..services.stream_response import CheckedStreamResponse
from ..services.user_groups import _effective_user_groups
from ..share.service import is_token_valid
from ..tap.stream_budget import QueryIdentity
from ..tap.stream_client import StreamClient, StreamQuery, cache_key
from ..tap.stream_cursor import CursorError
from ..tap.stream_protocol import (
    Done,
    Error,
    Meta,
    Ping,
    Records,
    encode,
)
from .joblens import get_is_admin, get_username
from .relay import _parse_user_groups
from .stream_availability import router as availability_router
from .stream_body import continuation_cursor

router = APIRouter()
router.include_router(availability_router)


class DetailRequest(BaseModel):
    model_config = ConfigDict(frozen=True, extra="forbid")
    jobId: str
    cluster_name: str
    start_time: str
    end_time: str | None = None
    since: str | None = None
    sections: list[str] | None = None
    outputs: list[str] | None = None
    user_groups: list[str] | None = None
    target_username: str | None = None
    max_points: int | None = Field(default=None, ge=2, le=10000)
    # v2 图级请求体（todo #4）：存在时按图构造选择，顶层 sections/outputs 被
    # 忽略（每图 outputs 自带 section）；缺失时走下方 legacy 平铺兼容路径。
    charts: list[ChartRequest] | None = None


def routed_cluster(name: str, groups: list[str]) -> str:
    config = cluster_resolver.get_cluster_config(name)
    if config.type == "slurm":
        return name
    tags = resolve_tags(config, groups)
    if not tags:
        raise HTTPException(403, "no authorized cluster tags")
    return ",".join(f"{name}:{tag}" for tag in tags)


async def raw_stream(
    client: StreamClient, query: StreamQuery
) -> AsyncGenerator[bytes, None]:
    key = cache_key(query)
    cached = client.cache.get(key)
    if cached is not None:
        for chunk in cached:
            yield chunk
        return
    chunks: list[bytes] = []
    size = 0
    complete = False
    async with aclosing(current_raw_messages(client, query)) as messages:
        async for message in messages:
            match message:
                case Meta():
                    message = Meta(
                        type="meta", data={**message.data, "protocol_version": PROTOCOL_VERSION, "cursor_scope": client.cursor_scope}
                    )
                case Done():
                    complete = message.data.complete and not message.data.truncated
                    cursor = (
                        client.cursors.seal(message.data.cursor, query.scope)
                        if message.data.cursor and "," not in query.identity.cluster
                        else ""
                    )
                    message = message.model_copy(
                        update={
                            "data": message.data.model_copy(update={"cursor": cursor})
                        }
                    )
                case Records() | Error() | Ping():
                    pass
                case unreachable:
                    assert_never(unreachable)
            chunk = encode(message)
            size += len(chunk)
            if size <= 512 * 1024:
                chunks.append(chunk)
            else:
                chunks.clear()
            yield chunk
    if complete and size <= 512 * 1024:
        client.cache.put(key, tuple(chunks))


@router.get("/share/{token}/stream")
@router.post("/share/{token}/stream")
async def shared_stream(
    token: str,
    request: Request,
    from_time: Annotated[str | None, Query(alias="from")] = None,
    to_time: Annotated[str | None, Query(alias="to")] = None,
    collector: str | None = None,
    fields: str | None = None,
    max_records: Annotated[int, Query(gt=0, le=100000)] = 100000,
    cursor: Annotated[str | None, Depends(continuation_cursor)] = None,
) -> CheckedStreamResponse:
    row = await anyio.to_thread.run_sync(get_db().get_share_token_by_token, token)
    if row is None:
        raise HTTPException(404, "share token not found")
    if not is_token_valid(row):
        raise HTTPException(410, "share token expired or revoked")
    if bool(from_time) != bool(to_time):
        raise HTTPException(400, "from and to must be provided together")
    if from_time and to_time:
        try:
            valid_window = instant(from_time) < instant(to_time)
        except ValueError as exc:
            raise HTTPException(422, "invalid time window") from exc
        if not valid_window:
            raise HTTPException(422, "from must precede to")
    cluster = await anyio.to_thread.run_sync(
        routed_cluster,
        str(row["cluster_name"]),
        _parse_user_groups(row.get("user_groups")),
    )
    params = {
        "cluster": cluster,
        "job": str(row["job_id"]),
        "format": "ndjson",
        "flatten": "false",
        "page_size": "auto",  # TAP 按采集器推荐值协商（宽文档大页/窄文档小页）
        "max_records": str(max_records),
    }
    if from_time and to_time:
        params.update({"from": from_time, "to": to_time})
    else:
        params["full_range"] = "true"
    try:
        collectors = selected_collectors(collector)
    except CollectorSelectionError as exc:
        raise HTTPException(422, str(exc)) from exc
    params["collector"] = ",".join(collectors)
    if fields:
        params["fields"] = fields
    scope = sha256(
        json.dumps([token, params, row.get("user_groups")], sort_keys=True).encode()
    ).hexdigest()
    if cursor:
        if len(collectors) != 1:
            raise HTTPException(400, "cursor requires a single collector")
        if "," in cluster:
            raise HTTPException(400, "cursor requires a single cluster tag")
        try:
            params["cursor"] = request.app.state.tap_stream.cursors.open(cursor, scope)
        except CursorError as exc:
            raise HTTPException(400, "cursor expired or query scope changed") from exc
    identity = QueryIdentity(
        str(row.get("created_by") or sha256(token.encode()).hexdigest()),
        cluster,
        "agent",
    )
    return CheckedStreamResponse(
        raw_stream(
            request.app.state.tap_stream,
            StreamQuery(identity, tuple(sorted(params.items())), max_records, scope),
        )
    )


@router.post("/joblens/job_monitor_data/stream")
async def monitor_stream(
    body: DetailRequest,
    request: Request,
    username: Annotated[str, Depends(get_username)],
    is_admin: Annotated[bool, Depends(get_is_admin)],
) -> CheckedStreamResponse:
    if not username:
        raise HTTPException(401, "No valid session")
    end = body.end_time or datetime.now(timezone.utc).isoformat()
    try:
        valid_window = instant(body.start_time) < instant(end)
        if body.since:
            valid_window = valid_window and instant(body.start_time) <= instant(
                body.since
            ) <= instant(end)
    except ValueError as exc:
        raise HTTPException(422, "invalid time window") from exc
    if not valid_window:
        raise HTTPException(422, "invalid time window")
    groups = await anyio.to_thread.run_sync(
        _effective_user_groups,
        request,
        username,
        is_admin,
        body.target_username,
        body.user_groups,
    )
    owner = body.target_username if is_admin and body.target_username else username
    config = await anyio.to_thread.run_sync(
        cluster_resolver.get_cluster_config, body.cluster_name
    )
    if not await job_service.job_visible_to_user(
        config, owner, body.jobId, body.cluster_name, groups, ",".join(groups) or None
    ):
        raise HTTPException(403, "job is not visible")
    # ------------------------------------------------------------------
    # 图级请求体（v2，todo #4）与 legacy 兼容路径：
    # - charts 存在：逐图校验（重复 chart_id / 空 charts / 图窗口越界 → 422；
    #   outputs 已知性与图内时间窗由 ChartRequest 模型校验，失败 → 422），
    #   顶层 sections/outputs 被忽略，图窗口必须落在 [start_time, end_time] 内。
    # - charts 缺失：legacy 平铺 body（jobId/sections/outputs/max_points/since）
    #   映射为单个合成图（chart_id="default"），现有调用方与 v1 fixture 不变。
    # ------------------------------------------------------------------
    if body.charts is not None:
        if not body.charts:
            raise HTTPException(422, "empty charts")
        chart_ids = [chart.chart_id for chart in body.charts]
        if len(set(chart_ids)) != len(chart_ids):
            raise HTTPException(422, "duplicate chart_id")
        try:
            window_ok = all(
                instant(body.start_time) <= instant(chart.from_)
                and instant(chart.to) <= instant(end)
                for chart in body.charts
            )
        except ValueError as exc:
            raise HTTPException(422, "invalid time window") from exc
        if not window_ok:
            raise HTTPException(422, "chart window outside request window")
        outputs: dict[str, str] = {}
        for chart in body.charts:
            outputs.update(chart.outputs)
        charts = tuple(body.charts)
        window = (
            min(chart.from_ for chart in body.charts),
            max(chart.to for chart in body.charts),
        )
    else:
        outputs = {
            out["key"]: definition["section"]
            for definition in COLLECTOR_REGISTRY.values()
            for out in definition["outputs"]
        }
        if body.sections == [] or body.outputs == []:
            raise HTTPException(422, "empty selection")
        if body.sections:
            if set(body.sections) - set(outputs.values()):
                raise HTTPException(422, "unknown sections")
            outputs = {
                key: section for key, section in outputs.items() if section in body.sections
            }
        if body.outputs:
            if set(body.outputs) - outputs.keys():
                raise HTTPException(422, "unknown or excluded outputs")
            outputs = {
                key: section for key, section in outputs.items() if key in body.outputs
            }
        charts = (
            ChartRequest.model_validate(
                {
                    "chart_id": "default",
                    "outputs": dict(outputs),
                    "from": body.start_time,
                    "to": end,
                    "mode": "raw",
                }
            ),
        )
        window = (body.start_time, end)
    cluster = await anyio.to_thread.run_sync(routed_cluster, body.cluster_name, groups)
    params = {
        "cluster": cluster,
        "job": body.jobId,
        "format": "ndjson",
        "flatten": "false",
        "page_size": "auto",  # TAP 按采集器推荐值协商（宽文档大页/窄文档小页）
        "max_records": "10000",
        "from": window[0],
        "to": window[1],
    }
    params.update(raw_parameters(outputs, window, body.since))
    identity = QueryIdentity(username, cluster, "detail")
    selection = DetailSelection(
        outputs=outputs,
        max_points=body.max_points,
        since=body.since,
        charts=charts,
    )
    return CheckedStreamResponse(
        selected_detail_stream(
            request.app.state.tap_stream,
            StreamQuery(identity, tuple(sorted(params.items())), StreamSettings().detail_records),
            selection,
        )
    )
