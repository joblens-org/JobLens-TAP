from collections.abc import AsyncGenerator
from contextlib import aclosing
from dataclasses import replace
from typing import ClassVar

import anyio
from pydantic import BaseModel, ConfigDict, JsonValue, ValidationError

from ..tap.stream_client import StreamClient, StreamQuery
from ..tap.stream_protocol import StreamProtocolError
from .stream_detail import DetailSelection, detail_stream, instant, line
from .detail_fields import FIELDS
from .detail_metadata import detail_metadata
from .detail_frames import OutboundBudget


class Envelope(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)
    type: str
    data: dict[str, JsonValue]


async def selected_detail_stream(client: StreamClient, query: StreamQuery, selection: DetailSelection) -> AsyncGenerator[bytes, None]:
    if not selection.outputs or selection.outputs.keys() - FIELDS.keys():
        raise StreamProtocolError("unsupported_or_empty_selection")
    if selection.max_points is not None and selection.max_points < 2:
        raise StreamProtocolError("minmax_requires_two_points")
    logical = replace(query, scope=selection.model_dump_json())
    budget = OutboundBudget()
    with client.reserve(logical) as reserved:
        with anyio.fail_after(client.total_timeout):
            try:
                yield budget.accept(line("meta", detail_metadata(client, reserved, selection)))
                returned = 0
                complete = True
                final: dict[str, JsonValue] = {}
                covered: list[str] = []
                for cluster in query.identity.cluster.split(","):
                    params = {**dict(reserved.params), "cluster": cluster}
                    branch = replace(reserved, params=tuple(sorted(params.items())))
                    async with aclosing(detail_stream(client, branch, selection)) as chunks:
                        async for chunk in chunks:
                            envelope = Envelope.model_validate_json(chunk)
                            if envelope.type == "done":
                                final = dict(envelope.data)
                                count = final.get("returned")
                                if isinstance(count, int):
                                    returned += count
                                complete = complete and final.get("complete") is True and final.get("truncated") is False
                                branch_covered = final.get("covered_until")
                                if complete and isinstance(branch_covered, str):
                                    covered.append(branch_covered)
                            elif envelope.type != "meta":
                                yield budget.accept(chunk)
                final.update({"returned": returned, "complete": complete, "truncated": not complete, "snapshot_atomic": False, "snapshot_scope": "per_branch_query_only", "stop_reason": "exhausted" if complete else "upstream_partial"})
                _ = final.pop("covered_until", None)
                if complete:
                    # v2 数据视界：分支（cluster tag）covered_until 的最小值——
                    # 任一分支存在尾桶时，回查必须覆盖 [最早尾桶起点, to]。
                    # 分支未报 covered_until（无尾桶）时按查询 to 计入最小值。
                    # 按 epoch 而非字典序比较：Z/+00:00 后缀混排时字典序不可靠。
                    fallback = dict(query.params)["to"]
                    final["covered_until"] = min(
                        covered + [fallback],
                        key=lambda stamp: instant(stamp),
                    )
                yield budget.accept(line("done", final))
            except ValidationError as exc:
                raise StreamProtocolError("invalid_aggregation") from exc
