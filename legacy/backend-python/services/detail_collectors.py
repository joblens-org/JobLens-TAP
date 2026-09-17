"""TAP 只接受单采集器；详情分支共享调用方的逻辑 lease 与预算。

v2 图级契约（todo #4）的分支复用：charts 中 (collector, fields, from, to)
解析结果相同的图合并为一个上游分支——合并字段集只查询一次，记录扇出到各图。
按图累加器属于 todo #6 的单遍管线；当前 v1 管线把分支记录整体透传（行为与
legacy 单图一致，本模块只做 plumbing）。
"""
from collections.abc import AsyncGenerator, Sequence
from contextlib import aclosing
from dataclasses import dataclass, replace
from datetime import datetime, timezone
from typing import assert_never

import anyio

from ..collectors.registry import COLLECTOR_REGISTRY
from ..tap.stream_client import StreamClient, StreamQuery
from ..tap.stream_config import StreamSettings
from ..tap.stream_protocol import (
    Done,
    DoneData,
    Error,
    Message,
    Meta,
    Ping,
    Records,
    StreamProtocolError,
)
from .detail_fields import FIELDS
from .detail_models import ChartRequest, DetailSelection, instant


@dataclass(frozen=True)
class BranchPlan:
    """单个上游 TAP 分支的描述符。

    source="raw"（默认）：字段并集合并的 raw 分支；
    source="timeseries"：标量图的 ES 端聚合分支，aggregated_outputs/interval_ms
    描述聚合请求形状（记录由 detail_timeseries 合成后注入既有管线）。

    可观察 seam：测试通过 plan_branches 的返回值断言实际分支数与归属
    （chart_ids 记录共享该分支的图），不依赖内部 mock。
    """

    collector: str
    fields: tuple[str, ...]
    from_time: str
    to_time: str
    chart_ids: tuple[str, ...]
    source: str = "raw"
    aggregated_outputs: tuple[str, ...] = ()
    interval_ms: int = 0


def _chart_collectors(outputs: dict[str, str]) -> dict[str, set[str]]:
    """outputs 按 collector 反查分组（沿用 detail_query.raw_parameters 的反查）。"""
    grouped: dict[str, set[str]] = {}
    for name, definition in COLLECTOR_REGISTRY.items():
        selected = outputs.keys() & {output["key"] for output in definition["outputs"]}
        if selected:
            grouped[name] = selected
    return grouped


def _aggregated_branch(
    chart: ChartRequest, since: str | None, settings: StreamSettings
) -> BranchPlan | None:
    """可聚合图（标量、单采集器、非 raw 模式、有桶宽）的聚合分支描述符。"""
    from .detail_timeseries import aggregatable

    if chart.mode == "raw" or not chart.bucket_width_ms:
        return None
    specs = [aggregatable(output) for output in chart.outputs]
    if not specs or any(spec is None for spec in specs):
        return None
    collectors = {spec.collector for spec in specs if spec is not None}
    if len(collectors) != 1:
        return None
    lower = instant(chart.from_)
    if since:
        lower = max(lower, instant(since) - settings.lookback_seconds)
    return BranchPlan(
        collector=collectors.pop(),
        fields=(),
        from_time=datetime.fromtimestamp(lower, timezone.utc).isoformat(),
        to_time=chart.to,
        chart_ids=(chart.chart_id,),
        source="timeseries",
        aggregated_outputs=tuple(chart.outputs),
        interval_ms=chart.bucket_width_ms,
    )


def plan_branches(
    charts: Sequence[ChartRequest], *, since: str | None = None
) -> tuple[BranchPlan, ...]:
    """把 charts 规划为去重后的上游分支序列。

    分支 key = (collector, from, to)：同一采集器同一窗口的图合并为一个分支，
    字段取并集只查询一次，记录扇出到各图（消除同采集器多图各拉一份数据的重复）。
    since 沿用 raw_parameters 的 lookback 规则下调分支 from（IOPS 前驱依赖，
    保持 legacy 行为）。输出顺序按 COLLECTOR_REGISTRY 顺序、同 collector 内按
    (from, to, fields) 排序——与 v1 单图分支顺序一致。
    """
    settings = StreamSettings()
    merged: dict[tuple[str, str, str], tuple[set[str], list[str]]] = {}
    aggregated: list[BranchPlan] = []
    for chart in charts:
        aggregated_plan = (
            _aggregated_branch(chart, since, settings)
            if settings.scalar_source == "timeseries"
            else None
        )
        if aggregated_plan is not None:
            aggregated.append(aggregated_plan)
            continue
        for collector, selected in _chart_collectors(chart.outputs).items():
            fields = {field for output in selected for field in FIELDS[output]}
            lower = instant(chart.from_)
            if since:
                lower = max(lower, instant(since) - settings.lookback_seconds)
            from_time = datetime.fromtimestamp(lower, timezone.utc).isoformat()
            key = (collector, from_time, chart.to)
            entry = merged.setdefault(key, (set(), []))
            entry[0].update(fields)
            entry[1].append(chart.chart_id)
    plans: list[BranchPlan] = []
    for collector in COLLECTOR_REGISTRY:
        entries = sorted(
            (tuple(sorted(fields)), from_time, to_time, chart_ids)
            for (col, from_time, to_time), (fields, chart_ids) in merged.items()
            if col == collector
        )
        plans.extend(
            BranchPlan(collector, fields, from_time, to_time, tuple(chart_ids))
            for fields, from_time, to_time, chart_ids in entries
        )
    plans.extend(aggregated)
    return tuple(plans)


async def collector_messages(
    client: StreamClient, query: StreamQuery, selection: DetailSelection
) -> AsyncGenerator[tuple[BranchPlan | None, Message], None]:
    """按计划有界并发消费上游分支，yield (分支描述符, 消息)。

    plan 携带该消息所属分支与扇出目标图（chart_ids）；聚合 Done 用 plan=None
    标记。消费者（detail_stream）据此把 records 扇出到各图的累加器。

    正确性依据（并发不变量）：每张图恰好映射到一个 collector 分支——
    ChartRequest.outputs 经 registry 反查的 collector 在 plan_branches 中
    唯一归组，故跨分支的消息交错不会打破任何按图累加器的单遍语义；同一
    分支内的记录顺序由该分支自身的生产者顺序保持。

    合并契约与串行时逐字一致：
    - 全局只 yield 第一条 meta（first wins），且在该 meta 之前不转发任何
      records，保证 wire 上 meta 先于 section；
    - 各分支 Done 汇总为末尾唯一的聚合 Done（returned 求和、complete 取与、
      failed_clusters 求并）；
    - 上游 Error 是终态：转成 StreamProtocolError 触发兄弟分支取消；
    - 调用方取消（abort / aclose）随任务组级联取消所有分支；各分支的
      lease / 字节 / 记录预算仍由 StreamClient.messages 逐分支记账。
    """
    params = dict(query.params)
    if selection.charts:
        plans = plan_branches(selection.charts, since=selection.since)
    elif selection.outputs:
        # 防御路径：selection 未携带 charts 的旧调用形态——按 outputs 与顶层
        # 查询窗口构造等价单图分支（字段集为全部 selected outputs 的并集），
        # 与 v1 单分支行为一致。model_construct 绕过校验：该窗口已由 API 层
        # 校验，仅作分支规划的数据载体。
        fallback = ChartRequest.model_construct(
            chart_id="default",
            outputs=dict(selection.outputs),
            from_=params.get("from", ""),
            to=params.get("to", ""),
            metrics=None,
            bucket_width_ms=None,
            target_points=None,
            mode="raw",
        )
        plans = plan_branches([fallback], since=selection.since)
    else:
        plans = ()
    settings = StreamSettings()
    send, recv = anyio.create_memory_object_stream(2)
    returned = 0
    complete = True
    failed: set[str] = set()
    seen_meta = False
    meta_ready = anyio.Event()
    first_error: list[BaseException] = []

    async def consume(
        plan: BranchPlan, semaphore: anyio.Semaphore, scope: anyio.CancelScope
    ) -> None:
        nonlocal returned, complete, seen_meta
        try:
            async with semaphore:
                if plan.source == "timeseries":
                    from .detail_timeseries import timeseries_messages

                    messages_stream = timeseries_messages(
                        client, query, plan,
                        branch_concurrency=settings.branch_concurrency,
                    )
                else:
                    branch = replace(query, params=tuple(sorted({
                        **params, "collector": plan.collector,
                        "fields": ",".join("data." + field for field in plan.fields),
                        "max_records": str(query.max_records),
                        "from": plan.from_time, "to": plan.to_time,
                    }.items())))
                    messages_stream = client.messages(branch)
                async with aclosing(messages_stream) as messages:
                    async for message in messages:
                        match message:
                            case Meta():
                                if not seen_meta:
                                    seen_meta = True
                                    await send.send((plan, message))
                                    meta_ready.set()
                            case Done():
                                returned += message.data.returned
                                complete = complete and message.data.complete and not message.data.truncated
                                failed.update(message.data.failed_clusters)
                            case Error():
                                raise StreamProtocolError(message.data.kind)
                            case Records() | Ping():
                                if not meta_ready.is_set():
                                    await meta_ready.wait()
                                await send.send((plan, message))
                            case unreachable:
                                assert_never(unreachable)
        except anyio.get_cancelled_exc_class():
            # 调用方取消 / 兄弟分支失败触发的取消：原样传播，不当作错误
            raise
        except BaseException as exc:
            # 只保留首个真实错误并取消兄弟分支；在任务组外统一重抛，
            # 避免并发失败被聚合成 ExceptionGroup 破坏串行时的单异常语义。
            if not first_error:
                first_error.append(exc)
            scope.cancel()

    async def run_branches() -> None:
        try:
            async with anyio.create_task_group() as tg:
                semaphore = anyio.Semaphore(settings.branch_concurrency)
                for plan in plans:
                    tg.start_soon(consume, plan, semaphore, tg.cancel_scope)
        finally:
            await send.aclose()

    closed_early = False
    async with anyio.create_task_group() as tg:
        tg.start_soon(run_branches)
        try:
            async with recv:
                async for item in recv:
                    yield item
        except GeneratorExit:
            # 消费者提前 aclose：GeneratorExit 必须在任务组块内消化掉。
            # 若让它从 yield 处穿透 TaskGroup.__aexit__，anyio 4.x 会把它当作
            # 未处理错误收进 _exceptions 并聚合成 BaseExceptionGroup（anyio
            # 3.7.1 不会，故仅 CI 复现）。这里改为按正常路径退出任务组，组外
            # return 对 async generator 是合法且干净的关闭。
            closed_early = True
        tg.cancel_scope.cancel()
    if closed_early:
        return
    if first_error:
        raise first_error[0]
    yield None, Done(type="done", data=DoneData(
        returned=returned, complete=complete, truncated=not complete,
        stop_reason="exhausted" if complete else "upstream_partial",
        failed_clusters=sorted(failed),
    ))
