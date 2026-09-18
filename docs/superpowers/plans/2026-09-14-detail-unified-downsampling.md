# 详情页统一降采样 + 一次请求全部 Tab 实现计划（v2）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> **v3.2 注（路径口径，2026-09-18）**：本文是 Python 时代（仓库 `joblens_front`）的已执行计划——文中相对路径 `backend/…` 指 Python 后端源码（本仓快照在 `legacy/backend/`）、`frontend/…` 指前端源码（已并入本仓 `frontend/`）。Go 移植（Phase 2）以本文语义为参考。

**Goal:** 详情流每个 collector 只从 TAP 拉一次 raw，复用现有 transform 产出全分辨率结构化数据（其中 IOPS 已是速率），再由后端通用递归降采样器按时间桶压缩，统一返回；前端一次请求该 job 全部 tab 的输出，图上同时显示 max/min 包络带。

**Architecture:** `detail_stream` 由"逐点透传"改为"累积 raw records（上限 `detail_records`）→ 一次 `adapt_raw_to_monitor_data` 得到各 output 全分辨率结构 → `downsample_tree` 递归按桶降采样 → 每个 output 发一个 section"。降采样按叶子语义：gauge→`{min,max}`、counter→每桶 last、histogram→每桶 last cumulative、静态值原样。**不再使用** ES/timeseries 的 min/max 聚合，也不再对 IOPS 二次差分（transform 已算速率）。

**Tech Stack:** Python 3 / FastAPI / Pydantic v2 / pytest；Vue 3 + TypeScript + ECharts + vitest。

---

## 范围与设计决策

1. **全部保留，全部降采样**（不排除明细）：
   - 顶层：`job_cpu`、`job_mem`、`job_net`、`job_io`、`job_io_latency`、`job_fsmeta`、`job_gpu`。
   - 明细全保留（不做 Top-N 裁剪）：`job_io.fileIO[path]`、`fileMeta[path]`、`processes[pid]`、`paths`；`job_fsmeta.ops[op]`、`latency_hist[op]`、`processes[pid]`；`job_gpu.devices[...]`。
2. **File IO tab 与 FS Metadata per-op 折线/表格保留**，数据为降采样后的（时间分辨率降低，实体不丢）。
3. **IOPS**：`read_iops`/`write_iops` 由现有 `NewIoTransform` 在 raw 分辨率算好，降采样时当作 gauge 做 min/max 包络，**不再差分**。
4. **直方图**（`read_hist`/`write_hist`/`latency_hist[op]`）：按时间桶合并——每桶保留最后一个 cumulative 快照，前端相邻差分得区间计数；首桶用窗口前 lookback 的 predecessor 作基准。
5. **一次请求全部 tab**：前端 `fetchMonitorData` 汇总所有 tab 的 outputs + sections，单次 POST。
6. **桶对齐**：所有序列共用同一套绝对时间桶（`bucket_count = max(1, max_points//2)`，x 取桶起点），多指标 x 轴一致。
7. **内存有界**：raw records 累积受 `StreamSettings.detail_records`（默认 10000）约束，transform 输出分辨率有上限。

---

## 文件结构

**后端（新增）**
- `backend/services/detail_downsample.py` — 桶规划、叶子类型判定、三种累加器、`downsample_tree` 递归降采样。核心新文件。
- `backend/tests/test_detail_downsample.py` — 单测。

**后端（修改）**
- `backend/services/stream_detail.py` — `detail_stream` 改为"累积 records → transform → downsample → emit"。
- `backend/services/detail_aggregation.py` — 去掉 scalar/raw 分叉，统一调用 `detail_stream`。
- `backend/services/detail_metadata.py` — sources 报 `raw_unified_downsample`。
- `backend/services/detail_query.py` — `raw_parameters` 的 fields 覆盖明细字段（`FIELDS` 已含）。

**后端（停用，后续清理）**
- `backend/services/detail_raw_scalar.py`、`detail_extrema.py`、`stream_sampling.py` 引用移除（Task 11）。

**前端（新增）**
- `frontend/src/domain/seriesShape.ts` — 归一 `value` 形态为 band/counter/histogram/static。
- `frontend/src/domain/__tests__/seriesShape.spec.ts`。

**前端（修改）**
- `frontend/src/views/joblens/detail/index.vue` — 一次请求全部 tab。
- `frontend/src/views/joblens/detail/components/EntityPanel.vue` — 透传 payload（不再按聚合取均值）。
- `.../panels/LinePanel.vue` — `{min,max}` → 包络带。
- `.../panels/FileIoTreePanel.vue` — 明细叶子 counter 数组 / gauge band，保留全部文件。
- `.../panels/FsMetaPanel.vue` — per-op 折线/表格读降采样后的叶子，保留全部 op。
- `.../panels/GpuPanel.vue` — summary 叶子 `{min,max}` 兼容。
- `.../panels/TablePanel.vue` — counter 数组读取。

---

## 后端实现

### Task 1: 桶规划、叶子类型判定与累加器

**Files:**
- Create: `backend/services/detail_downsample.py`
- Test: `backend/tests/test_detail_downsample.py`

- [ ] **Step 1: 写失败测试**

```python
# backend/tests/test_detail_downsample.py
from backend.services.detail_downsample import (
    GaugeSeries, CounterSeries, HistogramSeries,
    bucket_index, leaf_kind,
)


def test_bucket_index():
    assert bucket_index(0.0, 0.0, 100.0, 4) == 0
    assert bucket_index(25.0, 0.0, 100.0, 4) == 1
    assert bucket_index(999.0, 0.0, 100.0, 4) == 3


def test_gauge_min_max_per_bucket():
    g = GaugeSeries(0.0, 100.0, 4)
    g.add(1.0, 10.0)
    g.add(2.0, 30.0)
    g.add(30.0, 5.0)
    assert g.payload()["max"] == [30.0, 5.0, None, None]
    assert g.payload()["min"] == [10.0, 5.0, None, None]


def test_counter_last_per_bucket():
    c = CounterSeries(0.0, 100.0, 4)
    c.add(1.0, 100.0)
    c.add(2.0, 250.0)   # 同桶取更晚者
    c.add(60.0, 500.0)
    assert c.payload()["value"] == [250.0, None, 500.0, None]


def test_histogram_merge_last_cumulative():
    h = HistogramSeries(0.0, 100.0, 4)
    h.set_predecessor([0, 0])
    h.add(10.0, [1, 1])
    h.add(20.0, [2, 1])   # 同桶取更晚
    h.add(60.0, [5, 3])
    payload = h.payload()
    assert payload["value"][0] == [0, 0]      # predecessor
    assert payload["value"][1] == [2, 1]      # 桶0 last
    assert payload["value"][2] == [5, 3]      # 桶2 last


def test_leaf_kind_resolution():
    assert leaf_kind("rchar_speed", [1.0]) == "gauge"
    assert leaf_kind("read_bytes_total", [1.0]) == "counter"
    assert leaf_kind("ops_total", [1.0]) == "counter"
    assert leaf_kind("calls", [1.0]) == "counter"
    assert leaf_kind("read_hist", [[1.0]]) == "histogram"
    assert leaf_kind("paths", ["/a", "/b"]) == "static"
    assert leaf_kind("source", ["ephemeral"]) == "last"
    assert leaf_kind("alive", [True]) == "last"
```

- [ ] **Step 2: 运行确认失败**

Run: `cd backend && python -m pytest tests/test_detail_downsample.py -v`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现**

```python
# backend/services/detail_downsample.py
"""统一详情降采样：按时间桶压缩全分辨率 transform 输出。

叶子语义：
- gauge（速率/瞬时量）→ 每桶 {min,max}
- counter（累积量）→ 每桶 last
- histogram（累积直方图）→ 每桶 last cumulative
- last（bool/字符串时间序列如 source/alive）→ 每桶 last
- static（非时序列表/常量如 paths）→ 原样保留
所有序列共用同一套绝对时间桶（x 取桶起点）。
"""
from __future__ import annotations

import math
from datetime import datetime, timezone
from typing import Any

BUCKETS_PER_BUDGET = 2

_COUNTER_KEYS = frozenset({
    "rchar", "wchar", "syscr", "syscw", "calls", "success", "errors", "ops_total",
})
_STATIC_KEYS = frozenset({
    "paths", "mount_point", "fs_type", "gpu_name", "process_type",
    "gpu_count", "total_gpu_mem_bytes", "gpu_mem_total_bytes",
})
_LAST_KEYS = frozenset({"source", "alive", "last_errno"})


def plan_buckets(budget: int) -> int:
    return max(1, int(budget) // BUCKETS_PER_BUDGET)


def bucket_index(instant: float, start: float, end: float, bucket_count: int) -> int:
    span = max(end - start, 1.0)
    return min(bucket_count - 1, max(0, math.floor((instant - start) * bucket_count / span)))


def bucket_epoch(start: float, end: float, bucket_count: int, index: int) -> float:
    span = max(end - start, 1.0)
    return start + span * index / bucket_count


def bucket_timestamp(start: float, end: float, bucket_count: int, index: int) -> str:
    return datetime.fromtimestamp(bucket_epoch(start, end, bucket_count, index), timezone.utc).isoformat()


def leaf_kind(key: str, value: Any) -> str:
    if key in _STATIC_KEYS:
        return "static"
    if key in _LAST_KEYS:
        return "last"
    if key.endswith("_hist"):
        return "histogram"
    if key in _COUNTER_KEYS or key.endswith("_total"):
        return "counter"
    if isinstance(value, list) and value and not isinstance(value[0], (int, float)):
        return "last"
    return "gauge"


def _is_histogram(value: Any) -> bool:
    return isinstance(value, list) and bool(value) and isinstance(value[0], list)


class GaugeSeries:
    def __init__(self, start: float, end: float, bucket_count: int) -> None:
        self.start, self.end, self.count = start, end, bucket_count
        self._min: dict[int, float] = {}
        self._max: dict[int, float] = {}

    def add(self, instant: float, value: float) -> None:
        if value is None:
            return
        i = bucket_index(instant, self.start, self.end, self.count)
        self._min[i] = value if i not in self._min else min(self._min[i], value)
        self._max[i] = value if i not in self._max else max(self._max[i], value)

    def payload(self) -> dict[str, list[float | None]]:
        return {
            "min": [self._min.get(i) for i in range(self.count)],
            "max": [self._max.get(i) for i in range(self.count)],
        }


class CounterSeries:
    def __init__(self, start: float, end: float, bucket_count: int) -> None:
        self.start, self.end, self.count = start, end, bucket_count
        self._last: dict[int, tuple[float, Any]] = {}

    def add(self, instant: float, value: Any) -> None:
        i = bucket_index(instant, self.start, self.end, self.count)
        if i not in self._last or instant >= self._last[i][0]:
            self._last[i] = (instant, value)

    def payload(self) -> dict[str, list[Any]]:
        return {"value": [self._last[i][1] if i in self._last else None for i in range(self.count)]}


class HistogramSeries:
    def __init__(self, start: float, end: float, bucket_count: int) -> None:
        self.start, self.end, self.count = start, end, bucket_count
        self._last: dict[int, tuple[float, list[float]]] = {}
        self._predecessor: list[float] | None = None
        self._predecessor_timestamp: str | None = None

    def set_predecessor(self, row: list[float], timestamp: str | None = None) -> None:
        self._predecessor = row
        self._predecessor_timestamp = timestamp or bucket_timestamp(self.start, self.end, self.count, 0)

    def add(self, instant: float, row: list[float]) -> None:
        i = bucket_index(instant, self.start, self.end, self.count)
        if i not in self._last or instant >= self._last[i][0]:
            self._last[i] = (instant, row)

    def payload(self) -> dict[str, list[Any]]:
        timestamp: list[str] = []
        rows: list[list[float]] = []
        if self._predecessor is not None and self._predecessor_timestamp is not None:
            timestamp.append(self._predecessor_timestamp)
            rows.append(self._predecessor)
        for i in range(self.count):
            if i in self._last:
                timestamp.append(bucket_timestamp(self.start, self.end, self.count, i))
                rows.append(self._last[i][1])
        return {"timestamp": timestamp, "value": rows}
```

- [ ] **Step 4: 运行确认通过**

Run: `cd backend && python -m pytest tests/test_detail_downsample.py -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add backend/services/detail_downsample.py backend/tests/test_detail_downsample.py
git commit -m "feat(detail): 新增降采样累加器与叶子类型判定"
```

---

### Task 2: `downsample_tree` 递归降采样

**Files:**
- Modify: `backend/services/detail_downsample.py`
- Test: `backend/tests/test_detail_downsample.py`

- [ ] **Step 1: 写失败测试**

```python
from backend.services.detail_downsample import downsample_tree, bucket_timestamp

# 窗口 [0,100)，4 桶（每桶 25s）。时间戳按 epoch 0/30/60/90 对齐桶 0/1/2/3。
START, END, COUNT = 0.0, 100.0, 4
TS = [bucket_timestamp(START, END, COUNT, i) for i in range(COUNT)]


def test_top_level_scalar_series_becomes_band():
    node = {"timestamp": TS, "value": [10.0, 20.0, 30.0, 40.0]}
    out = downsample_tree(node, START, END, COUNT, is_root_value_gauge=True)
    assert out["value"]["max"] == [10.0, 20.0, 30.0, 40.0]
    assert out["value"]["min"] == [10.0, 20.0, 30.0, 40.0]


def test_nested_dict_leaf_kinds():
    node = {
        "timestamp": TS,
        "value": {
            "read_speed": [1.0, 2.0, 3.0, 4.0],
            "read_bytes_total": [10, 20, 30, 40],
            "paths": ["/a", "/b"],
            "fileIO": {"/a": {"timestamp": TS, "rchar": [1, 2, 3, 4], "rchar_speed": [1.0, 2.0, 3.0, 4.0]}},
        },
    }
    out = downsample_tree(node, START, END, COUNT)
    v = out["value"]
    assert v["read_speed"]["max"] == [1.0, 2.0, 3.0, 4.0]
    assert v["read_bytes_total"]["value"] == [10, 20, 30, 40]
    assert v["paths"] == ["/a", "/b"]
    assert v["fileIO"]["/a"]["rchar"]["value"] == [1, 2, 3, 4]
    assert v["fileIO"]["/a"]["rchar_speed"]["max"] == [1.0, 2.0, 3.0, 4.0]


def test_histogram_leaf_keeps_own_timestamps():
    node = {"timestamp": TS, "value": {"read_hist": [[1, 1], [2, 1], [3, 2], [4, 2]]}}
    out = downsample_tree(node, START, END, COUNT)
    assert out["value"]["read_hist"]["value"][0] == [1, 1]
```

- [ ] **Step 2: 运行确认失败**

Run: `cd backend && python -m pytest tests/test_detail_downsample.py -k downsample_tree -v`
Expected: FAIL（`downsample_tree` 未定义）

- [ ] **Step 3: 实现（追加）**

```python
def _instant(ts: str) -> float:
    return datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()


def _bucket_ts_list(start: float, end: float, count: int) -> list[str]:
    return [bucket_timestamp(start, end, count, i) for i in range(count)]


def downsample_tree(
    node: Any, start: float, end: float, count: int,
    *, is_root_value_gauge: bool = False, key: str = "", ts: list[str] | None = None,
) -> Any:
    """递归降采样 transform 输出；gauge→{min,max}，counter→{value}，histogram→{timestamp,value}，static→原样。"""
    if isinstance(node, dict):
        own = node.get("timestamp")
        child_ts = own if isinstance(own, list) else ts
        out: dict[str, Any] = {}
        for k, v in node.items():
            if k == "timestamp" and isinstance(v, list):
                out["timestamp"] = _bucket_ts_list(start, end, count)
            elif k == "value" and isinstance(v, list) and is_root_value_gauge:
                out["value"] = _downsample_series(v, child_ts, start, end, count, "gauge")
            else:
                out[k] = downsample_tree(v, start, end, count, key=k, ts=child_ts)
        return out
    if isinstance(node, list):
        return _downsample_series(node, ts, start, end, count, leaf_kind(key, node))
    return node


def _downsample_series(
    values: list[Any], timestamps: list[str] | None, start: float, end: float, count: int, kind: str,
) -> Any:
    if not values:
        return values
    if timestamps is None or len(timestamps) != len(values) or kind == "static":
        return values
    instants = [_instant(t) for t in timestamps]
    if kind == "histogram" or _is_histogram(values):
        hist = HistogramSeries(start, end, count)
        for inst, row in zip(instants, values):
            hist.add(inst, list(row))
        return hist.payload()
    series = CounterSeries(start, end, count)
    for inst, value in zip(instants, values):
        series.add(inst, value)
    if kind in ("counter", "last"):
        return series.payload()
    # gauge：由 counter 累加器暂存后用 min/max 重算
    gauge = GaugeSeries(start, end, count)
    for inst, value in zip(instants, values):
        gauge.add(inst, value)
    return gauge.payload()
```

> 说明：counter/last 输出 `{"value": [...]}`，与前端 `bandsOf` 的 `counters` 分支需兼容该包装（Task 6 处理）。若要更扁平，可让 counter 直接返回数组；本计划统一用 `{value: [...]}` 以便与 histogram 同构，前端统一按"含 `value` 键"识别。

- [ ] **Step 4: 运行确认通过**

Run: `cd backend && python -m pytest tests/test_detail_downsample.py -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add backend/services/detail_downsample.py backend/tests/test_detail_downsample.py
git commit -m "feat(detail): downsample_tree 递归按桶降采样（含嵌套明细）"
```

---

### Task 3: `detail_stream` 改为 累积→transform→downsample→emit

**Files:**
- Modify: `backend/services/stream_detail.py`
- Test: `backend/tests/test_detail_downsample_stream.py`

- [ ] **Step 1: 写失败测试** — 参照 `backend/tests/test_stream_http.py` 的 fake TAP，断言输出 section 的 `job_cpu.value.max/value.min` 存在、`job_io.fileIO` 保留且降采样。
- [ ] **Step 2: 运行确认失败** — `cd backend && python -m pytest tests/test_detail_downsample_stream.py -v`
- [ ] **Step 3: 实现**

```python
async def detail_stream(client, query, selection):
    from .detail_collectors import collector_messages
    from ..tap.transforms import adapt_raw_to_monitor_data
    params = dict(query.params)
    start, end = instant(params["from"]), instant(params["to"])
    count = plan_buckets(selection.max_points or 100)

    yield line("meta", {"protocol_version": 1, "from": selection.since or params["from"], "to": params["to"],
                        "histogram_mode": "cumulative", "identity_schema": ["collector", "cluster", "host"]})

    records: list[dict] = []
    complete, returned = True, 0
    async with aclosing(collector_messages(client, query, selection.outputs)) as messages:
        async for message in messages:
            match message:
                case Records():
                    records.extend(message.data.records)
                case Done():
                    complete = complete and message.data.complete and not message.data.truncated
                    returned += message.data.returned
                case Error() as err:
                    raise StreamProtocolError(err.data.kind)
                case Meta() | Ping():
                    pass
                case unreachable:
                    assert_never(unreachable)

    monitor = adapt_raw_to_monitor_data({"data": {"records": records}})
    for output, section in selection.outputs.items():
        payload = monitor.get(output)
        if not payload:
            continue
        is_scalar = output in {"job_cpu", "job_mem"}
        yield line("section", {
            "output": output, "section": section, "mode": "replace",
            "payload": downsample_tree(payload, start, end, count, is_root_value_gauge=is_scalar),
        })
    done = {"complete": complete, "truncated": not complete, "returned": returned,
            "stop_reason": "exhausted" if complete else "upstream_partial",
            "resolution": {"method": "raw_unified_downsample", "max_points": selection.max_points}}
    if complete:
        done["covered_until"] = params["to"]
    yield line("done", done)
```

- [ ] **Step 4: 运行确认通过** — `cd backend && python -m pytest tests/test_detail_downsample_stream.py tests/test_detail_downsample.py -v`
- [ ] **Step 5: 提交** — `git commit -m "feat(detail): detail_stream 改走统一降采样"`

---

### Task 4: `detail_aggregation` 单路径 + `detail_metadata` 更新

**Files:**
- Modify: `backend/services/detail_aggregation.py`
- Modify: `backend/services/detail_metadata.py`
- Test: `backend/tests/test_stream_authorized_http.py`（更新断言）

- [ ] **Step 1: 更新断言** — `job_cpu` 只有 1 个 section，payload 含 `value.max`/`value.min`；不再有独立 min/max entity。
- [ ] **Step 2: 运行确认失败** — `cd backend && python -m pytest tests/test_stream_authorized_http.py -v`
- [ ] **Step 3: 实现**

`selected_detail_stream` 去掉 scalar/raw 分叉，逐 cluster 调 `detail_stream` 并聚合 done（代码同 v1 Task 5 Step 3）。`detail_metadata`：

```python
sources = {
    output: {"source": "raw_unified_downsample", "zero_policy": "preserve_observed_skip_missing"}
    for output in selection.outputs
}
```

- [ ] **Step 4: 运行确认通过** — `cd backend && python -m pytest tests/ -q`
- [ ] **Step 5: 提交** — `git commit -m "feat(detail): 单路径统一降采样，移除 min/max 聚合分叉"`

---

### Task 5: 后端回归（HTTP 级）

- [ ] 补全 `backend/tests/test_detail_downsample_stream.py`，一次请求全部 output，断言：
  - `job_cpu`/`job_mem` → `value.{min,max}`；
  - `job_io` → `read_speed.{min,max}`、`read_bytes_total.value`、`fileIO[path]._total.rchar.value` 且**所有 path 保留**；
  - `job_io_latency` → `read_hist.{timestamp,value}`；
  - `job_fsmeta` → `ops[op].calls_rate.{min,max}`、`latency_hist[op]`、所有 op 保留；
  - `job_gpu` → `summary.*.{min,max}` + `devices` 保留。
- [ ] Run: `cd backend && python -m pytest -q`；Expected: PASS
- [ ] 提交：`git commit -m "test(detail): 覆盖统一降采样 HTTP 契约（含明细）"`

---

## 前端实现

### Task 6: `seriesShape` 归一工具

**Files:**
- Create: `frontend/src/domain/seriesShape.ts`
- Test: `frontend/src/domain/__tests__/seriesShape.spec.ts`

- [ ] **Step 1: 写失败测试**

```ts
import { describe, expect, it } from 'vitest'
import { leafBand, splitLeaves } from '../seriesShape'

describe('seriesShape', () => {
  it('leafBand', () => {
    expect(leafBand({ min: [1, 2], max: [3, 4] })).toEqual({ min: [1, 2], max: [3, 4] })
    expect(leafBand([1, 2, 3])).toBeUndefined()
  })
  it('splitLeaves classifies band/counter/hist/static', () => {
    const r = splitLeaves({
      read_speed: { min: [1], max: [2] },
      read_bytes_total: { value: [10] },
      read_hist: { timestamp: ['t'], value: [[1]] },
      paths: ['/a'],
    })
    expect(r.bands.read_speed).toEqual({ min: [1], max: [2] })
    expect(r.counters.read_bytes_total).toEqual([10])
    expect(r.hists.read_hist.value).toEqual([[1]])
    expect(r.static.paths).toEqual(['/a'])
  })
})
```

- [ ] **Step 2: 运行确认失败** — `cd frontend && npx vitest run src/domain/__tests__/seriesShape.spec.ts`
- [ ] **Step 3: 实现**

```ts
// frontend/src/domain/seriesShape.ts
export interface Band { min: (number | null)[]; max: (number | null)[] }

export function leafBand(value: unknown): Band | undefined {
  return value && typeof value === 'object' && 'min' in value && 'max' in value ? (value as Band) : undefined
}

export function splitLeaves(value: Record<string, unknown> | undefined) {
  const bands: Record<string, Band> = {}
  const counters: Record<string, unknown[]> = {}
  const hists: Record<string, { timestamp: string[]; value: number[][] }> = {}
  const staticLeaves: Record<string, unknown> = {}
  for (const [key, leaf] of Object.entries(value ?? {})) {
    const band = leafBand(leaf)
    if (band) bands[key] = band
    else if (Array.isArray(leaf)) counters[key] = leaf
    else if (leaf && typeof leaf === 'object' && 'timestamp' in leaf && 'value' in leaf) {
      hists[key] = leaf as { timestamp: string[]; value: number[][] }
    } else if (leaf && typeof leaf === 'object' && 'value' in leaf && Array.isArray((leaf as any).value)) {
      counters[key] = (leaf as { value: unknown[] }).value
    } else staticLeaves[key] = leaf
  }
  return { bands, counters, hists, static: staticLeaves }
}
```

- [ ] **Step 4: 运行确认通过**
- [ ] **Step 5: 提交** — `git commit -m "feat(frontend): seriesShape 归一降采样序列形态"`

---

### Task 7: LinePanel 渲染 `{min,max}` 包络带

**Files:**
- Modify: `.../panels/LinePanel.vue`
- Test: `.../panels/__tests__/linePanel.spec.ts`

- [ ] **Step 1-4（TDD）**
  - 抽出纯函数 `buildBandSeries(key, xData, band, unit)` 便于单测：
    - `series max`：`stack: band-${key}`，`lineStyle.width=1`，`showSymbol:false`
    - `series band`：`data = max-min`，`stack: band-${key}`，`lineStyle.width=0`，`areaStyle.opacity=0.18`
    - `series min`：独立线，`lineStyle.width=1`
  - 测试断言生成的 series 数组含上述三项且 `band` 数据为差值。
  - `chartOption` 用 `leafBand`/`splitLeaves`：单 gauge（cpu/mem）→ 一条带；多叶子 → band 叶子各一条带、counter 叶子各一条线。保留单位缩放与 `options.series` 白名单（白名单按叶子 key 匹配）。
- [ ] 提交：`git commit -m "feat(frontend): LinePanel 支持 min/max 包络带"`

---

### Task 8: FileIoTreePanel 适配（保留全部文件）

**Files:**
- Modify: `.../panels/FileIoTreePanel.vue`

- [ ] **Step 1:** `readSeries` 返回 `{ values }`（counter）或 `{ band }`（gauge）。`rchar/wchar/syscr/syscw` → counter 线；`rchar_speed/wchar_speed` → band（复用 Task 7 的 `buildBandSeries`）。
- [ ] **Step 2:** `chartBundle` 三图：Amount（counter 线）、Speed（band）、Syscalls（counter 线）。
- [ ] **Step 3:** `fileMeta`/`paths` 原样；PID 逻辑不变；**不裁剪文件**。
- [ ] **Step 4:** `npx vue-tsc --noEmit && npx vitest run`；PASS。
- [ ] 提交：`git commit -m "feat(frontend): FileIoTreePanel 适配降采样（保留全部文件）"`

---

### Task 9: FsMetaPanel / GpuPanel / TablePanel 适配

**Files:**
- Modify: `.../panels/FsMetaPanel.vue`、`.../panels/GpuPanel.vue`、`.../panels/TablePanel.vue`

- [ ] **FsMetaPanel**：per-op 折线 `calls_rate` → band；表格取降采样后最新桶的 `calls`/`errors`/`avg_latency_us`/`max_latency_us`；`ops_rate` 汇总线 → band（或取 `max`）；**保留全部 op**。
- [ ] **GpuPanel**：`summary.*` 叶子 → band；显存缩放取 `max` 的 log；`devices` 用最新桶值。
- [ ] **TablePanel**：读 counter 数组（`read_bytes_total`/`write_bytes_total`）。
- [ ] 构建：`npx vue-tsc --noEmit && npm run build`；PASS。
- [ ] 提交：`git commit -m "feat(frontend): FsMeta/Gpu/Table 面板适配降采样形态"`

---

### Task 10: 一次请求全部 tab + EntityPanel 透传

**Files:**
- Modify: `frontend/src/views/joblens/detail/index.vue`
- Modify: `frontend/src/views/joblens/detail/components/EntityPanel.vue`

- [ ] **Step 1: EntityPanel 透传**

```ts
const projected = computed<Record<string, unknown>>(() => {
  const entries = Object.values(props.output?.entities ?? {}).filter(e => e.payload.timestamp.length > 0)
  if (!entries.length) return {}
  return { [props.panel.metric.output]: entries[0].payload }
})
```

- [ ] **Step 2: index.vue `fetchMonitorData` 汇总所有 tab**

```ts
const outputs = [...new Set(dashboardConfig.value.tabs.flatMap(tab => tab.panels.map(p => p.metric.output)))]
const sections = [...new Set(dashboardConfig.value.tabs.flatMap(tab =>
  tab.panels.map(p => collectorSectionMap.get(p.metric.collector) ?? FALLBACK_COLLECTOR_SECTIONS[p.metric.collector]).filter(Boolean)))]
```

（把 `getPollSections` 的映射抽成 `sectionOfCollector(collector)` 供两处复用；`useDashboardConfig` 返回它。）

- [ ] **Step 3:** `npx vue-tsc --noEmit && npx vitest run`；PASS。
- [ ] 提交：`git commit -m "feat(frontend): 一次请求全部 tab，EntityPanel 透传降采样 payload"`

---

## 验证与收尾

### Task 11: E2E 验证 + 清理

- [ ] 本地起后端+前端 dev，打开详情页：所有 tab 图表显示 min/max 包络带；File IO tab 文件树/图表有数据且保留全部文件；FS Metadata 全部 op 有数据；切换 tab 不再发新请求。
- [ ] `browser_network_requests` 确认只有 1 次 `job_monitor_data/stream`。
- [ ] 后端日志确认只有 raw 查询、无 timeseries min/max。
- [ ] 删除 `backend/services/detail_raw_scalar.py`、`detail_extrema.py`、`stream_sampling.py`（确认无引用后）；清理 `stream_detail.py`/`detail_aggregation.py` 死代码。
- [ ] `cd backend && python -m pytest -q`；PASS。
- [ ] 提交：`git commit -m "chore(detail): 清理旧 min/max 聚合代码"`

---

## 自审检查

- **Spec 覆盖**：① IO/Net 包络 → Task 1-4；② IO tab 全量返回 → Task 3（同请求多 output）+ Task 10；③ raw 一次拉取后端降采样 → Task 3；④ IOPS 不再差分 → Task 3 复用 transform（`read_iops` 由 `NewIoTransform` 产出，降采样视作 gauge）；⑤ 直方图时间合并 → Task 1 `HistogramSeries` + Task 3；⑥ 图上 max+min 无选择框 → Task 6-7；⑦ File IO tab / FS Metadata 全保留 → Task 3（不裁剪）+ Task 8-9。
- **待确认**：`latency_hist[op]`（FS Metadata per-op 时延直方图）当前 FsMetaPanel 未渲染，数据会保留；如需展示再排。
- **类型一致性**：后端 gauge→`{min,max}`、counter→`{value}`、histogram→`{timestamp,value}`；前端 `splitLeaves` 的 band/counter/hist/static 分支与之一一对应。
