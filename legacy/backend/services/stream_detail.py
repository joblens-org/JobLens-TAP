"""v2 单遍详情管线（todo #6）：流式表示判定 + 每桶恰好一次输出。

取代 v1 DetailTransformer 的"每 records 批全量包络重发"（放大根因：138 KB
TAP 数据 → 12.15 MB / 641 帧）。核心结构：

- ``ChartPipeline``：每图一个（保留 todo #4 的图级扇出），单遍消费上游记录：
  - auto 模式流式前缀判定：去重时间轴位置数超过 target_points → 分桶并把
    已缓冲前缀转入桶暂存；前缀字节达到 ``StreamSettings.chart_buffer_bytes``
    → 整图锁定 raw（宽文档图无法靠时间分桶修复，锁定后不再切换分桶，
    超点数不报错）；上游 done 先于阈值 → raw。判定完成后前缀立即释放。
  - raw 路径：保留窗口相对包络部件（GaugeSeries/SparseDetailTree）+ 增量输出
    ——gauge 包络只发新完成桶的切片（首帧 replace、后续 merge；降序流中大于
    当前最小 index 的桶不会再收到样本，故切片值稳定），树发脏补丁；done 时发
    剩余切片与 final 补丁。不再有任何全量重发。raw 刻意用窗口相对桶（全窗口
    覆盖、桶数 = 目标点数一半），与分桶路径的 epoch 对齐桶互不替代；v1 的
    分桶部件（BucketTree/plan_buckets/downsample_tree）已随 todo #7 退役。
  - bucket 路径：样本按 epoch 桶暂存，上游 Done 时按 bucket_id 升序重放进
    ``ChartBucketAccumulator``，逐桶产出恰好一次的摘要。
  - 上游顺序契约：TAP 按时间全局降序送达（v1 的 raw_order 检查保留）。
    直方图 diff-then-sum 的窗口前驱在降序流中后到达，且图的多 collector
    分支共享时间窗（桶跨分支重叠），因此桶暂存必须保留到流结束才能升序
    重放——这是可证明的下界而非实现偷懒；暂存由 StateBudget 显式兜底
    （超限抛 detail_state_budget → 显式 error 帧，绝不静默丢数据）。
  - 直方图窗口前驱经 ``set_histogram_predecessor`` 注入（只建差分基线，
    不物化桶）；scalar/counter 的窗口外样本对桶内 min/max 无贡献，丢弃。
  - IOPS 前驱差分已删除（速率按源头已差分标量处理）：job_io 的
    read_iops/write_iops 叶子输出 null（键保留、不冒充 0——与 v1
    "iops_without_predecessor: null" 的缺前驱语义一致）。

- done 契约：complete = 无上游失败/截断；covered_until = 尾桶（桶终点超过
  查询 to）起点，无尾桶则 to——前端"回查跨度 ⊇ [covered_until, to]"依赖
  此语义（聚合层对各 cluster 分支取最早值）。

- v2 元数据（additive-only）：bucket section 帧携带 chart_id /
  representation / bucket_width_ms /（尾批）tail_incomplete；raw section 帧
  携带 chart_id / representation；done.resolution 增补 representation /
  bucket_width_ms / target_points（各图一致才填公共值），保留既有 method /
  max_points（已废弃，仅为契约红线保留）/ outputs 键。
"""
from collections.abc import AsyncGenerator, Sequence
from contextlib import aclosing
from dataclasses import dataclass, field
from datetime import datetime, timezone
import json
from typing import Literal, assert_never, final

from pydantic import JsonValue, TypeAdapter, ValidationError

from ..tap.stream_client import StreamClient, StreamQuery
from ..tap.stream_protocol import Done, Error, Meta, Ping, Records, StreamProtocolError
from ..tap.transforms import adapt_raw_to_monitor_data
from ..tap.stream_config import StreamSettings
from ..collectors.registry import COLLECTOR_REGISTRY
from .detail_buckets import BucketAxis, ChartBucketAccumulator, MetricSpec
# raw 表示仍消费的窗口相对包络部件（消费者：本模块 _RawLane；见模块 docstring）；
# v1 分桶部件 BucketTree/CounterSeries/HistogramSeries/plan_buckets 已退役。
from .detail_downsample import GaugeSeries, bucket_index, bucket_timestamps
from .detail_protocol import (
    META_BUCKET_WIDTH_MS,
    META_CHART_ID,
    META_REPRESENTATION,
    META_TAIL_INCOMPLETE,
    META_TARGET_POINTS,
    PROTOCOL_VERSION,
)
from .detail_frames import (
    FRAME_BYTES,
    DetailLimits,
    OutboundBudget,
    StateBudget,
    line as line,
    section_frames,
)
from .detail_sparse import SparseDetailTree
from .detail_packing import packed_sections
from .detail_models import (
    ChartRequest,
    RawPoint as RawPoint,
    DetailSelection as DetailSelection,
    instant,
)


# 批级记录校验：一条 TAP Records 消息一次 validate，替代逐记录 model_validate。
RAW_POINTS = TypeAdapter(list[RawPoint])

Representation = Literal["raw", "bucket"]


def _record_byte_shares(records: Sequence[dict[str, JsonValue]]) -> list[int]:
    """前缀字节锁的近似计量：按首末样本摊分整批。

    批内记录同源同构（同作业同采集器的一页），首末采样取代整批全量
    ``json.dumps``；guard 的阈值语义由精确字节改为近似字节（同一数量级）。
    """
    count = len(records)
    if count == 0:
        return []
    sample = len(
        json.dumps(records[0], ensure_ascii=False, separators=(",", ":")).encode()
    )
    if count > 1:
        sample = (sample + len(
            json.dumps(records[-1], ensure_ascii=False, separators=(",", ":")).encode()
        )) // 2
    return [sample] * count

# raw 路径的 gauge 叶子：分桶 min/max 包络（None = 匿名单值，如 cpu/mem）
_GAUGE_LEAVES: dict[str, tuple[str, ...] | None] = {
    "job_cpu": None,
    "job_mem": None,
    "job_net": ("send_rate", "recv_rate"),
    "job_io": ("read_speed", "write_speed", "read_iops", "write_iops"),
    "job_fsmeta": ("ops_rate",),
}

# bucket 路径的每 output 指标表（metric 名 → accumulator 的 MetricSpec 种类；
# 取值相对单记录 adapt 后 payload 的 value dict，gpu 特例读 summary/devices）。
_SCALAR_METRICS: dict[str, tuple[str, ...]] = {
    "job_cpu": ("job_cpu",),
    "job_mem": ("job_mem",),
    "job_net": ("send_rate", "recv_rate"),
    "job_io": ("read_speed", "write_speed", "read_iops", "write_iops"),
    "job_fsmeta": ("ops_rate",),
}
_COUNTER_METRICS: dict[str, tuple[str, ...]] = {
    "job_io": ("read_bytes_total", "write_bytes_total"),
    "job_fsmeta": ("ops_total",),
}
_HISTOGRAM_METRICS: dict[str, tuple[str, ...]] = {
    "job_io_latency": ("read_hist", "write_hist"),
}
_DETAIL_METRICS: dict[str, tuple[str, ...]] = {
    "job_io": ("fileIO", "fileMeta", "processes", "paths"),
    "job_fsmeta": ("ops", "processes"),
}
_GPU_SCALARS: tuple[str, ...] = (
    "gpu_count", "total_gpu_mem_bytes", "avg_gpu_util", "avg_sm_util",
    "avg_mem_bw_util", "avg_gpu_mem_bw_util", "total_mem_used_bytes",
)


def _collector_for(output: str) -> str:
    for name, definition in COLLECTOR_REGISTRY.items():
        if any(item["key"] == output for item in definition["outputs"]):
            return name
    return ""


def _specs_for(outputs: dict[str, str]) -> list[MetricSpec]:
    specs: list[MetricSpec] = []
    for output in outputs:
        for name in _SCALAR_METRICS.get(output, ()):
            specs.append(MetricSpec(name, "scalar"))
        for name in _COUNTER_METRICS.get(output, ()):
            specs.append(MetricSpec(name, "counter"))
        for name in _HISTOGRAM_METRICS.get(output, ()):
            specs.append(MetricSpec(name, "histogram"))
        for name in _DETAIL_METRICS.get(output, ()):
            specs.append(MetricSpec(name, "detail"))
        if output == "job_gpu":
            specs.extend(MetricSpec(name, "scalar") for name in _GPU_SCALARS)
            specs.append(MetricSpec("devices", "detail"))
        if output == "job_fsmeta":
            specs.append(MetricSpec("latency_hist", "histogram"))
    return specs


def _bucket_metric_order(outputs: dict[str, str]) -> dict[str, tuple[str, ...]]:
    """组帧时每 output 的指标顺序（与 _specs_for 的指标全集一致）。"""
    table: dict[str, tuple[str, ...]] = {}
    for output in outputs:
        names = [
            *_SCALAR_METRICS.get(output, ()),
            *_COUNTER_METRICS.get(output, ()),
            *_HISTOGRAM_METRICS.get(output, ()),
            *_DETAIL_METRICS.get(output, ()),
        ]
        if output == "job_gpu":
            names.extend(_GPU_SCALARS)
            names.append("devices")
        if output == "job_fsmeta":
            names.append("latency_hist")
        table[output] = tuple(names)
    return table


@dataclass(slots=True)
class _StageEntry:
    """bucket 路径的桶内延迟样本：流结束时按 (桶, ts) 升序重放进 accumulator。"""

    ts_ms: int
    kind: Literal["value", "histogram", "detail"]
    metric: str
    series: str = ""
    identity: str = ""
    number: float = 0.0
    row: tuple[float, ...] = ()
    snapshot: JsonValue = None
    # 入桶时的字节计量：随样本传给 accumulator.add_detail，避免重放时再次全量序列化
    size: int = 0


@dataclass(slots=True)
class _RawLane:
    """raw 路径的 v1 部件与增量发射脏集。

    gauges/trees 为 v1 部件（gauge 分桶 min/max 包络 + 稀疏树逐点补丁）。
    ``dirty``[entity] = 自上次 drain 以来 min/max 发生变化（新观察到或值更新）
    的桶下标；降序流中较新桶先到、较老桶后到，只有真正变化的桶进入本批切片，
    未变化桶绝不重发（消除 v1 每批全量包络放大）。收尾时按整张桶网格补发一次。
    """

    count: int
    gauges: dict[tuple[str, str, str, str], GaugeSeries] = field(default_factory=dict)
    trees: dict[tuple[str, str, str], SparseDetailTree] = field(default_factory=dict)
    opened: set[tuple[str, str, str, str]] = field(default_factory=set)
    dirty: dict[tuple[str, str, str], set[int]] = field(default_factory=dict)
    # 桶起点时间轴：start/end/count 整请求不变，首次发射时惰性构建一次并复用。
    # 旧实现每次 drain（TAP 每批）都重建 count 长 ISO 列表（count=5000 时
    # 4.28 ms/次 × 722 批 ≈ 3.1 s 纯重复计算）。
    timestamps: list[str] | None = None


@final
class ChartPipeline:
    """单图单遍管线：push 消费记录、drain 出批末增量帧、finish 收尾。"""

    def __init__(
        self,
        chart: ChartRequest,
        *,
        max_points: int | None,
        since: str | None,
        cluster: str,
    ) -> None:
        self.chart = chart
        self.settings = StreamSettings()
        self.start, self.end = instant(chart.from_), instant(chart.to)
        lower = self.start
        if since and instant(since) > lower:
            # legacy since 语义：since 之前样本不进入表示（仅作直方图前驱）
            lower = instant(since)
        self.lower = lower
        self.cluster = cluster
        self.last_seen: dict[tuple[str, str, str], float] = {}
        self.decided: Representation | None = (
            chart.mode if chart.mode in ("raw", "bucket") else None
        )
        self.positions: set[float] = set()
        self.prefix: list[tuple[RawPoint, dict[str, dict[str, JsonValue]]]] = []
        self.prefix_bytes = 0
        # raw 包络桶数：目标点数的一半（每桶 min+max 两点）。原 v1 plan_buckets
        # 已退役（todo #7）；窗口相对语义保留，见 detail_downsample 模块 docstring。
        count = max(1, (chart.target_points or max_points or 100) // 2)
        self.raw_lane = _RawLane(count=count)
        self.budget = StateBudget(DetailLimits(
            paths=self.settings.state_paths,
            cells=self.settings.state_cells,
            state_bytes=self.settings.state_bytes,
        ))
        self.budget.reserve(0, 0, count * 64)
        self.axis: BucketAxis | None = (
            BucketAxis(chart.bucket_width_ms) if chart.bucket_width_ms else None
        )
        self.accumulator: ChartBucketAccumulator | None = (
            ChartBucketAccumulator(self.axis, _specs_for(chart.outputs))
            if self.axis is not None
            else None
        )
        self.stage: dict[int, list[_StageEntry]] = {}
        self.hist_predecessors: dict[tuple[str, str], tuple[int, tuple[float, ...]]] = {}
        self.summaries: list[dict[str, JsonValue]] = []
        self.covered_until: str | None = None
        self.finished = False

    @property
    def chart_id(self) -> str:
        return self.chart.chart_id

    @property
    def representation(self) -> Representation | None:
        return self.decided

    @property
    def bucket_width_ms(self) -> int | None:
        return self.chart.bucket_width_ms

    @property
    def target_points(self) -> int | None:
        return self.chart.target_points

    # -- 记录入口 -----------------------------------------------------------

    def push(
        self,
        point: RawPoint,
        *,
        raw: dict[str, JsonValue] | None = None,
        byte_size: int | None = None,
    ) -> None:
        if self.finished:
            raise StreamProtocolError("chart_already_finished")
        if point.collector not in COLLECTOR_REGISTRY:
            raise StreamProtocolError("unknown_collector")
        identity = (point.collector, point.cluster, point.host)
        stamp = instant(point.time)
        previous = self.last_seen.get(identity)
        if previous is not None and stamp > previous:
            raise StreamProtocolError("raw_order")
        if previous == stamp:
            # 同 identity 同 ts 重复快照保留先到者（identity 去重，非差分）
            return
        self.last_seen[identity] = stamp
        if len(self.last_seen) > self.settings.entities:
            raise StreamProtocolError("entity_budget")
        # 调用方已持有 TAP 原始 dict 时直接喂适配层，省去一次 pydantic
        # model_dump + 重新校验的往返（校验已在批入口完成）。
        # 适配输出结构由各 transform 构造、输入已经过 RawPoint（data: JsonValue）
        # 批校验；逐记录再叠加 pydantic JsonValue 深校验实测约占本请求 CPU 15%，
        # 故直接采用适配结果（序列化阶段仍会暴露非法值）。
        source = raw if raw is not None else point.model_dump()
        payloads = adapt_raw_to_monitor_data({"data": {"records": [source]}})
        if stamp < self.lower:
            self._record_predecessors(payloads, stamp, point.host or "")
            return
        if self.decided is None:
            self._buffer_prefix(point, payloads, stamp, byte_size)
        elif self.decided == "raw":
            self._feed_raw(point, payloads, stamp)
        else:
            self._feed_stage(payloads, stamp, point.host or "")

    def push_aggregated(
        self,
        point: RawPoint,
        *,
        raw: dict[str, JsonValue] | None = None,
        byte_size: int | None = None,
    ) -> None:
        """聚合分支注入：min/max 双流同 ts 是同一桶的两个聚合方向，不做快照去重。

        聚合数据已是桶粒度，锁定 raw（GaugeSeries 的桶内 min/max 累积形成包络）。
        """
        if self.finished:
            raise StreamProtocolError("chart_already_finished")
        if point.collector not in COLLECTOR_REGISTRY:
            raise StreamProtocolError("unknown_collector")
        identity = (point.collector, point.cluster, point.host)
        previous = self.last_seen.get(identity)
        if previous is None and len(self.last_seen) >= self.settings.entities:
            raise StreamProtocolError("entity_budget")
        stamp = instant(point.time)
        if previous is None or stamp > previous:
            self.last_seen[identity] = stamp
        source = raw if raw is not None else point.model_dump()
        payloads = adapt_raw_to_monitor_data({"data": {"records": [source]}})
        if stamp < self.lower:
            return
        if self.decided is None:
            self.decided = "raw"
        if self.decided != "raw":
            raise StreamProtocolError("aggregated_requires_raw")
        self._feed_raw(point, payloads, stamp)

    def drain(self) -> list[bytes]:
        """批末输出：pending/bucket 无增量帧（分桶帧只在流结束产出一次）。"""
        if self.decided != "raw":
            return []
        return self._emit_raw(final=False)

    def finish(self) -> list[bytes]:
        if self.finished:
            return []
        self.finished = True
        if self.decided is None:
            self.decided = "raw"
        buffered, self.prefix = self.prefix, []
        self.prefix_bytes = 0
        self.positions = set()
        if self.decided == "raw":
            for point, payloads in buffered:
                self._feed_raw(point, payloads, instant(point.time))
            return self._emit_raw(final=True)
        for point, payloads in buffered:
            self._feed_stage(payloads, instant(point.time), point.host or "")
        return self._replay_stage()

    # -- 判定 ---------------------------------------------------------------

    def _buffer_prefix(
        self,
        point: RawPoint,
        payloads: dict[str, dict[str, JsonValue]],
        stamp: float,
        byte_size: int | None = None,
    ) -> None:
        self.positions.add(stamp)
        self.prefix.append((point, payloads))
        self.prefix_bytes += (
            byte_size if byte_size is not None else len(point.model_dump_json())
        )
        if len(self.positions) > (self.chart.target_points or 0):
            self.decided = "bucket"
        elif self.prefix_bytes >= self.settings.chart_buffer_bytes:
            # 字节锁：宽文档图锁定 raw（此后不再切换分桶，超点数不报错）
            self.decided = "raw"
        else:
            return
        buffered, self.prefix = self.prefix, []
        self.prefix_bytes = 0
        self.positions = set()
        if self.decided == "raw":
            for buffered_point, payloads in buffered:
                self._feed_raw(buffered_point, payloads, instant(buffered_point.time))
        else:
            for buffered_point, payloads in buffered:
                self._feed_stage(
                    payloads, instant(buffered_point.time), buffered_point.host or ""
                )

    # -- bucket 路径 ----------------------------------------------------------

    def _record_predecessors(
        self,
        payloads: dict[str, dict[str, JsonValue]],
        stamp: float,
        host: str,
    ) -> None:
        """窗口外样本：只提取直方图前驱（每流取最新），不物化任何桶。"""
        ts_ms = int(stamp * 1000)
        for output in self.chart.outputs:
            payload = payloads.get(output)
            if not payload:
                continue
            value = payload.get("value")
            if not isinstance(value, dict):
                continue
            for metric in _HISTOGRAM_METRICS.get(output, ()):
                rows = value.get(metric)
                # 空行（[[]]，采集器缺字段时的 adapt 形态）无前驱价值，跳过
                if (
                    isinstance(rows, list) and rows
                    and isinstance(rows[0], list) and rows[0]
                ):
                    self._store_predecessor(metric, host, ts_ms, rows[0])
            if output == "job_fsmeta":
                hists = value.get("latency_hist")
                if isinstance(hists, dict):
                    for op, rows in hists.items():
                        if (
                            isinstance(rows, list) and rows
                            and isinstance(rows[0], list) and rows[0]
                        ):
                            self._store_predecessor(
                                "latency_hist", f"{host}\0{op}", ts_ms, rows[0]
                            )

    def _store_predecessor(
        self, metric: str, series: str, ts_ms: int, row: list[JsonValue]
    ) -> None:
        try:
            cells = tuple(float(item) for item in row)
        except (TypeError, ValueError) as exc:
            raise StreamProtocolError("invalid_histogram_row") from exc
        key = (metric, series)
        current = self.hist_predecessors.get(key)
        if current is None or ts_ms > current[0]:
            self.hist_predecessors[key] = (ts_ms, cells)

    def _feed_stage(
        self, payloads: dict[str, dict[str, JsonValue]], stamp: float, host: str
    ) -> None:
        if self.axis is None or self.accumulator is None:
            raise StreamProtocolError("bucket_mode_requires_width")
        ts_ms = int(stamp * 1000)
        entries = self.stage.setdefault(self.axis.bucket_id(ts_ms), [])
        for output in self.chart.outputs:
            payload = payloads.get(output)
            # 空时间轴 = 该记录对此 output 无观测（其他 collector 的 adapt
            # 占位形态），与 v1 raw 路径同判：跳过而非注入空快照/空样本
            if not payload or not payload.get("timestamp"):
                continue
            value = payload.get("value")
            for metric in _SCALAR_METRICS.get(output, ()):
                number = self._scalar_leaf(value, output, metric)
                if number is not None:
                    self._stage(entries, ts_ms, "value", metric, number=number)
            for metric in _COUNTER_METRICS.get(output, ()):
                number = self._scalar_leaf(value, output, metric)
                if number is not None:
                    self._stage(entries, ts_ms, "value", metric, number=number)
            source = value if isinstance(value, dict) else None
            for metric in _HISTOGRAM_METRICS.get(output, ()):
                rows = source.get(metric) if source else None
                # 空行（[[]]，采集器缺字段时的 adapt 形态）按缺样本跳过，
                # 不冒充畸形输入
                if (
                    isinstance(rows, list) and rows
                    and isinstance(rows[0], list) and rows[0]
                ):
                    self._stage(
                        entries, ts_ms, "histogram", metric, series=host,
                        row=self._float_row(rows[0]),
                    )
            for metric in _DETAIL_METRICS.get(output, ()):
                snapshot = source.get(metric) if source else None
                if snapshot is not None:
                    self._stage(
                        entries, ts_ms, "detail", metric, identity="snapshot",
                        snapshot=snapshot,
                    )
            if output == "job_fsmeta" and source:
                hists = source.get("latency_hist")
                if isinstance(hists, dict):
                    for op, rows in hists.items():
                        if (
                            isinstance(rows, list) and rows
                            and isinstance(rows[0], list) and rows[0]
                        ):
                            self._stage(
                                entries, ts_ms, "histogram", "latency_hist",
                                series=f"{host}\0{op}", row=self._float_row(rows[0]),
                            )
            if output == "job_gpu":
                summary = payload.get("summary")
                if isinstance(summary, dict):
                    for metric in _GPU_SCALARS:
                        item = summary.get(metric)
                        if isinstance(item, (int, float)) and not isinstance(item, bool):
                            self._stage(entries, ts_ms, "value", metric, number=float(item))
                    devices = payload.get("devices")
                    if devices is not None:
                        self._stage(
                            entries, ts_ms, "detail", "devices", identity="snapshot",
                            snapshot=devices,
                        )

    def _stage(
        self,
        entries: list[_StageEntry],
        ts_ms: int,
        kind: Literal["value", "histogram", "detail"],
        metric: str,
        *,
        series: str = "",
        identity: str = "",
        number: float = 0.0,
        row: tuple[float, ...] = (),
        snapshot: JsonValue = None,
    ) -> None:
        if kind == "histogram":
            size = 64 + 8 * len(row)
        elif kind == "value":
            size = 32
        else:
            size = len(
                json.dumps(snapshot, ensure_ascii=False, separators=(",", ":")).encode()
            )
        self.budget.reserve(0, 1 if kind == "value" else 0, size)
        entries.append(
            _StageEntry(
                ts_ms=ts_ms, kind=kind, metric=metric, series=series,
                identity=identity, number=number, row=row, snapshot=snapshot,
                size=size,
            )
        )

    @staticmethod
    def _scalar_leaf(value: JsonValue, output: str, metric: str) -> float | None:
        """标量/计数器叶子的取值：cpu/mem 为匿名单值数组，其余在 value dict。"""
        if output in ("job_cpu", "job_mem"):
            if isinstance(value, list) and value and isinstance(value[0], (int, float)):
                return float(value[0])
            return None
        if isinstance(value, dict):
            series = value.get(metric)
            if (
                isinstance(series, list)
                and series
                and isinstance(series[0], (int, float))
                and not isinstance(series[0], bool)
            ):
                return float(series[0])
        return None

    @staticmethod
    def _float_row(row: list[JsonValue]) -> tuple[float, ...]:
        try:
            return tuple(float(item) for item in row)
        except (TypeError, ValueError) as exc:
            raise StreamProtocolError("invalid_histogram_row") from exc

    def _replay_stage(self) -> list[bytes]:
        """流结束：前驱注入 → 升序逐桶重放 → flush 尾桶 → 组帧（恰好一次）。"""
        if self.axis is None or self.accumulator is None:
            raise StreamProtocolError("bucket_mode_requires_width")
        for (metric, series), (ts_ms, row) in self.hist_predecessors.items():
            try:
                self.accumulator.set_histogram_predecessor(
                    metric, row, ts_ms, series=series
                )
            except ValueError as exc:
                raise StreamProtocolError("invalid_histogram_predecessor") from exc
        summaries: list[dict[str, JsonValue]] = []
        try:
            for bucket_id in sorted(self.stage):
                for entry in sorted(self.stage[bucket_id], key=lambda item: item.ts_ms):
                    summaries.extend(self._apply_entry(entry))
            summaries.extend(self.accumulator.flush())
        except ValueError as exc:
            raise StreamProtocolError("invalid_bucket_sample") from exc
        self.stage = {}
        self.hist_predecessors = {}
        self.summaries = summaries
        self._resolve_covered_until()
        return self._emit_bucket_frames(summaries)

    def _apply_entry(self, entry: _StageEntry) -> list[dict[str, JsonValue]]:
        assert self.accumulator is not None
        if entry.kind == "value":
            return self.accumulator.add_value(entry.ts_ms, entry.metric, entry.number)
        if entry.kind == "histogram":
            return self.accumulator.add_histogram(
                entry.ts_ms, entry.metric, entry.row, series=entry.series
            )
        return self.accumulator.add_detail(
            entry.ts_ms, entry.metric, entry.identity, entry.snapshot, size=entry.size
        )

    def _resolve_covered_until(self) -> None:
        assert self.axis is not None
        if not self.summaries:
            self.covered_until = self.chart.to
            return
        last = self.summaries[-1]
        bucket_start = int(last["bucket_start"])  # type: ignore[arg-type]
        bucket_end = bucket_start + self.axis.bucket_width_ms
        if bucket_end > int(self.end * 1000):
            # 尾桶：终点超过查询 to → 标记 incomplete，回查从桶起点重查替换
            last[META_TAIL_INCOMPLETE] = True
            last["incomplete"] = True
            self.covered_until = datetime.fromtimestamp(
                bucket_start / 1000, timezone.utc
            ).isoformat()
        else:
            self.covered_until = self.chart.to

    def _emit_bucket_frames(self, summaries: list[dict[str, JsonValue]]) -> list[bytes]:
        chunks: list[bytes] = []
        kinds = {
            spec.name: spec.kind
            for spec in (self.accumulator.specs.values() if self.accumulator else ())
        }
        stamps = [
            datetime.fromtimestamp(
                int(summary["bucket_start"]) / 1000, timezone.utc  # type: ignore[arg-type]
            ).isoformat()
            for summary in summaries
        ]
        for output, metrics in _bucket_metric_order(self.chart.outputs).items():
            columns: dict[str, list[JsonValue]] = {
                name: [
                    _bucket_leaf(_metric_of(summary, name), kinds.get(name, "scalar"))
                    for summary in summaries
                ]
                for name in metrics
            }
            # 行字节全表预计算一次：此前每切一批都从 start 重算到末尾，分批数为 k
            # 时总开销 O(n·k)，明细宽帧下退化为平方级。
            row_bytes = self._row_bytes(metrics, columns, len(stamps))
            batch_start = 0
            while batch_start < len(stamps):
                batch_end = self._grow_batch(row_bytes, batch_start)
                header: dict[str, JsonValue] = {
                    "output": output,
                    "section": self.chart.outputs[output],
                    "mode": "replace" if batch_start == 0 else "merge",
                    "entity": {
                        "collector": _collector_for(output),
                        "cluster": self.cluster,
                        "host": "",
                    },
                    "aggregation": "raw",
                    META_CHART_ID: self.chart.chart_id,
                    META_REPRESENTATION: "bucket",
                    META_BUCKET_WIDTH_MS: self.chart.bucket_width_ms,
                    "payload": {
                        "timestamp": stamps[batch_start:batch_end],
                        "value": {
                            name: columns[name][batch_start:batch_end]
                            for name in metrics
                            if any(
                                item is not None
                                for item in columns[name][batch_start:batch_end]
                            )
                        },
                    },
                }
                if batch_end == len(stamps) and summaries and bool(
                    summaries[batch_end - 1].get(META_TAIL_INCOMPLETE)
                ):
                    header[META_TAIL_INCOMPLETE] = True
                chunks.extend(section_frames(header))
                batch_start = batch_end
        return chunks

    @staticmethod
    def _row_bytes(
        metrics: tuple[str, ...],
        columns: dict[str, list[JsonValue]],
        total: int,
    ) -> list[int]:
        return [
            sum(
                len(json.dumps(columns[name][index], ensure_ascii=False, separators=(",", ":")))
                for name in metrics
            ) + 40
            for index in range(total)
        ]

    @staticmethod
    def _grow_batch(row_bytes: list[int], start: int) -> int:
        """从 start 起扩批到 FRAME_BYTES 预算内能容纳的最大排他终点（线性）。"""
        room = FRAME_BYTES - 16 * 1024
        total = len(row_bytes)
        if start >= total:
            return total
        used = row_bytes[start]
        end = start + 1
        while end < total and used + row_bytes[end] <= room:
            used += row_bytes[end]
            end += 1
        return end

    # -- raw 路径（v1 部件 + 增量发射） ---------------------------------------

    def _gauge_values(self, output: str, payload: dict[str, JsonValue]) -> dict[str, float]:
        if output in ("job_cpu", "job_mem"):
            value = payload.get("value")
            if isinstance(value, list) and value and isinstance(value[0], (int, float)):
                return {"": float(value[0])}
            return {}
        leaves = _GAUGE_LEAVES.get(output)
        value = payload.get("value")
        if not leaves or not isinstance(value, dict):
            return {}
        result: dict[str, float] = {}
        for leaf in leaves:
            series = value.get(leaf)
            if isinstance(series, list) and series and isinstance(series[0], (int, float)):
                result[leaf] = float(series[0])
        return result

    def _strip_gauges(self, output: str, payload: dict[str, JsonValue]) -> dict[str, JsonValue] | None:
        if output in ("job_cpu", "job_mem"):
            return None
        leaves = _GAUGE_LEAVES.get(output)
        if not leaves:
            return payload
        value = payload.get("value")
        if not isinstance(value, dict):
            return payload
        remaining = {key: item for key, item in value.items() if key not in leaves}
        if not remaining:
            return None
        return {**payload, "value": remaining}

    def _feed_raw(
        self,
        point: RawPoint,
        payloads: dict[str, dict[str, JsonValue]],
        stamp: float,
    ) -> None:
        lane = self.raw_lane
        for output in self.chart.outputs:
            payload = payloads.get(output)
            # 空时间轴 = 该记录对此 output 无观测（其他 collector 的 adapt
            # 占位形态），与 v1 raw 路径同判：跳过而非注入空快照
            if not payload or not payload.get("timestamp"):
                continue
            if output == "job_io" and point.collector == "new_io_usage":
                value = payload.get("value")
                if isinstance(value, dict):
                    # IOPS 前驱差分已删除：无 BFF 侧差分来源时该叶子为 null
                    # （键保留，不冒充 0；与 v1 缺前驱语义一致）
                    value["read_iops"] = [None]
                    value["write_iops"] = [None]
            gauges = self._gauge_values(output, payload)
            entity = (output, point.cluster, point.host)
            for leaf, gauge_value in gauges.items():
                key = (output, point.cluster, point.host, leaf)
                series = lane.gauges.get(key)
                if series is None:
                    self.budget.reserve(1, lane.count * 2, lane.count * 64)
                    series = GaugeSeries(self.start, self.end, lane.count)
                    lane.gauges[key] = series
                series.add(stamp, gauge_value)
                index = bucket_index(stamp, self.start, self.end, lane.count)
                lane.dirty.setdefault(entity, set()).add(index)
            non_gauge = self._strip_gauges(output, payload)
            if non_gauge is not None:
                tree = lane.trees.get(entity)
                if tree is None:
                    tree = SparseDetailTree((self.start, self.end), lane.count, self.budget)
                    lane.trees[entity] = tree
                tree.add(stamp, non_gauge)

    def _emit_raw(self, *, final: bool) -> list[bytes]:
        lane = self.raw_lane
        chunks: list[bytes] = []
        if lane.timestamps is None:
            lane.timestamps = list(bucket_timestamps(self.start, self.end, lane.count))
        timestamps = lane.timestamps
        groups: dict[tuple[str, str, str], dict[str, GaugeSeries]] = {}
        for (output, cluster, host, leaf), series in lane.gauges.items():
            groups.setdefault((output, cluster, host), {})[leaf] = series
        if final:
            # 收尾：每个实体补齐整张桶网格（首帧 replace、后续 merge），
            # 与稀疏树补丁共用同一时间轴。
            indices_by_entity = {
                entity: list(range(lane.count)) for entity in groups
            }
        else:
            # 批末：只发本批 min/max 发生变化的桶切片；未变化桶不重发。
            indices_by_entity = {
                entity: sorted(indices)
                for entity, indices in lane.dirty.items()
                if entity in groups and indices
            }
        lane.dirty = {}
        for entity, indices in indices_by_entity.items():
            leaves = groups[entity]
            output, cluster, host = entity
            stamps = [timestamps[index] for index in indices]
            # 每叶每次发射只构建一次 payload（min+max 同一次返回）；旧实现把
            # payload() 放进逐桶下标推导式，对每个下标重建整条 count 长数组，
            # 在 final=True（indices=range(count)）时退化为 O(count²)。
            built = {leaf: series.payload() for leaf, series in leaves.items()}
            single: dict[str, list[float | None]] | None = (
                next(iter(built.values())) if len(leaves) == 1 and "" in leaves else None
            )
            for agg in ("min", "max"):
                if single is not None:
                    payload_value: JsonValue = [single[agg][index] for index in indices]
                else:
                    payload_value = {
                        leaf: [series_payload[agg][index] for index in indices]
                        for leaf, series_payload in built.items()
                    }
                header: dict[str, JsonValue] = {
                    "output": output,
                    "section": self.chart.outputs[output],
                    "mode": (
                        "merge" if (output, cluster, host, agg) in lane.opened else "replace"
                    ),
                    "entity": {"collector": _collector_for(output), "cluster": cluster, "host": host},
                    "aggregation": agg,
                    META_CHART_ID: self.chart.chart_id,
                    META_REPRESENTATION: "raw",
                    "payload": {"timestamp": stamps, "value": payload_value},
                }
                lane.opened.add((output, cluster, host, agg))
                chunks.extend(section_frames(header))
        for tree_key, tree in lane.trees.items():
            output, cluster, host = tree_key
            header: dict[str, JsonValue] = {
                "output": output,
                "section": self.chart.outputs[output],
                "mode": "merge",
                "entity": {
                    "collector": _collector_for(output),
                    "cluster": cluster,
                    "host": host,
                },
                "aggregation": "raw",
                META_CHART_ID: self.chart.chart_id,
                META_REPRESENTATION: "raw",
            }
            chunks.extend(packed_sections(header, tree.patches(final=final)))
        return chunks


def _metric_of(summary: dict[str, JsonValue], name: str) -> JsonValue:
    metrics = summary.get("metrics")
    if isinstance(metrics, dict):
        return metrics.get(name)
    return None


def _bucket_leaf(raw: JsonValue, kind: str) -> JsonValue:
    """accumulator 摘要叶子 → 前端 bucket 载荷叶子。

    scalar/counter：{min,max} 原样（band 成对摘要，task-12 splitPairedBand 消费）。
    histogram：摘要 {value: 作业级行, series: {...}} → 作业级行（已按
    diff-then-sum 合并，前端二次差分会趋零，必须原样消费）。
    detail：摘要 {identity: snapshot} → 单快照（last-wins 单 identity）。
    """
    if raw is None:
        return None
    if kind == "histogram":
        if isinstance(raw, dict) and "value" in raw:
            return raw["value"]
        return None
    if kind == "detail":
        if isinstance(raw, dict) and raw:
            return next(iter(raw.values()))
        return None
    return raw


def _shared(values: set) -> JsonValue:
    return next(iter(values)) if len(values) == 1 else None


async def detail_stream(
    client: StreamClient, query: StreamQuery, selection: DetailSelection
) -> AsyncGenerator[bytes, None]:
    params = dict(query.params)
    # v2 图级扇出（todo #4 保留）：每图独立 ChartPipeline（独立表示判定与
    # covered_until），分支 records 按 BranchPlan.chart_ids 扇出；charts 为空
    # 的直调形态合成 legacy 单图（mode=raw，与 monitor_stream 的 legacy 路径
    # 一致）。
    if selection.charts:
        active = selection
        pipelines: dict[str, ChartPipeline] = {
            chart.chart_id: ChartPipeline(
                chart,
                max_points=selection.max_points,
                since=selection.since,
                cluster=params.get("cluster", ""),
            )
            for chart in selection.charts
        }
    else:
        # legacy 平铺 body 已由 API 层校验（含 registry section 反查）；
        # model_construct 避免对历史 section 别名（如 job_fsmeta→fsmeta）二次严格
        # 校验而误拒合成图（与 detail_collectors 的 fallback 同源）。外层
        # DetailSelection 同样 model_construct，否则嵌套 ChartRequest 会被重新校验。
        legacy_chart = ChartRequest.model_construct(
            chart_id="default",
            outputs=dict(selection.outputs),
            metrics=None,
            from_=params["from"],
            to=params["to"],
            bucket_width_ms=None,
            target_points=None,
            mode="raw",
        )
        active = DetailSelection.model_construct(
            outputs=dict(selection.outputs),
            max_points=selection.max_points,
            since=selection.since,
            charts=(legacy_chart,),
        )
        pipelines = {
            "default": ChartPipeline(
                legacy_chart,
                max_points=selection.max_points,
                since=selection.since,
                cluster=params.get("cluster", ""),
            )
        }
    budget = OutboundBudget()
    from .detail_collectors import collector_messages

    async with aclosing(collector_messages(client, query, active)) as messages:
        async for plan, message in messages:
            match message:
                case Meta():
                    # 内部 meta（被聚合层过滤，不上 wire）。v2 决策：
                    # iops_without_predecessor / predecessor_policy 随 IOPS
                    # 前驱差分一并移除（语义失效）。
                    yield line(
                        "meta",
                        {
                            "protocol_version": PROTOCOL_VERSION,
                            "from": active.since or params["from"],
                            "to": params["to"],
                            "histogram_mode": "cumulative",
                            "identity_schema": ["collector", "cluster", "host"],
                            "query_from": params["from"],
                        },
                    )
                case Records():
                    if plan is not None:
                        targets = [pipelines[cid] for cid in plan.chart_ids if cid in pipelines]
                    else:
                        targets = list(pipelines.values())
                    records = message.data.records
                    try:
                        points = RAW_POINTS.validate_python(records)
                    except ValidationError as exc:
                        raise StreamProtocolError("invalid_raw_record") from exc
                    if "cluster" in params:
                        override = params["cluster"]
                        points = [
                            point.model_copy(update={"cluster": override})
                            for point in points
                        ]
                    aggregated_branch = plan is not None and plan.source == "timeseries"
                    for raw, point, size in zip(records, points, _record_byte_shares(records)):
                        for pipeline in targets:
                            if aggregated_branch:
                                # 聚合点批量到达且已是桶粒度：跳过逐点增量帧，
                                # 由 finish 一次性输出完整包络（避免每点一帧）
                                pipeline.push_aggregated(point, raw=raw, byte_size=size)
                                continue
                            pipeline.push(point, raw=raw, byte_size=size)
                            for chunk in pipeline.drain():
                                yield budget.accept(chunk)
                case Done():
                    covered: list[str] = []
                    representations: set[str] = set()
                    widths: set[int] = set()
                    point_budgets: set[int] = set()
                    for pipeline in pipelines.values():
                        for chunk in pipeline.finish():
                            yield budget.accept(chunk)
                        if pipeline.covered_until is not None:
                            covered.append(pipeline.covered_until)
                        if pipeline.representation is not None:
                            representations.add(pipeline.representation)
                        if pipeline.bucket_width_ms is not None:
                            widths.add(pipeline.bucket_width_ms)
                        if pipeline.target_points is not None:
                            point_budgets.add(pipeline.target_points)
                    done = message.data.model_dump(mode="json")
                    done.pop("cursor", None)
                    done["resolution"] = {
                        "method": "time_bucket_minmax",
                        # max_points 已废弃（v1 全局点数），仅为 additive-only
                        # 契约红线保留；v2 消费者读 representation/target_points。
                        "max_points": selection.max_points,
                        "outputs": sorted(
                            {output for p in pipelines.values() for output in p.chart.outputs}
                        ),
                        META_REPRESENTATION: _shared(representations),
                        META_BUCKET_WIDTH_MS: _shared(widths),
                        META_TARGET_POINTS: _shared(point_budgets),
                    }
                    if message.data.complete and not message.data.truncated:
                        done["covered_until"] = min(covered, default=params["to"], key=instant)
                    yield line("done", done)
                case Error() | Ping():
                    pass
                case unreachable:
                    assert_never(unreachable)
