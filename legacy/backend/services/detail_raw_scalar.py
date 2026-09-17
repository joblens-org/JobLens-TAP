"""未接线旁支：raw 标量流，当前无生产调用点（仅测试与 detail_extrema 引用）。

按 detail-pipeline-performance todo #7 决策：不重写。发出 protocol_version 处已引用
``detail_protocol.PROTOCOL_VERSION``（v2），与 v2 契约一致，无需再同步常量。
"""
from collections.abc import AsyncGenerator
from contextlib import aclosing
from dataclasses import replace
from typing import assert_never

from pydantic import BaseModel, ConfigDict, JsonValue

from ..tap.stream_client import StreamClient, StreamQuery
from ..tap.stream_protocol import Done, Error, Meta, Ping, Records, StreamProtocolError
from .detail_extrema import AggregatePoint, Extrema
from .detail_protocol import PROTOCOL_VERSION
from .detail_query import raw_parameters
from .stream_detail import DetailSelection, RawPoint, instant, line


class Summary(BaseModel):
    model_config = ConfigDict(frozen=True, allow_inf_nan=False)
    cpuPercent: float | None = None
    mem_rss_kb: float | None = None


async def raw_scalar_stream(client: StreamClient, query: StreamQuery, selection: DetailSelection) -> AsyncGenerator[bytes, None]:
    params = dict(query.params)
    params.update(raw_parameters(selection.outputs, (params["from"], params["to"]), selection.since))
    query = replace(query, params=tuple(sorted(params.items())))
    states: dict[tuple[str, str], Extrema] = {}
    stats: dict[tuple[str, str], list[float]] = {}
    seen: dict[tuple[str, str], tuple[str, Summary]] = {}
    entities: set[tuple[str, str, str]] = set()
    start = selection.since or params["from"]
    async with aclosing(client.messages(query)) as messages:
        async for message in messages:
            match message:
                case Meta():
                    yield line("meta", {"protocol_version": PROTOCOL_VERSION, "from": start, "to": params["to"], "scalar_source": "bounded_raw", "zero_policy": "preserve_observed_skip_missing"})
                case Records():
                    for raw in message.data.records:
                        point = RawPoint.model_validate(raw).model_copy(update={"cluster": params["cluster"]})
                        if point.collector != "cpumem":
                            raise StreamProtocolError("unexpected_collector")
                        if instant(point.time) < instant(start):
                            continue
                        summary = Summary.model_validate(point.data.get("summary") or {})
                        identity = (point.cluster, point.host)
                        previous = seen.get(identity)
                        if previous and instant(point.time) > instant(previous[0]):
                            raise StreamProtocolError("raw_order")
                        if previous and instant(point.time) == instant(previous[0]):
                            # 与详情转换器一致，重复快照保留先到者，统计不重复计入。
                            continue
                        seen[identity] = (point.time, summary)
                        if len(seen) > client.settings.entities:
                            raise StreamProtocolError("entity_budget")
                        for output in selection.outputs:
                            value = summary.cpuPercent if output == "job_cpu" else summary.mem_rss_kb
                            if value is None:
                                continue
                            entities.add((point.cluster, point.host, output))
                            if len(entities) > client.settings.entities:
                                raise StreamProtocolError("entity_budget")
                            key = (point.cluster, output)
                            stat = stats.setdefault(key, [0, 0, value, value])
                            stat[0] += 1
                            stat[1] += value
                            stat[2], stat[3] = min(stat[2], value), max(stat[3], value)
                            for agg in ("min", "max"):
                                state = states.setdefault((point.cluster + "\0" + output, agg), Extrema((instant(start), instant(params["to"])), selection.max_points or 2))
                                state.add(AggregatePoint(metric=output, label=point.host, timestamp=point.time, value=value), agg)
                    for (combined, agg), state in states.items():
                        cluster, output = combined.split("\0")
                        for chunk in state.snapshots({"output": output, "section": selection.outputs[output], "cluster": cluster, "aggregation": agg, "resolution": {"method": "raw_bucket_" + agg, "timestamp_semantics": "sample_time"}}):
                            yield chunk
                case Done():
                    if message.data.complete and not message.data.truncated:
                        for (cluster, output), stat in stats.items():
                            scale = 1024 if output == "job_mem" else 1
                            exact: dict[str, JsonValue] = {"global_min": stat[2] * scale, "global_max": stat[3] * scale, "global_avg": stat[1] / stat[0] * scale}
                            yield line("section", {"output": output, "section": selection.outputs[output], "mode": "merge", "entity": {"collector": "cpumem", "cluster": cluster, "host": ""}, "statistics_only": True, "payload": {"timestamp": [], "value": [], "stats": exact, "stats_scope": "all_hosts", "stats_source": "complete_raw_query", "snapshot_atomic": True, "snapshot_scope": "single_tag_raw_query", "query_cluster": cluster}})
                    done = message.data.model_dump(mode="json")
                    done.pop("cursor", None)
                    done["resolution"] = {"method": "bounded_raw_minmax", "max_points": selection.max_points, "point_budget_scope": "per_cluster_host_output_min_plus_max"}
                    if message.data.complete and not message.data.truncated:
                        done["covered_until"] = params["to"]
                    yield line("done", done)
                case Error():
                    raise StreamProtocolError(message.data.kind)
                case Ping():
                    pass
                case unreachable:
                    assert_never(unreachable)
