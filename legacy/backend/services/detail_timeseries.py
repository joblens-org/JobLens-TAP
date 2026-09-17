"""标量图的 ES 端聚合分支（阶段 1）。

对声明为可聚合的 output，向 TAP ``/data/timeseries/stream`` 发 ``agg=min`` 与
``agg=max`` 两次查询（interval 对齐图的桶宽），把聚合点合成为 raw 形态记录注入
既有管线：min/max 双流同 ts 到达同一 gauge，由 ``GaugeSeries`` 的桶内 min/max
累积自然形成包络。

空桶近似：TAP 对 ``min_doc_count=0`` 的空桶输出 0（未暴露 doc_count），两方向
均为 0 的桶按缺失丢弃——真实 0 值同样会被丢弃，属当前已知近似。

由 ``JOBLENS_STREAM_SCALAR_SOURCE=timeseries`` 启用；raw 分支保持默认不变。
"""
from collections.abc import AsyncGenerator, Sequence
from contextlib import aclosing
from dataclasses import dataclass, replace

from ..tap.stream_client import StreamClient, StreamQuery
from ..tap.stream_protocol import Done, DoneData, Error, Message, Meta, Ping, Records, StreamProtocolError
from .detail_collectors import BranchPlan


@dataclass(frozen=True, slots=True)
class AggregatableOutput:
    collector: str
    # TAP 别名 -> 合成的 summary 字段（cpumem）或连接字段（net）
    aliases: tuple[tuple[str, str], ...]


AGGREGATABLE_OUTPUTS: dict[str, AggregatableOutput] = {
    "job_cpu": AggregatableOutput("cpumem", (("cpu", "cpuPercent"),)),
    "job_mem": AggregatableOutput("cpumem", (("mem", "mem_rss_kb"),)),
    "job_net": AggregatableOutput("net", (("net_send_rate", "send_rate"), ("net_recv_rate", "recv_rate"))),
}


def aggregatable(output: str) -> AggregatableOutput | None:
    return AGGREGATABLE_OUTPUTS.get(output)


def _synthesize(
    spec: AggregatableOutput, cluster: str, records: Sequence[dict[str, object]]
) -> list[dict[str, object]]:
    grouped: dict[tuple[str, str], dict[str, float]] = {}
    for record in records:
        metric = str(record.get("metric", ""))
        label = str(record.get("label", ""))
        timestamp = str(record.get("timestamp", ""))
        value = record.get("value")
        if not timestamp or not isinstance(value, (int, float)):
            continue
        grouped.setdefault((label, timestamp), {})[metric] = float(value)
    synthesized: list[dict[str, object]] = []
    for (host, timestamp), values in grouped.items():
        if not values or all(value == 0 for value in values.values()):
            continue
        if spec.collector == "net":
            summary: dict[str, object] = {
                "connections": [
                    {field: values[alias] for alias, field in spec.aliases if alias in values}
                ]
            }
        else:
            summary = {field: values[alias] for alias, field in spec.aliases if alias in values}
        synthesized.append(
            {
                "collector": spec.collector,
                "time": timestamp,
                "host": host,
                "cluster": cluster,
                "data": {"summary": summary},
            }
        )
    return synthesized


async def _aggregated_records(
    client: StreamClient,
    query: StreamQuery,
    plan: BranchPlan,
    agg: str,
    scope: str,
    cluster: str,
    job: str,
) -> AsyncGenerator[list[dict[str, object]], None]:
    spec = AGGREGATABLE_OUTPUTS[plan.aggregated_outputs[0]]
    params = {
        "cluster": cluster,
        "job": job,
        "metric": ",".join(alias for alias, _ in spec.aliases),
        "interval": f"{plan.interval_ms}ms",
        "agg": agg,
        "by": "host",
        "from": plan.from_time,
        "to": plan.to_time,
    }
    branch = replace(
        query,
        params=tuple(sorted(params.items())),
        endpoint="/data/timeseries/stream",
        scope=f"{scope}:{agg}",
    )
    async with aclosing(client.messages(branch)) as messages:
        async for message in messages:
            if isinstance(message, Records):
                points = _synthesize(spec, cluster, message.data.records)
                if points:
                    yield points
            elif isinstance(message, Error):
                raise StreamProtocolError(message.data.kind)
            elif isinstance(message, (Meta, Ping)):
                continue
            elif isinstance(message, Done):
                if not message.data.complete or message.data.truncated:
                    raise StreamProtocolError("aggregated_incomplete")
                return


async def timeseries_messages(
    client: StreamClient,
    query: StreamQuery,
    plan: BranchPlan,
    *,
    branch_concurrency: int,
) -> AsyncGenerator[Message, None]:
    """min/max 双查询依次拉取并合成记录；末尾产出聚合 Done。

    顺序执行（单分支两查询各约 30ms）；并发化留待与分支并发统一调度时再做。
    """
    params = dict(query.params)
    cluster = params.get("cluster", "")
    job = params.get("job", "")
    if not plan.aggregated_outputs or plan.interval_ms <= 0 or not cluster or not job:
        raise StreamProtocolError("aggregated_plan_incomplete")
    scope = f"{plan.collector}:{plan.from_time}:{plan.to_time}"
    yield Meta(type="meta", data={"aggregated": True, "collector": plan.collector})
    returned = 0
    for agg in ("min", "max"):
        # aclosing 必需：被取消/提前关闭时内层 client.messages 的 cancel scope
        # 必须在同一任务内退出（否则 anyio 报 different-task RuntimeError）
        async with aclosing(
            _aggregated_records(client, query, plan, agg, scope, cluster, job)
        ) as aggregated:
            async for points in aggregated:
                returned += len(points)
                yield Records(type="records", data={"records": points, "returned": len(points)})
    yield Done(type="done", data=DoneData(returned=returned, complete=True, truncated=False, stop_reason="exhausted"))
