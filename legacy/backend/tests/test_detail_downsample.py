"""detail_downsample 收编后的存活契约（detail-pipeline-performance todo #7）。

决策：v1 分桶降采样部件（BucketTree/CounterSeries/HistogramSeries/plan_buckets/
downsample_tree）已被 ``detail_buckets.py`` 的 epoch 对齐累加器取代并删除，其专用
断言随实现一并退役（被取代语义无存活消费者）；本模块只保留 raw 表示仍消费的
窗口相对包络部件（GaugeSeries/bucket_index/bucket_timestamps/leaf_kind），故测试
仅覆盖这些存活契约。
"""
from backend.services.detail_downsample import (
    GaugeSeries,
    bucket_index,
    bucket_timestamp,
    bucket_timestamps,
    leaf_kind,
)

# 窗口 [0, 100)，4 桶（每桶 25s）。4 个桶起点时间戳恰好落在各自桶内。
START, END, COUNT = 0.0, 100.0, 4
TS = [bucket_timestamp(START, END, COUNT, i) for i in range(COUNT)]


def test_bucket_index():
    assert bucket_index(0.0, 0.0, 100.0, 4) == 0
    assert bucket_index(24.9, 0.0, 100.0, 4) == 0
    assert bucket_index(25.0, 0.0, 100.0, 4) == 1
    assert bucket_index(99.0, 0.0, 100.0, 4) == 3
    assert bucket_index(999.0, 0.0, 100.0, 4) == 3


def test_bucket_timestamps_are_window_relative_grid():
    assert bucket_timestamps(START, END, COUNT) == TS
    assert TS == [
        "1970-01-01T00:00:00+00:00",
        "1970-01-01T00:00:25+00:00",
        "1970-01-01T00:00:50+00:00",
        "1970-01-01T00:01:15+00:00",
    ]


def test_gauge_min_max_per_bucket():
    g = GaugeSeries(0.0, 100.0, 4)
    g.add(1.0, 10.0)
    g.add(2.0, 30.0)
    g.add(30.0, 5.0)
    assert g.payload()["max"] == [30.0, 5.0, None, None]
    assert g.payload()["min"] == [10.0, 5.0, None, None]


def test_leaf_kind_resolution():
    assert leaf_kind("rchar_speed", [1.0]) == "gauge"
    assert leaf_kind("read_bytes_total", [1.0]) == "counter"
    assert leaf_kind("ops_total", [1.0]) == "counter"
    assert leaf_kind("calls", [1.0]) == "counter"
    assert leaf_kind("read_hist", [[1.0]]) == "histogram"
    assert leaf_kind("paths", ["/a", "/b"]) == "static"
    assert leaf_kind("source", ["ephemeral"]) == "last"
    assert leaf_kind("alive", [True]) == "last"
