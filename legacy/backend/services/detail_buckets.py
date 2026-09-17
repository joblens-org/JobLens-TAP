"""epoch 对齐的每图桶累加器（v2 分桶核心，todo #5）。

桶合并规则 —— 直方图形态判定为 CUMULATIVE（task-1 证据：
``.omo/evidence/task-1-detail-pipeline-performance.md``：eBPF map 自作业创建起单调
累加、用户态只读快照输出），由此 v2 桶合并 = diff-then-sum（先差分后求和）：

1. 按流差分：流身份 = ``(job, host)``（new_io_usage read/write 各一条）或
   ``(job, host, op_id)``（fs_metadata）。禁止跨 host/op 差分（eBPF map 每节点
   独立）；样本乱序到达时按时间戳排序后取相邻。本模块以显式 ``series`` 参数
   承载流身份（调用方组合 host 或 host+op_id），配对严格按键、绝不按数组位置。
2. 桶内合并：桶 k 的直方图 = 所有"较晚样本落在桶 k 内"的相邻对差分之和，
   telescoping 等价于 ``last_in_bucket_k − last_before_bucket_k``（实现取等价式，
   只需跨桶缓存每流最后一个样本）。
3. 负增量钳 0：计数器重置（map 重建/agent 重启）按 0 计，不传播负值（与前端
   ``diffCumulativeHist`` 的 reset 处理一致）。
4. 首桶处理（窗口内第一个桶，无更早桶的 last_before）：
   - 有窗口前驱样本（``set_histogram_predecessor`` 注入，TAP 向前多取一个样本）
     → 以其为基线，桶值完整；
   - 无前驱且桶内 ≥2 样本 → 基线 = 桶内第一个样本，桶值 = last − first
     （丢弃首样本之前的部分区间）；
   - 无前驱且桶内仅 1 样本 → 该流输出 null（区间不可观测，不冒充 0 也不冒充
     累积原值）。
5. 多流：各流桶直方图分别差分后逐元素 SUM 为作业级视图；单流缺失按 null 跳过。

计数器 min/max 的无损性：单调不减序列在桶内的 min/max = 桶内首/末观测值；与
相邻桶的 min/max 联立可重建任意跨桶增量，且 min ≤ max 恒成立——故累积计数器与
标量共用 min/max 语义而不丢失信息（也不输出 min/max 之外的派生统计）。

桶对齐：GLOBAL epoch 对齐 ``floor(ts_ms / bucket_width_ms)``，与查询窗口无关
（跨请求一致）。窗口相对分桶（``detail_downsample`` 的 start/end/count 语义）
被本模块取代，收编见 todo #7。本模块是纯累加器：无 I/O、不改 wire 形状。

有界性：观察到更大 bucket_id 即关闭全部更小桶 ⇒ 任意时刻至多一个开放桶，
留存状态 = O(每流基线 + 单桶内容)，与已输出桶数无关（``retained_cells`` /
``retained_bytes`` / ``series_count`` 可观测）。向已封存桶写入确定性抛
``ClosedBucketError``，绝不静默重开或重发（每桶摘要恰好输出一次）。
"""
from __future__ import annotations

import copy
import json
import math
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from types import MappingProxyType
from typing import Final, Literal, final

from pydantic import JsonValue

MetricKind = Literal["scalar", "counter", "histogram", "detail"]
HistogramMode = Literal["diff_then_sum", "sum"]
BucketSummary = dict[str, JsonValue]

_KINDS: Final[frozenset[str]] = frozenset({"scalar", "counter", "histogram", "detail"})
_MODES: Final[frozenset[str]] = frozenset({"diff_then_sum", "sum"})


class ClosedBucketError(ValueError):
    """向已封存桶写入或重复关闭（确定性拒绝，绝不静默重开/重发）。"""

    def __init__(self, bucket_id: int) -> None:
        self.bucket_id = bucket_id
        super().__init__(f"closed_bucket:{bucket_id}")


@final
@dataclass(frozen=True, slots=True)
class MetricSpec:
    """单指标的桶内合并种类。

    - ``scalar``：瞬时量 → 每桶 min/max。
    - ``counter``：累积计数器 → 每桶 min/max（单调序列下无损，见模块 docstring）。
    - ``histogram``：累积直方图 → 按 task-1 verdict 的 diff-then-sum（默认）；
      区间型直方图可用 ``sum`` 模式（桶内逐元素求和）作为替代。
    - ``detail``：嵌套明细（fileIO/processes/fileMeta/gpu devices/fsmeta ops）→
      桶内最后样本快照（last-wins：更晚 ts 覆盖、同 identity 同 ts 保留先到者，
      按 identity 替换而非追加）。
    """

    name: str
    kind: MetricKind
    histogram_mode: HistogramMode = "diff_then_sum"

    def __post_init__(self) -> None:
        if not self.name:
            raise ValueError("empty_metric_name")
        if self.kind not in _KINDS:
            raise ValueError(f"unknown_metric_kind:{self.kind}")
        if self.histogram_mode not in _MODES:
            raise ValueError(f"unknown_histogram_mode:{self.histogram_mode}")
        if self.kind != "histogram" and self.histogram_mode != "diff_then_sum":
            raise ValueError("histogram_mode_only_for_histogram")


@final
class BucketAxis:
    """全局 epoch 对齐的时间桶轴：bucket_id = floor(ts_ms / width)，与查询窗口无关。"""

    __slots__ = ("bucket_width_ms",)

    def __init__(self, bucket_width_ms: int) -> None:
        _require_int(bucket_width_ms, "bucket_width_ms")
        if bucket_width_ms <= 0:
            raise ValueError("bucket_width_ms_must_be_positive")
        self.bucket_width_ms = bucket_width_ms

    def bucket_id(self, ts_ms: int) -> int:
        _require_int(ts_ms, "ts_ms")
        return ts_ms // self.bucket_width_ms  # // 即 floor（负 ts 同样向下取整）

    def bucket_start(self, bucket_id: int) -> int:
        _require_int(bucket_id, "bucket_id")
        return bucket_id * self.bucket_width_ms


@final
class _HistCell:
    """桶内单条直方图流的状态：首/末样本 + 进入本桶前的基线（diff 模式），
    或桶内逐元素累加（sum 模式，``seen_ts`` 按 ts 去重防重复计数）。"""

    __slots__ = ("baseline", "first_row", "first_ts", "last_row", "last_ts", "seen_ts", "sum_row")

    def __init__(self, ts: int, row: tuple[float, ...], baseline: tuple[float, ...] | None, accumulate: bool) -> None:
        self.baseline = baseline
        self.first_ts, self.first_row = ts, row
        self.last_ts, self.last_row = ts, row
        self.sum_row: list[float] | None = list(row) if accumulate else None
        self.seen_ts: set[int] = {ts} if accumulate else set()


@final
class _OpenBucket:
    __slots__ = ("bucket_id", "details", "hists", "scalars")

    def __init__(self, bucket_id: int) -> None:
        self.bucket_id = bucket_id
        self.scalars: dict[str, tuple[float, float]] = {}
        self.hists: dict[str, dict[str, _HistCell]] = {}
        # metric -> identity -> (ts, 快照值, JSON 字节数)
        self.details: dict[str, dict[str, tuple[int, JsonValue, int]]] = {}


@final
class ChartBucketAccumulator:
    """按 (bucket_id, metric) 累加的单图桶状态机；每桶摘要恰好输出一次。

    桶关闭由"观察到更大 bucket_id"驱动（``add_*`` 返回其关闭并发出的摘要）或由
    流结束驱动（``flush``）；``close``/``tail`` 面向当前开放桶。空桶永不物化：
    无 add 即无输出。
    """

    def __init__(self, axis: BucketAxis, metrics: Sequence[MetricSpec]) -> None:
        specs: dict[str, MetricSpec] = {}
        for spec in metrics:
            if spec.name in specs:
                raise ValueError(f"duplicate_metric:{spec.name}")
            specs[spec.name] = spec
        if not specs:
            raise ValueError("empty_metrics")
        self.axis = axis
        self.specs: Mapping[str, MetricSpec] = MappingProxyType(specs)
        self._open: _OpenBucket | None = None
        self._max_seen: int | None = None
        # (metric, series) -> 该流最后一个样本（跨桶留存的差分基线来源）
        self._series_last: dict[tuple[str, str], tuple[int, tuple[float, ...]]] = {}

    @property
    def open_bucket_id(self) -> int | None:
        return None if self._open is None else self._open.bucket_id

    # -- 样本入口 ------------------------------------------------------------

    def add_value(self, ts_ms: int, metric: str, value: float) -> list[BucketSummary]:
        """标量/计数器样本入桶（计数器同为 min/max，见模块 docstring 的无损性论证）。"""
        self._spec(metric, ("scalar", "counter"))
        number = _finite_number(value)
        closed, bucket = self._route(ts_ms)
        low, high = bucket.scalars.get(metric, (number, number))
        bucket.scalars[metric] = (min(low, number), max(high, number))
        return closed

    def add_histogram(self, ts_ms: int, metric: str, row: Sequence[float], *, series: str = "") -> list[BucketSummary]:
        """累积直方图样本入桶；series = 流身份（host / host+op_id），按键配对差分。"""
        spec = self._spec(metric, ("histogram",))
        cells = _validate_row(row)
        key = (metric, series)
        last = self._series_last.get(key)
        if last is not None and ts_ms != last[0] and len(last[1]) != len(cells):
            raise ValueError("histogram_row_width_mismatch")
        closed, bucket = self._route(ts_ms)
        if last is not None and ts_ms == last[0]:
            return closed  # 同流同 ts 重复快照：保留先到者（identity 去重，非差分）
        cell = bucket.hists.get(metric, {}).get(series)
        if cell is None:
            baseline = last[1] if last is not None else None
            cell = _HistCell(ts_ms, cells, baseline, accumulate=spec.histogram_mode == "sum")
            bucket.hists.setdefault(metric, {})[series] = cell
        else:
            if ts_ms < cell.first_ts:
                cell.first_ts, cell.first_row = ts_ms, cells  # 桶内乱序：更早样本成为 first
            if ts_ms > cell.last_ts:
                cell.last_ts, cell.last_row = ts_ms, cells
            if cell.sum_row is not None:
                if ts_ms in cell.seen_ts:
                    return closed  # sum 模式按 ts 去重：重复样本不得重复计数
                cell.seen_ts.add(ts_ms)
                cell.sum_row = [total + item for total, item in zip(cell.sum_row, cells)]
        if last is None or ts_ms > last[0]:
            self._series_last[key] = (ts_ms, cells)
        return closed

    def set_histogram_predecessor(self, metric: str, row: Sequence[float], ts_ms: int, *, series: str = "") -> None:
        """注入窗口前驱样本（桶起点之前该流最后一个累积快照，verdict 规则 4a）。

        只建立差分基线、不物化任何桶；ts 必须早于当前开放桶起点；同一流已有
        等晚或更晚的样本/前驱时忽略更早注入（last_before 语义）。仅在默认
        diff_then_sum 模式下可用。
        """
        spec = self._spec(metric, ("histogram",))
        if spec.histogram_mode != "diff_then_sum":
            raise ValueError("predecessor_requires_diff_then_sum")
        cells = _validate_row(row)
        _require_int(ts_ms, "ts_ms")
        if self._open is not None and ts_ms >= self.axis.bucket_start(self._open.bucket_id):
            raise ValueError("predecessor_must_precede_open_bucket")
        key = (metric, series)
        last = self._series_last.get(key)
        if last is not None and ts_ms <= last[0]:
            return
        if last is not None and len(last[1]) != len(cells):
            raise ValueError("histogram_row_width_mismatch")
        self._series_last[key] = (ts_ms, cells)

    def add_detail(self, ts_ms: int, metric: str, identity: str, value: JsonValue, *, size: int | None = None) -> list[BucketSummary]:
        """嵌套明细样本：桶内按 identity 替换式快照（更晚 ts 覆盖、同 ts 保留先到者）。"""
        self._spec(metric, ("detail",))
        if size is None:
            try:
                size = len(json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8"))
            except (TypeError, ValueError) as exc:
                raise ValueError("detail_value_not_json") from exc
        closed, bucket = self._route(ts_ms)
        entries = bucket.details.setdefault(metric, {})
        current = entries.get(identity)
        if current is None or ts_ms > current[0]:
            # 快照整体替换（非追加）：即"同 identity 重复不重复计数"的保证。
            # 直接转移入桶引用（调用方在重放后即清空 stage 且下游只读），
            # 不再深拷贝整棵文件树。
            entries[identity] = (ts_ms, value, size)
        return closed

    # -- 桶生命周期 ------------------------------------------------------------

    def close(self, bucket_id: int) -> BucketSummary:
        """关闭开放桶并返回最终摘要（incomplete=False）；之后再写该桶必抛错。"""
        bucket = self._open_bucket_for(bucket_id)
        self._open = None
        return self._emit(bucket, incomplete=False)

    def tail(self, bucket_id: int) -> BucketSummary:
        """返回开放桶的当前摘要（incomplete=True），不关闭；后续 close() 输出覆盖之。"""
        bucket = self._open_bucket_for(bucket_id)
        # 深拷贝隔离内部状态：调用方修改返回值不得影响之后的 close() 输出
        return copy.deepcopy(self._emit(bucket, incomplete=True))

    def flush(self) -> list[BucketSummary]:
        """流结束：关闭开放桶（若有）并返回其摘要（恰好 0 或 1 条）。"""
        if self._open is None:
            return []
        bucket = self._open
        self._open = None
        return [self._emit(bucket, incomplete=False)]

    # -- 留存可观测性（有界性） --------------------------------------------------

    def series_count(self) -> int:
        """已建立差分基线的直方图流数（跨桶留存的每流状态数，不随桶数增长）。"""
        return len(self._series_last)

    def retained_cells(self) -> int:
        """当前留存的数值单元数：每流基线行 + 开放桶内容（与已输出桶数无关）。"""
        total = sum(len(row) for _, row in self._series_last.values())
        if self._open is not None:
            total += 2 * len(self._open.scalars)
            for by_series in self._open.hists.values():
                for cell in by_series.values():
                    total += len(cell.first_row) + len(cell.last_row)
                    if cell.sum_row is not None:
                        total += len(cell.sum_row)
        return total

    def retained_bytes(self) -> int:
        """当前留存状态的字节估计：直方图行按 8B/元素 + 每行 64B 开销；detail 按 JSON 字节数。"""
        total = sum(64 + 8 * len(row) for _, row in self._series_last.values())
        if self._open is not None:
            total += 16 * len(self._open.scalars)
            for by_series in self._open.hists.values():
                for cell in by_series.values():
                    total += (64 + 8 * len(cell.first_row)) + (64 + 8 * len(cell.last_row))
                    if cell.sum_row is not None:
                        total += 64 + 8 * len(cell.sum_row)
            for entries in self._open.details.values():
                total += sum(size for _, _, size in entries.values())
        return total

    # -- 内部 ------------------------------------------------------------

    def _spec(self, metric: str, kinds: tuple[str, ...]) -> MetricSpec:
        spec = self.specs.get(metric)
        if spec is None:
            raise ValueError(f"unknown_metric:{metric}")
        if spec.kind not in kinds:
            raise ValueError(f"metric_kind_mismatch:{metric}:{spec.kind}")
        return spec

    def _route(self, ts_ms: int) -> tuple[list[BucketSummary], _OpenBucket]:
        """封存检查（更旧桶确定性拒绝）→ 越桶关闭 → 取/建开放桶。"""
        bucket_id = self.axis.bucket_id(ts_ms)
        # 封存不变式：有开放桶 O ⇒ id<O 封存；无开放桶 ⇒ id≤max_seen 封存（防重开）
        sealed_below = (
            self._open.bucket_id if self._open is not None
            else self._max_seen + 1 if self._max_seen is not None
            else None
        )
        if sealed_below is not None and bucket_id < sealed_below:
            raise ClosedBucketError(bucket_id)
        closed: list[BucketSummary] = []
        if self._open is not None and bucket_id > self._open.bucket_id:
            closed.append(self._emit(self._open, incomplete=False))
            self._open = None
        if self._open is None:
            self._open = _OpenBucket(bucket_id)
        if self._max_seen is None or bucket_id > self._max_seen:
            self._max_seen = bucket_id
        return closed, self._open

    def _open_bucket_for(self, bucket_id: int) -> _OpenBucket:
        _require_int(bucket_id, "bucket_id")
        if self._open is not None and self._open.bucket_id == bucket_id:
            return self._open
        if self._max_seen is not None and bucket_id <= self._max_seen:
            raise ClosedBucketError(bucket_id)
        raise ValueError(f"bucket_not_materialized:{bucket_id}")

    def _emit(self, bucket: _OpenBucket, *, incomplete: bool) -> BucketSummary:
        metrics: dict[str, JsonValue] = {}
        for name, spec in self.specs.items():
            if spec.kind in ("scalar", "counter"):
                pair = bucket.scalars.get(name)
                metrics[name] = None if pair is None else {"min": pair[0], "max": pair[1]}
            elif spec.kind == "histogram":
                metrics[name] = self._emit_histogram(name, spec, bucket)
            else:
                entries = bucket.details.get(name)
                metrics[name] = None if not entries else {key: value for key, (_, value, _) in entries.items()}
        return {
            "bucket_id": bucket.bucket_id,
            "bucket_start": self.axis.bucket_start(bucket.bucket_id),
            "incomplete": incomplete,
            "metrics": metrics,
        }

    def _emit_histogram(self, name: str, spec: MetricSpec, bucket: _OpenBucket) -> JsonValue:
        cells = bucket.hists.get(name)
        if not cells:
            return None
        series_out: dict[str, JsonValue] = {}
        total: list[float] | None = None
        for series, cell in cells.items():
            row: list[float] | None
            if spec.histogram_mode == "sum":
                row = list(cell.sum_row) if cell.sum_row is not None else None
            else:
                base = cell.baseline
                if base is None and cell.last_ts > cell.first_ts:
                    base = cell.first_row  # 首桶无前驱且有 ≥2 样本：丢弃首样本前区间
                row = None if base is None else [max(0.0, later - earlier) for later, earlier in zip(cell.last_row, base)]
            series_out[series] = None if row is None else list[JsonValue](row)
            if row is not None:
                # 作业级视图 = 各流桶直方图逐元素 SUM（verdict 规则 5；null 流跳过）
                total = row.copy() if total is None else [left + right for left, right in zip(total, row)]
        value: JsonValue = None if total is None else list[JsonValue](total)
        return {"value": value, "series": series_out}


def _require_int(value: object, name: str) -> None:
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError(f"{name}_must_be_int")


def _finite_number(value: float) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
        raise ValueError("scalar_value_invalid")
    return float(value)


def _validate_row(row: Sequence[float]) -> tuple[float, ...]:
    if not isinstance(row, Sequence):
        raise ValueError("histogram_row_not_sequence")
    if not row:
        raise ValueError("histogram_row_empty")
    for item in row:
        if isinstance(item, bool) or not isinstance(item, (int, float)) or not math.isfinite(item):
            raise ValueError("histogram_row_element_invalid")
    return tuple(float(item) for item in row)
