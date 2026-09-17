"""detail_buckets 单元测试（todo #5）：epoch 对齐、每桶一次输出、task-1 直方图合并规则。

覆盖矩阵（与计划验收一一对应）：
- 跨请求桶对齐：bucket_id 只依赖 (ts, width)，与查询窗口无关（epoch 对齐的本质，
  防窗口相对分桶逻辑回潮——detail_downsample 的 start/end/count 语义被本模块取代）。
- null 缺口：桶内无样本的指标 → null（绝不 0、绝不推进）；完全无样本的桶不物化。
- last-wins 明细快照：更晚样本覆盖、同 identity 同 ts 保留先到者（去重，非差分，
  v1 detail_raw_scalar 的 identity 去重先例）、快照按 identity 替换而非追加。
- close/tail 语义：close 输出稳定（incomplete=False）、关闭后写入确定性抛错、
  tail 返回 incomplete=True 不关闭、后续 close() 输出覆盖 tail。
- 直方图规则（task-1 verdict：CUMULATIVE ⇒ diff-then-sum，默认）：首桶三分支
  （前驱注入 / ≥2 样本 last−first / 单样本 null）、负增量钳 0、多流逐元素 SUM
  且单流 null 跳过。
- fs_metadata 按 op_id（series 键）配对：连续样本数组顺序互换不串流——按位置
  配对会得到不同的数字（测试内显式给出错误配对的期望值以供对照）。
- sum 模式（区间型直方图的替代模式，非默认）：桶内求和 + 同 ts 去重。
- 有界状态：retained_cells/retained_bytes 不随桶数增长（按计数断言，非墙钟）。
- 乱序输入：开放桶内乱序归位不崩溃；封存桶写入确定性抛错（stale_state 防护）。
"""
from typing import cast

import pytest
from pydantic import JsonValue

from backend.services.detail_buckets import (
    BucketAxis,
    BucketSummary,
    ChartBucketAccumulator,
    ClosedBucketError,
    HistogramMode,
    MetricKind,
    MetricSpec,
)

W = 10_000  # 桶宽 10s（ms）


def _acc(*metrics: MetricSpec, width: int = W) -> ChartBucketAccumulator:
    return ChartBucketAccumulator(BucketAxis(width), metrics)


def _metrics_of(summary: BucketSummary) -> dict[str, JsonValue]:
    """运行时收窄 metrics 字段（避免 Any/裸下标）。"""
    metrics = summary["metrics"]
    assert isinstance(metrics, dict)
    return metrics


# 函数参数不做字面量收窄：畸形输入注入的 cast 边界（避免 reportInvalidCast）
def _bad_kind(value: object) -> MetricKind:
    return cast(MetricKind, value)


def _bad_mode(value: object) -> HistogramMode:
    return cast(HistogramMode, value)


def _bad_row(value: object) -> "list[float]":
    return cast("list[float]", value)


def _bad_json(value: object) -> JsonValue:
    return cast(JsonValue, value)


# ---------------------------------------------------------------------------
# 1. epoch 对齐（跨请求一致性）
# ---------------------------------------------------------------------------


def test_epoch_alignment_maps_same_ts_to_same_bucket_across_query_windows() -> None:
    # 两个独立轴实例（模拟两次不同 from 的查询）：同 ts 同宽 → 同 bucket_id/起点。
    # 窗口不是轴的输入——这正是全局 epoch 对齐区别于窗口相对分桶的本质。
    first, second = BucketAxis(W), BucketAxis(W)
    ts = 123_456
    assert first.bucket_id(ts) == second.bucket_id(ts) == 12
    assert first.bucket_start(12) == second.bucket_start(12) == 120_000
    # 边界：桶起点属于下一桶；floor 对负 ts 向下取整（非向零截断）
    assert first.bucket_id(119_999) == 11
    assert first.bucket_id(120_000) == 12
    assert first.bucket_id(-1) == -1
    assert first.bucket_start(-1) == -W


@pytest.mark.parametrize("width", [0, -1, -10_000])
def test_axis_rejects_non_positive_width(width: int) -> None:
    with pytest.raises(ValueError, match="bucket_width_ms_must_be_positive"):
        BucketAxis(width)


def test_accumulator_output_identical_across_query_windows() -> None:
    # 窗口不是累加器输入：同样样本 + 同宽 → 完全相同的桶摘要序列（防隐藏窗口逻辑）
    def run() -> list[BucketSummary]:
        acc = _acc(MetricSpec("cpu", "scalar"))
        out = acc.add_value(1_000, "cpu", 3.0)
        out += acc.add_value(21_000, "cpu", 5.0)
        return out + acc.flush()

    assert run() == run()
    summaries = run()
    assert [s["bucket_id"] for s in summaries] == [0, 2]  # 桶 1 无样本不物化


# ---------------------------------------------------------------------------
# 2. 标量 / 计数器 / null 缺口
# ---------------------------------------------------------------------------


def test_scalar_min_max_and_null_gap_for_metric_without_samples() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"), MetricSpec("mem", "scalar"))
    closed = acc.add_value(1_000, "cpu", 5.0)
    closed += acc.add_value(9_999, "cpu", 9.0)
    closed += acc.add_value(30_000, "cpu", 7.0)  # 越桶 → 关闭桶 0；桶 3 开放
    assert len(closed) == 1
    b0 = closed[0]
    assert b0["bucket_id"] == 0
    assert b0["bucket_start"] == 0
    assert b0["incomplete"] is False
    assert _metrics_of(b0)["cpu"] == {"min": 5.0, "max": 9.0}
    assert _metrics_of(b0)["mem"] is None  # 无样本 → null（绝不 0、绝不推进）
    (final,) = acc.flush()
    assert final["bucket_id"] == 3
    assert _metrics_of(final)["cpu"] == {"min": 7.0, "max": 7.0}
    assert _metrics_of(final)["mem"] is None


def test_counter_min_max_first_last_monotone() -> None:
    acc = _acc(MetricSpec("rchar", "counter"))
    acc.add_value(1_000, "rchar", 100.0)
    acc.add_value(8_000, "rchar", 200.0)
    summaries = acc.add_value(11_000, "rchar", 300.0) + acc.flush()
    # 单调计数器：桶内 min/max = 首/末观测值；与相邻桶联立可重建任意跨桶增量（无损）
    assert _metrics_of(summaries[0])["rchar"] == {"min": 100.0, "max": 200.0}
    assert _metrics_of(summaries[1])["rchar"] == {"min": 300.0, "max": 300.0}


# ---------------------------------------------------------------------------
# 3. close / tail 语义（stale_state：已关闭桶绝不静默重开或重发）
# ---------------------------------------------------------------------------


def test_close_output_stable_and_add_after_close_raises() -> None:
    assert issubclass(ClosedBucketError, ValueError)  # 确定性错误（ValueError 子类）
    acc = _acc(MetricSpec("cpu", "scalar"))
    acc.add_value(1_000, "cpu", 1.0)
    summary = acc.close(0)
    assert summary == {
        "bucket_id": 0,
        "bucket_start": 0,
        "incomplete": False,
        "metrics": {"cpu": {"min": 1.0, "max": 1.0}},
    }
    assert acc.open_bucket_id is None
    with pytest.raises(ClosedBucketError) as exc_info:
        acc.add_value(5_000, "cpu", 2.0)  # 同桶迟到样本
    assert exc_info.value.bucket_id == 0
    with pytest.raises(ClosedBucketError):
        acc.close(0)  # 重复关闭
    assert acc.flush() == []


def test_add_for_older_bucket_after_larger_observed_raises() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"))
    acc.add_value(25_000, "cpu", 1.0)  # 观察到桶 2 → 更小 id 全部封存
    with pytest.raises(ClosedBucketError):
        acc.add_value(15_000, "cpu", 1.0)  # 落在从未物化的空桶 1：同样封存拒绝


def test_tail_returns_incomplete_without_closing_and_close_supersedes() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"))
    acc.add_value(21_000, "cpu", 4.0)
    t1 = acc.tail(2)
    assert t1["incomplete"] is True
    assert t1["bucket_id"] == 2
    assert _metrics_of(t1)["cpu"] == {"min": 4.0, "max": 4.0}
    assert acc.open_bucket_id == 2  # 未关闭
    acc.add_value(22_000, "cpu", 8.0)  # tail 后仍可继续累加
    t2 = acc.tail(2)
    assert _metrics_of(t2)["cpu"] == {"min": 4.0, "max": 8.0}
    final = acc.close(2)
    assert final["incomplete"] is False  # close 输出覆盖（supersede）tail
    assert _metrics_of(final)["cpu"] == _metrics_of(t2)["cpu"]
    with pytest.raises(ClosedBucketError):
        acc.tail(2)


def test_close_tail_misuse_raises_deterministic_errors() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"))
    with pytest.raises(ValueError, match="bucket_not_materialized"):
        acc.close(7)  # 从未观察到的未来桶：无样本不物化，也不可关闭
    acc.add_value(1_000, "cpu", 1.0)
    acc.add_value(31_000, "cpu", 2.0)  # 关闭桶 0，开放桶 3
    with pytest.raises(ClosedBucketError):
        acc.close(0)  # 已封存桶
    with pytest.raises(ValueError, match="bucket_not_materialized"):
        acc.tail(9)


# ---------------------------------------------------------------------------
# 4. 嵌套明细：last-wins 快照
# ---------------------------------------------------------------------------


def test_detail_last_sample_wins_and_identity_duplicate_keeps_first() -> None:
    acc = _acc(MetricSpec("fileIO", "detail"))
    acc.add_detail(1_000, "fileIO", "/a", {"rchar": 1})
    acc.add_detail(9_000, "fileIO", "/a", {"rchar": 2})   # 更晚 ts → 覆盖（last-wins）
    acc.add_detail(9_000, "fileIO", "/a", {"rchar": 999})  # 同 identity 同 ts → 保留先到者
    summaries = acc.add_detail(21_000, "fileIO", "/b", {"rchar": 7}) + acc.flush()
    # 桶 0：快照按 identity 替换（非追加）——单条 /a，值为桶内最后样本
    assert _metrics_of(summaries[0])["fileIO"] == {"/a": {"rchar": 2}}
    # 桶 2：/a 无样本不推进（never carried forward），仅含桶内采样过的 identity
    assert _metrics_of(summaries[1])["fileIO"] == {"/b": {"rchar": 7}}


# ---------------------------------------------------------------------------
# 5. 直方图：task-1 verdict（CUMULATIVE ⇒ diff-then-sum）
# ---------------------------------------------------------------------------


def test_histogram_diff_then_sum_telescoping_and_reset_clamp() -> None:
    acc = _acc(MetricSpec("read_hist", "histogram"))
    assert acc.add_histogram(1_000, "read_hist", [10.0, 20.0]) == []
    assert acc.add_histogram(5_000, "read_hist", [13.0, 22.0]) == []  # 同桶累积
    out = acc.add_histogram(21_000, "read_hist", [15.0, 30.0])  # 越桶 → 关闭桶 0
    assert len(out) == 1
    # 首桶无前驱且 ≥2 样本：last − first（丢弃首样本之前的部分区间）
    assert _metrics_of(out[0])["read_hist"] == {"value": [3.0, 2.0], "series": {"": [3.0, 2.0]}}
    out = acc.add_histogram(35_000, "read_hist", [7.0, 45.0])  # 关闭桶 2：基线 = 桶 0 的 last
    assert _metrics_of(out[0])["read_hist"] == {"value": [2.0, 8.0], "series": {"": [2.0, 8.0]}}
    (final,) = acc.flush()
    # 桶 3 发生计数器重置（7 < 15）：负增量钳 0，不传播负值
    assert _metrics_of(final)["read_hist"] == {"value": [0.0, 15.0], "series": {"": [0.0, 15.0]}}


def test_histogram_first_bucket_without_predecessor_three_branches() -> None:
    # 分支 c：无前驱且桶内仅 1 样本 → 该流输出 null（不冒充 0 也不冒充累积原值）
    acc = _acc(MetricSpec("h", "histogram"))
    acc.add_histogram(1_000, "h", [7.0, 9.0])
    (summary,) = acc.flush()
    assert _metrics_of(summary)["h"] == {"value": None, "series": {"": None}}

    # 分支 b：无前驱且桶内 ≥2 样本 → last − first
    acc = _acc(MetricSpec("h", "histogram"))
    acc.add_histogram(1_000, "h", [7.0, 9.0])
    acc.add_histogram(5_000, "h", [11.0, 9.5])
    (summary,) = acc.flush()
    assert _metrics_of(summary)["h"] == {"value": [4.0, 0.5], "series": {"": [4.0, 0.5]}}

    # 分支 a：前驱样本注入（TAP 窗口前多取一个样本）→ 单样本亦可差分，桶值完整
    acc = _acc(MetricSpec("h", "histogram"))
    acc.set_histogram_predecessor("h", [5.0, 5.0], 500)
    acc.add_histogram(1_000, "h", [7.0, 9.0])
    (summary,) = acc.flush()
    assert _metrics_of(summary)["h"] == {"value": [2.0, 4.0], "series": {"": [2.0, 4.0]}}


def test_histogram_predecessor_must_precede_open_bucket() -> None:
    acc = _acc(MetricSpec("h", "histogram"))
    acc.add_histogram(21_000, "h", [1.0])
    with pytest.raises(ValueError, match="predecessor_must_precede_open_bucket"):
        acc.set_histogram_predecessor("h", [0.0], 25_000)  # ts 落在开放桶内 → 拒绝


def test_histogram_multi_stream_elementwise_sum_skips_null_streams() -> None:
    acc = _acc(MetricSpec("ops_hist", "histogram"))
    acc.add_histogram(1_000, "ops_hist", [10.0, 0.0], series="h1")
    acc.add_histogram(5_000, "ops_hist", [12.0, 2.0], series="h1")
    acc.add_histogram(2_000, "ops_hist", [0.0, 1.0], series="h2")  # 桶 0 单样本无前驱
    out = acc.add_histogram(21_000, "ops_hist", [15.0, 3.0], series="h1")
    # 作业级 = 各流差分逐元素 SUM；h2 为 null 语义 → 跳过（不得污染求和）
    assert _metrics_of(out[0])["ops_hist"] == {
        "value": [2.0, 2.0],
        "series": {"h1": [2.0, 2.0], "h2": None},
    }
    acc.add_histogram(22_000, "ops_hist", [1.0, 1.0], series="h2")
    (final,) = acc.flush()
    assert _metrics_of(final)["ops_hist"] == {
        "value": [4.0, 1.0],  # h1 [3,1] + h2 [1,0]
        "series": {"h1": [3.0, 1.0], "h2": [1.0, 0.0]},
    }


def test_fs_metadata_pairs_by_op_id_not_array_position() -> None:
    acc = _acc(MetricSpec("ops", "histogram"))
    # 连续样本的 job_ops 数组顺序互换（t3 时 op1 排在 op0 之前）：
    # 按 op_id（series 键）配对差分。若按数组位置配对，桶 2 将得到
    # [clamp(60−110), 130−50] = [0, 80]（串流污染）——本测试钉死正确值 30 ≠ 80。
    acc.add_histogram(1_000, "ops", [100.0], series="op0")
    acc.add_histogram(1_000, "ops", [0.0], series="op1")
    acc.add_histogram(5_000, "ops", [110.0], series="op0")
    acc.add_histogram(5_000, "ops", [50.0], series="op1")
    out = acc.add_histogram(21_000, "ops", [60.0], series="op1")  # t3：op1 先到
    out += acc.add_histogram(21_500, "ops", [130.0], series="op0")
    assert _metrics_of(out[0])["ops"] == {
        "value": [60.0],
        "series": {"op0": [10.0], "op1": [50.0]},
    }
    (final,) = acc.flush()
    assert _metrics_of(final)["ops"] == {
        "value": [30.0],  # op0 = 130−110 = 20；op1 = 60−50 = 10
        "series": {"op0": [20.0], "op1": [10.0]},
    }


def test_fs_metadata_new_op_midstream_single_sample_contributes_null() -> None:
    acc = _acc(MetricSpec("ops", "histogram"))
    acc.add_histogram(1_000, "ops", [100.0], series="op0")
    acc.add_histogram(5_000, "ops", [110.0], series="op0")
    out = acc.add_histogram(21_000, "ops", [130.0], series="op0")  # 关闭桶 0
    assert _metrics_of(out[0])["ops"] == {"value": [10.0], "series": {"op0": [10.0]}}
    acc.add_histogram(21_500, "ops", [5.0], series="op2")  # 中途出现的新 op：单样本无前驱
    (final,) = acc.flush()
    assert _metrics_of(final)["ops"] == {
        "value": [20.0],  # op2 按 null 语义跳过，不污染求和
        "series": {"op0": [20.0], "op2": None},
    }


def test_histogram_sum_mode_accumulates_and_dedupes_same_ts() -> None:
    # sum 模式（区间型直方图的替代模式，非默认）：桶内逐元素求和
    acc = _acc(MetricSpec("ih", "histogram", histogram_mode="sum"))
    acc.add_histogram(1_000, "ih", [1.0, 2.0])
    acc.add_histogram(2_000, "ih", [3.0, 4.0])
    acc.add_histogram(2_000, "ih", [3.0, 4.0])  # 同流同 ts 重复 → 去重（不双计）
    out = acc.add_histogram(21_000, "ih", [5.0, 6.0])
    assert _metrics_of(out[0])["ih"] == {"value": [4.0, 6.0], "series": {"": [4.0, 6.0]}}
    (final,) = acc.flush()
    assert _metrics_of(final)["ih"] == {"value": [5.0, 6.0], "series": {"": [5.0, 6.0]}}


# ---------------------------------------------------------------------------
# 6. 乱序输入（malformed_input）
# ---------------------------------------------------------------------------


def test_out_of_order_within_open_bucket_lands_correctly() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"), MetricSpec("h", "histogram"))
    acc.add_value(12_000, "cpu", 5.0)
    acc.add_value(11_500, "cpu", 9.0)  # 桶内乱序：按 bucket_id 归位桶 1，不崩溃
    acc.add_histogram(12_000, "h", [10.0, 10.0])
    acc.add_histogram(11_500, "h", [4.0, 2.0])  # 更早样本成为桶内 first
    acc.add_histogram(11_500, "h", [4.0, 2.0])  # 重复同 ts：无操作（不双计）
    out = acc.add_value(31_000, "cpu", 6.0)  # 越桶 → 关闭桶 1
    assert _metrics_of(out[0])["cpu"] == {"min": 5.0, "max": 9.0}
    # 无前驱且 ≥2 样本：last([10,10]) − first([4,2])
    assert _metrics_of(out[0])["h"] == {"value": [6.0, 8.0], "series": {"": [6.0, 8.0]}}
    acc.add_histogram(31_500, "h", [12.0, 12.0])
    (final,) = acc.flush()
    # 桶 3 基线 = 桶 1 的 last（[10,10]）：[12,12] − [10,10]
    assert _metrics_of(final)["h"] == {"value": [2.0, 2.0], "series": {"": [2.0, 2.0]}}
    with pytest.raises(ClosedBucketError):
        acc.add_value(12_500, "cpu", 1.0)  # 已封存桶的迟到样本：确定性拒绝


@pytest.mark.parametrize("bad_ts", [1_500.5, True, "1000", None])
def test_rejects_non_int_timestamps(bad_ts: object) -> None:
    acc = _acc(MetricSpec("cpu", "scalar"))
    with pytest.raises(ValueError, match="ts_ms_must_be_int"):
        acc.add_value(cast(int, bad_ts), "cpu", 1.0)


# ---------------------------------------------------------------------------
# 7. 有界状态（按计数断言，非墙钟）
# ---------------------------------------------------------------------------


def test_retained_state_bounded_across_many_buckets() -> None:
    specs = (
        MetricSpec("cpu", "scalar"),
        MetricSpec("read_hist", "histogram"),
        MetricSpec("fileIO", "detail"),
    )
    acc = ChartBucketAccumulator(BucketAxis(W), specs)
    probes: dict[int, tuple[int, int]] = {}
    emitted = 0
    for b in range(1, 201):
        ts = b * W + 100
        emitted += len(acc.add_value(ts, "cpu", float(b % 7)))
        for s in range(3):
            emitted += len(acc.add_histogram(ts, "read_hist", [float(s), 2.0, 3.0, 4.0], series=f"h{s}"))
        emitted += len(acc.add_detail(ts, "fileIO", f"/f{b % 5}", {"rchar": 12345678}))
        if b in (1, 2, 100, 200):
            probes[b] = (acc.retained_cells(), acc.retained_bytes())
    # 同一组 series/同形态开放桶 → 留存与已输出桶数无关（含轮换的 detail identity）
    assert probes[1] == probes[2] == probes[100] == probes[200]
    assert acc.series_count() == 3  # 每流基线跨桶留存（差分必需），数量不随桶数增长
    emitted += len(acc.flush())
    assert emitted == 200  # 每桶恰好输出一次
    after_flush = acc.retained_cells()
    assert after_flush < probes[200][0]  # 关闭后仅剩基线：留存进一步收缩
    assert acc.retained_bytes() < probes[200][1]


# ---------------------------------------------------------------------------
# 8. 构造与输入校验（malformed_input 全系确定性 ValueError）
# ---------------------------------------------------------------------------


def test_metric_spec_validation() -> None:
    with pytest.raises(ValueError, match="empty_metric_name"):
        MetricSpec("", "scalar")
    with pytest.raises(ValueError, match="unknown_metric_kind"):
        MetricSpec("x", _bad_kind("wrong"))
    with pytest.raises(ValueError, match="unknown_histogram_mode"):
        MetricSpec("x", "histogram", histogram_mode=_bad_mode("bogus"))
    with pytest.raises(ValueError, match="histogram_mode_only_for_histogram"):
        MetricSpec("x", "scalar", histogram_mode="sum")


def test_constructor_rejects_duplicate_and_empty_metrics() -> None:
    with pytest.raises(ValueError, match="duplicate_metric"):
        _acc(MetricSpec("cpu", "scalar"), MetricSpec("cpu", "counter"))
    with pytest.raises(ValueError, match="empty_metrics"):
        _acc()


def test_unknown_metric_and_kind_mismatch_rejected() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"), MetricSpec("h", "histogram"), MetricSpec("f", "detail"))
    with pytest.raises(ValueError, match="unknown_metric:nope"):
        acc.add_value(1_000, "nope", 1.0)
    with pytest.raises(ValueError, match="metric_kind_mismatch"):
        acc.add_value(1_000, "h", 1.0)
    with pytest.raises(ValueError, match="metric_kind_mismatch"):
        acc.add_histogram(1_000, "cpu", [1.0])
    with pytest.raises(ValueError, match="metric_kind_mismatch"):
        acc.add_detail(1_000, "h", "/a", {"x": 1})
    with pytest.raises(ValueError, match="metric_kind_mismatch"):
        acc.set_histogram_predecessor("cpu", [1.0], 500)


def test_malformed_scalar_and_histogram_rows_rejected() -> None:
    acc = _acc(MetricSpec("cpu", "scalar"), MetricSpec("h", "histogram"))
    for bad in (float("nan"), float("inf"), "3", True, None):
        with pytest.raises(ValueError, match="scalar_value_invalid"):
            acc.add_value(1_000, "cpu", cast(float, bad))
    with pytest.raises(ValueError, match="histogram_row_empty"):
        acc.add_histogram(1_000, "h", [])
    for bad_row in ([1.0, "x"], [1.0, float("nan")], [1.0, True]):
        with pytest.raises(ValueError, match="histogram_row_element_invalid"):
            acc.add_histogram(1_000, "h", _bad_row(bad_row))
    with pytest.raises(ValueError, match="histogram_row_not_sequence"):
        acc.add_histogram(1_000, "h", _bad_row(5.0))  # 非数组输入
    # 同流行宽不一致 → 确定性拒绝
    acc.add_histogram(1_000, "h", [1.0, 2.0])
    with pytest.raises(ValueError, match="histogram_row_width_mismatch"):
        acc.add_histogram(2_000, "h", [1.0, 2.0, 3.0])
    # 非法输入不残留状态：后续合法样本正常
    out = acc.add_histogram(2_000, "h", [3.0, 4.0]) + acc.flush()
    assert _metrics_of(out[0])["h"] == {"value": [2.0, 2.0], "series": {"": [2.0, 2.0]}}


def test_detail_value_must_be_json_serializable() -> None:
    acc = _acc(MetricSpec("f", "detail"))
    with pytest.raises(ValueError, match="detail_value_not_json"):
        acc.add_detail(1_000, "f", "/a", _bad_json({"不可序列化的集合"}))
