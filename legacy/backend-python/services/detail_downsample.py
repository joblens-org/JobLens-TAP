"""raw 表示专用：窗口相对的 min/max 包络与固定桶网格（detail-pipeline-performance todo #7）。

收编说明：本模块曾是 v1 的统一降采样实现。v2 的**分桶**表示已由
``detail_buckets.py``（epoch 对齐 ``BucketAxis`` + ``ChartBucketAccumulator``）
取代，故 v1 分桶部件——``BucketTree`` / ``CounterSeries`` / ``HistogramSeries``
/ ``plan_buckets`` / ``downsample_tree``——已整体退役并删除，其专用断言同步
移除（语义被 epoch 对齐桶取代，无存活消费者）。

仍然保留的部件只服务 **raw 表示的 ``ChartPipeline._RawLane``**（宽文档图因
每时间点实体数过高而锁定 raw 时）：管线对整窗口做固定数量（= 目标点数的一半）
的窗口相对桶，输出 gauge 的 ``{min,max}`` 包络——``GaugeSeries``；嵌套明细由
``detail_sparse.SparseDetailTree`` 按同一窗口网格发稀疏补丁。二者共同消费
``bucket_index`` / ``bucket_timestamps`` / ``leaf_kind``。raw 的窗口相对语义
是刻意的（全窗口覆盖、桶数由 target_points 决定），与 ``detail_buckets.py``
的跨请求 epoch 对齐语义互不替代，故未迁移。**新增消费者前不得再引入 v1 分桶
部件。**

叶子语义（由 :func:`leaf_kind` 判定，供 SparseDetailTree 使用）：
- gauge（速率/瞬时量）→ 每桶 ``{min,max}``
- counter（累积量）→ 每桶 last，输出 ``{"value": [...]}``
- histogram（累积直方图）→ 每桶 last cumulative，输出 ``{"timestamp", "value"}``
- last（bool/字符串时间序列，如 source/alive）→ 每桶 last
- static（非时序列表/常量，如 paths）→ 原样保留

所有序列共用同一套窗口相对桶（x 取桶起点），保证多指标 x 轴一致。
"""
from __future__ import annotations

import math
from datetime import datetime, timezone
from typing import Any

# 明确为累积计数的叶子名
_COUNTER_KEYS = frozenset({
    "rchar", "wchar", "syscr", "syscw", "calls", "success", "errors", "ops_total",
})
# 非时序、原样保留的叶子名
_STATIC_KEYS = frozenset({
    "paths", "mount_point", "fs_type", "gpu_name", "process_type",
    "gpu_count", "total_gpu_mem_bytes", "gpu_mem_total_bytes",
})
# 时间序列但非数值、需取 last 的叶子名
_LAST_KEYS = frozenset({"source", "alive", "last_errno"})


def bucket_index(instant: float, start: float, end: float, bucket_count: int) -> int:
    """把 epoch 时间映射到 [0, bucket_count-1] 的桶下标（边界夹取）。

    raw 表示的窗口相对语义：桶下标由查询窗口 start/end 与桶数决定，不跨请求
    对齐（对照 ``detail_buckets.BucketAxis`` 的 epoch 对齐桶 id）。
    """
    span = max(end - start, 1.0)
    return min(bucket_count - 1, max(0, math.floor((instant - start) * bucket_count / span)))


def bucket_epoch(start: float, end: float, bucket_count: int, index: int) -> float:
    span = max(end - start, 1.0)
    return start + span * index / bucket_count


def bucket_timestamp(start: float, end: float, bucket_count: int, index: int) -> str:
    return datetime.fromtimestamp(bucket_epoch(start, end, bucket_count, index), timezone.utc).isoformat()


def leaf_kind(key: str, value: Any) -> str:
    """按叶子名/形态判定降采样种类（SparseDetailTree 的静态/时序分派依据）。"""
    if key in _STATIC_KEYS:
        return "static"
    if key in _LAST_KEYS:
        return "last"
    if key.endswith("_hist"):
        return "histogram"
    if key in _COUNTER_KEYS or key.endswith("_total"):
        return "counter"
    if _is_histogram(value):
        return "histogram"
    if isinstance(value, list) and value and not isinstance(value[0], (int, float)):
        return "last"
    return "gauge"


def _is_histogram(value: Any) -> bool:
    return isinstance(value, list) and bool(value) and isinstance(value[0], list)


class GaugeSeries:
    """瞬时量：每桶保留 min 与 max（raw 表示的 gauge 包络）。"""

    def __init__(self, start: float, end: float, bucket_count: int) -> None:
        self.start, self.end, self.count = start, end, bucket_count
        self._min: dict[int, float] = {}
        self._max: dict[int, float] = {}

    def add(self, instant: float, value: float) -> None:
        if value is None:
            return
        index = bucket_index(instant, self.start, self.end, self.count)
        self._min[index] = value if index not in self._min else min(self._min[index], value)
        self._max[index] = value if index not in self._max else max(self._max[index], value)

    def payload(self) -> dict[str, list[float | None]]:
        return {
            "min": [self._min.get(i) for i in range(self.count)],
            "max": [self._max.get(i) for i in range(self.count)],
        }


def bucket_timestamps(start: float, end: float, count: int) -> list[str]:
    """桶起点时间戳列表（供 gauge min/max entity 与稀疏树的 x 轴使用）。"""
    return [bucket_timestamp(start, end, count, i) for i in range(count)]
