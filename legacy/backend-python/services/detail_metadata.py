from pydantic import JsonValue

from ..tap.stream_client import StreamClient, StreamQuery
from .detail_protocol import META_BUCKET_WIDTH_MS, META_TARGET_POINTS, PROTOCOL_VERSION
from .stream_detail import DetailSelection


def detail_metadata(client: StreamClient, query: StreamQuery, selection: DetailSelection) -> dict[str, JsonValue]:
    params = dict(query.params)
    clusters: list[JsonValue] = list(query.identity.cluster.split(","))
    sources: dict[str, JsonValue] = {}
    for output in selection.outputs:
        scalar = output in {"job_cpu", "job_mem"}
        aggregated = scalar and selection.max_points is not None
        source = "bounded_raw" if aggregated and client.settings.scalar_source == "raw" else "timeseries" if aggregated else "raw"
        sources[output] = {"source": source, "zero_policy": "reject_ambiguous_zero" if source == "timeseries" else "preserve_observed_skip_missing" if scalar else "collector_native"}
    return {
        "protocol_version": PROTOCOL_VERSION, "from": selection.since or params["from"], "to": params["to"],
        "query_clusters": clusters,
        "identity_schema": ["collector", "cluster", "host"],
        "cluster_identity": "authorized_query_cluster_including_tag",
        "snapshot_atomic": False, "snapshot_scope": "per_branch_query_only",
        "sources": sources, "scalar_source": client.settings.scalar_source,
        "zero_policy": "per_output_sources", "histogram_mode": "cumulative",
        # v2 决策（todo #6）：IOPS 前驱差分已从详情发射路径移除（速率按源头已
        # 差分标量处理），iops_without_predecessor 描述的差分语义不复存在，故
        # 不再发出。前端 v1 zod（detailStream.ts metaDataV1）只 required
        # protocol_version/from/to，删除该键不破坏滚动兼容。
        # v2 additive（meta 时可知的请求派生字段）：
        # - target_points 即请求携带的目标点数（v1 全局 max_points）。
        # - bucket_width_ms：全部图携带同一桶宽时发出该公共值，否则 None 占位。
        # - representation 与 tail_incomplete 不在此发：二者由流式管线在表示
        #   判定/流结束路径决定，meta 时不可知（section/done 帧携带）。
        # - chart_id 是图级字段，仅在 section 帧上逐图发出。
        META_BUCKET_WIDTH_MS: _shared_bucket_width(selection),
        META_TARGET_POINTS: selection.max_points,
    }


def _shared_bucket_width(selection: DetailSelection) -> int | None:
    """各图桶宽一致时返回公共值（legacy 单图/统一桶宽请求），否则 None。"""
    widths = {
        chart.bucket_width_ms
        for chart in selection.charts
        if chart.bucket_width_ms is not None
    }
    if len(selection.charts) == 0 or len(widths) != 1:
        return None
    return next(iter(widths))
