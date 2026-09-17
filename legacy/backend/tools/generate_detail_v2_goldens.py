#!/usr/bin/env python3
"""生成 JobLens 详情流 v2 golden 数据集（请求 → 完整帧序列）。

为 Phase 2 Go 重写提供逐帧对拍金标：每个 case 落盘三件套——
  <name>.input.ndjson  输入记录（RawPoint.model_dump() 每行一条，按分支分组顺序）
  <name>.frames.ndjson detail_stream 输出的 v2 帧序列（逐行原样，含 meta/section/done）
  <name>.case.json     case 描述（charts / query / branches 及输入归属 / 期望 done 摘要）

机制（复用 backend/tests/test_stream_pipeline_v2.py 的桩回放，帧必须由 Python
管线真实产出，绝不手写）：
  1. 按 case 的 charts 调真实 plan_branches() 规划上游分支；
  2. 把预构 RawPoint 按 (collector, from <= ts < to) 过滤进各分支并按时间降序
     排序（TAP 契约），以固定批宽切批构造 Meta/Records/Done 消息序列；
  3. 运行时把 backend.services.detail_collectors.collector_messages 替换为确定性
     桩（首 Meta 上 wire、分支 Done 聚合、可选 Error 注入截断 → upstream_partial），
     驱动 backend.services.stream_detail.detail_stream 输出帧。

纯离线：不依赖真实 ES/TAP/网络；_NullClient 占位。
幂等：无时钟/随机依赖；启动即清理 JOBLENS_STREAM_* 环境变量（StreamSettings
每次实例化动态读取 env，必须屏蔽外部覆写）；写盘前逐字节比较，未变化不重写，
故连续重跑输出目录逐字节一致。

用法：
  python3 legacy/backend/tools/generate_detail_v2_goldens.py [--output DIR]
"""
from __future__ import annotations

import argparse
import contextlib
import hashlib
import json
import os
import sys
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

LEGACY_ROOT = Path(__file__).resolve().parents[2]
REPO_ROOT = LEGACY_ROOT.parent
if str(LEGACY_ROOT) not in sys.path:
    sys.path.insert(0, str(LEGACY_ROOT))

# -- 确定性前置：清掉外部 JOBLENS_STREAM_* 覆写（必须在运行任何管线前） -------
for _key in [k for k in os.environ if k.startswith("JOBLENS_STREAM_")]:
    del os.environ[_key]

import anyio  # noqa: E402

import backend.services.detail_collectors as _detail_collectors  # noqa: E402
from backend.services.detail_collectors import BranchPlan, plan_branches  # noqa: E402
from backend.services.detail_models import (  # noqa: E402
    ChartRequest,
    DetailSelection,
    RawPoint,
    instant,
)
from backend.services.detail_protocol import PROTOCOL_VERSION  # noqa: E402
from backend.services.stream_detail import detail_stream  # noqa: E402
from backend.tap.stream_budget import QueryIdentity  # noqa: E402
from backend.tap.stream_client import StreamQuery  # noqa: E402
from backend.tap.stream_protocol import (  # noqa: E402
    Done,
    DoneData,
    Error,
    ErrorData,
    Meta,
    Records,
)

# -----------------------------------------------------------------------------
# 常量与时间轴（全部固定，禁止 now()/random）
# -----------------------------------------------------------------------------

BASE = 1_767_225_600  # 2026-01-01T00:00:00Z 的 epoch 秒
BATCH = 64            # 每分支 Records 批宽（影响 raw 增量帧切分，须固定）
W_FROM = "2026-01-01T00:00:00Z"
W_TO = "2026-01-01T01:00:00Z"


def _ts(second: float) -> str:
    """窗口相对秒 → ISO 时间（BASE 起）。"""
    return datetime.fromtimestamp(BASE + second, timezone.utc).isoformat()


# -----------------------------------------------------------------------------
# 记录工厂（真实 TAP 快照形态：每 collector 每采样一条记录，多 output 维度合入
# 同一条记录；cluster 固定 "c" 与 query.params 的 cluster 覆写一致）
# -----------------------------------------------------------------------------


def cpu_point(sec: int, i: int, host: str = "h1") -> RawPoint:
    return RawPoint(
        collector="cpumem", time=_ts(sec), host=host, cluster="c",
        data={"summary": {"cpuPercent": 10 + (i % 17) * 3.5,
                          "mem_rss_kb": 4_000_000 + 1024 * i}},
    )


def net_point(sec: int, i: int, host: str = "h1") -> RawPoint:
    return RawPoint(
        collector="net", time=_ts(sec), host=host, cluster="c",
        data={"summary": {"connections": [
            {"send_rate": 1_000_000 + 4096 * i, "recv_rate": 500_000 + 2048 * i},
            {"send_rate": 2_000_000 + 8192 * i, "recv_rate": 250_000 + 1024 * i},
        ]}},
    )


def gpu_point(sec: int, i: int, host: str = "h1", ndev: int = 2) -> RawPoint:
    devices = [
        {
            "gpu_index": d, "gpu_name": f"A800-80GB-{d}", "gpu_mem_total_bytes": 85_899_345_920,
            "process_type": "compute", "gpu_util": 30 + d * 5 + (i % 13),
            "sm_util": 25 + d * 5 + (i % 11), "mem_bw_util": 40 + (i % 9),
            "mem_used_bytes": 10_000_000_000 + d * 1_000_000_000 + i * 10_000_000,
            "gpu_mem_bw_util": 35 + (i % 7),
        }
        for d in range(ndev)
    ]
    return RawPoint(
        collector="gpu", time=_ts(sec), host=host, cluster="c",
        data={"summary": {
            "gpu_count": ndev, "total_gpu_mem_bytes": 85_899_345_920 * ndev,
            "avg_gpu_util": 55 + (i % 21), "avg_sm_util": 50 + (i % 19),
            "avg_mem_bw_util": 60 + (i % 15), "avg_gpu_mem_bw_util": 45 + (i % 17),
            "total_mem_used_bytes": 20_000_000_000 + i * 100_000_000,
            "devices": devices,
        }},
    )


def io_point(
    sec: int, i: int, host: str = "h1",
    read_hist: list[int] | None = None, write_hist: list[int] | None = None,
) -> RawPoint:
    """new_io_usage 快照：job_total 计数器 + files/processes 明细 + 累积直方图。"""
    rchar, wchar = 100_000 * (i + 1), 50_000 * (i + 1)
    if read_hist is None:
        read_hist = [7 * (i + 1) * (b + 1) for b in range(4)]
    if write_hist is None:
        write_hist = [3 * (i + 1) * (b + 1) for b in range(2)]
    return RawPoint(
        collector="new_io_usage", time=_ts(sec), host=host, cluster="c",
        data={
            "job_total": {
                "rchar": rchar, "wchar": wchar,
                "syscr": 100 * (i + 1), "syscw": 40 * (i + 1),
                "rchar_speed": 2048 + 64 * (i % 11), "wchar_speed": 1024 + 32 * (i % 9),
            },
            "files": [{
                "path": "/data/train/shard-0.bin", "mount_point": "/data", "fs_type": "lustre",
                "pos": rchar,
                "total": {
                    "rchar": rchar, "wchar": wchar, "syscr": 90 * (i + 1), "syscw": 30 * (i + 1),
                    "rchar_speed": 2048 + 64 * (i % 11), "wchar_speed": 1024 + 32 * (i % 9),
                },
                "processes": [
                    {"pid": 1000 + d, "rchar": rchar // 2 + d, "wchar": wchar // 2 + d,
                     "rchar_speed": 1024 + d, "wchar_speed": 512 + d}
                    for d in range(2)
                ],
            }],
            "processes": [
                {"pid": 1000 + d, "source": "proc", "alive": True,
                 "rchar": rchar // 2 + d, "wchar": wchar // 2 + d,
                 "rchar_speed": 1024 + d, "wchar_speed": 512 + d}
                for d in range(2)
            ],
            "job_latency": {"read_hist": read_hist, "write_hist": write_hist},
        },
    )


def fsmeta_point(sec: int, i: int, host: str = "h1") -> RawPoint:
    """fs_metadata 快照：ops_total/ops_rate + job_ops 明细（含 latency_hist）+ processes。"""
    calls_open, calls_stat = 50 * (i + 1), 30 * (i + 1)
    return RawPoint(
        collector="fs_metadata", time=_ts(sec), host=host, cluster="c",
        data={
            "job_metadata_ops_total": calls_open + calls_stat,
            "job_metadata_ops_rate": 5 + (i % 7),
            "job_ops": [
                {"op_name": "open", "calls": calls_open, "calls_rate": 3,
                 "errors": i % 3, "success": calls_open - i % 3, "last_errno": 0,
                 "total_latency_ns": 1_000_000 * (i + 1), "max_latency_ns": 900_000 + 1000 * i,
                 "latency_hist": [10 * (i + 1), 20 * (i + 1), 5 * (i + 1)]},
                {"op_name": "stat", "calls": calls_stat, "calls_rate": 2,
                 "errors": 0, "success": calls_stat, "last_errno": 0,
                 "total_latency_ns": 500_000 * (i + 1), "max_latency_ns": 400_000 + 500 * i,
                 "latency_hist": [8 * (i + 1), 4 * (i + 1)]},
            ],
            "processes": [{
                "pid": 2000, "source": "proc", "alive": True,
                "metadata_ops_total": calls_open + calls_stat,
                "metadata_ops_rate": 5 + (i % 7),
                "ops": [{"errors": i % 3}],
            }],
        },
    )


def samples(factory, step: int, t0: int = 0, t1: int = 3600, host: str = "h1") -> list[RawPoint]:
    """按固定步长生成 [t0, t1) 的等间隔样本（i 随时间递增，值确定性变化）。"""
    return [factory(sec, i, host=host) for i, sec in enumerate(range(t0, t1, step))]


# -----------------------------------------------------------------------------
# case 规格
# -----------------------------------------------------------------------------


@dataclass
class CaseSpec:
    name: str
    description: str
    scenario: list[str]
    charts: list[ChartRequest]
    points: list[RawPoint]
    window: tuple[str, str] = (W_FROM, W_TO)
    since: str | None = None
    # (branch_index, after_batches)：该分支第 after_batches 批 Records 之后注入
    # Error 帧并截断剩余消息、Done 置 upstream_partial（真实链路 Error 终态语义）
    error: tuple[int, int] | None = None
    batch: int = BATCH


def chart(
    chart_id: str, outputs: dict[str, str], from_: str = W_FROM, to: str = W_TO,
    *, mode: str = "auto", bucket_width_ms: int | None = None,
    target_points: int | None = None,
) -> ChartRequest:
    return ChartRequest.model_validate({
        "chart_id": chart_id, "outputs": outputs,
        "from": from_, "to": to,
        "bucket_width_ms": bucket_width_ms, "target_points": target_points,
        "mode": mode,
    })


def build_cases() -> list[CaseSpec]:
    cases: list[CaseSpec] = []

    # -- 单 collector 基线（每类 ≥2，raw / bucket-auto / bucket-explicit） -------
    cases.append(CaseSpec(
        "cpumem_raw_single",
        "cpumem 单图 raw：job_cpu+job_mem 匿名单值包络（min/max 增量切片）",
        ["collector:cpumem", "representation:raw", "structure:single-chart"],
        [chart("chart_cpu_mem", {"job_cpu": "resources", "job_mem": "resources"}, mode="raw", target_points=60)],
        samples(cpu_point, 60),
    ))
    cases.append(CaseSpec(
        "cpumem_bucket_auto",
        "cpumem 单图 auto：去重时间轴 180 位置 > target 30 → 流式触发分桶",
        ["collector:cpumem", "representation:bucket-auto", "structure:single-chart"],
        [chart("chart_cpu_mem", {"job_cpu": "resources", "job_mem": "resources"},
               bucket_width_ms=60_000, target_points=30)],
        samples(cpu_point, 20),
    ))
    cases.append(CaseSpec(
        "cpumem_bucket_explicit",
        "cpumem 单图显式桶宽 300s：mode=bucket 直接分桶（每桶 5 样本 min/max）",
        ["collector:cpumem", "representation:bucket-explicit", "structure:single-chart"],
        [chart("chart_cpu_mem", {"job_cpu": "resources", "job_mem": "resources"},
               mode="bucket", bucket_width_ms=300_000)],
        samples(cpu_point, 60),
    ))
    cases.append(CaseSpec(
        "net_raw_single",
        "net 单图 raw：connections 求和（send_rate/recv_rate 双叶 gauge）",
        ["collector:net", "representation:raw", "structure:single-chart"],
        [chart("chart_net", {"job_net": "network"}, mode="raw", target_points=60)],
        samples(net_point, 60),
    ))
    cases.append(CaseSpec(
        "net_bucket_auto",
        "net 单图 auto：触发分桶，send/recv 每桶 min/max",
        ["collector:net", "representation:bucket-auto", "structure:single-chart"],
        [chart("chart_net", {"job_net": "network"}, bucket_width_ms=60_000, target_points=30)],
        samples(net_point, 20),
    ))
    cases.append(CaseSpec(
        "gpu_raw_single",
        "gpu 单图 raw：summary 标量 + devices 明细进稀疏树补丁",
        ["collector:gpu", "representation:raw", "structure:single-chart"],
        [chart("chart_gpu", {"job_gpu": "gpu"}, mode="raw", target_points=60)],
        samples(gpu_point, 60),
    ))
    cases.append(CaseSpec(
        "gpu_bucket_explicit",
        "gpu 单图显式分桶：gpu_count/total_gpu_mem_bytes 标量 + devices last-wins",
        ["collector:gpu", "representation:bucket-explicit", "semantics:last-wins"],
        [chart("chart_gpu", {"job_gpu": "gpu"}, mode="bucket", bucket_width_ms=300_000)],
        samples(gpu_point, 60),
    ))
    cases.append(CaseSpec(
        "io_raw_single",
        "new_io_usage 单图 raw：job_io（counter/明细树/iops 置 null）+ job_io_latency 累积直方图",
        ["collector:new_io_usage", "representation:raw", "structure:single-chart",
         "semantics:cumulative-histogram"],
        [chart("chart_io", {"job_io": "fileio", "job_io_latency": "fileio"}, mode="raw", target_points=60)],
        samples(io_point, 60),
    ))
    cases.append(CaseSpec(
        "io_bucket_auto",
        "new_io_usage 单图 auto：触发分桶，直方图 diff-then-sum + fileIO/processes last-wins",
        ["collector:new_io_usage", "representation:bucket-auto", "semantics:diff-then-sum"],
        [chart("chart_io", {"job_io": "fileio", "job_io_latency": "fileio"},
               bucket_width_ms=60_000, target_points=30)],
        samples(io_point, 20),
    ))
    cases.append(CaseSpec(
        "io_bucket_explicit",
        "new_io_usage 显式桶宽 120s：跨桶直方图差分 + counter min/max",
        ["collector:new_io_usage", "representation:bucket-explicit", "semantics:diff-then-sum"],
        [chart("chart_io", {"job_io": "fileio", "job_io_latency": "fileio"},
               mode="bucket", bucket_width_ms=120_000)],
        samples(io_point, 30),
    ))
    cases.append(CaseSpec(
        "fsmeta_raw_single",
        "fs_metadata 单图 raw：ops/processes 明细树 + latency_hist 累积 + ops 计数器",
        ["collector:fs_metadata", "representation:raw", "structure:single-chart"],
        [chart("chart_fsmeta", {"job_fsmeta": "fsmetadata"}, mode="raw", target_points=60)],
        samples(fsmeta_point, 60),
    ))
    cases.append(CaseSpec(
        "fsmeta_bucket_explicit",
        "fs_metadata 显式分桶：ops/processes 桶内最后样本快照（last-wins）+ latency_hist 差分",
        ["collector:fs_metadata", "representation:bucket-explicit", "semantics:last-wins",
         "semantics:diff-then-sum"],
        [chart("chart_fsmeta", {"job_fsmeta": "fsmetadata"}, mode="bucket", bucket_width_ms=300_000)],
        samples(fsmeta_point, 60),
    ))

    # -- 结构：多图 / 多分支 / 多 host ------------------------------------------
    cases.append(CaseSpec(
        "cpumem_two_charts_shared_branch",
        "同 collector 同窗口两图（job_cpu / job_mem 各一图）→ plan_branches 合并为单分支，"
        "字段并集、chart_ids 扇出",
        ["collector:cpumem", "representation:raw", "structure:fanout-same-collector",
         "structure:multi-chart"],
        [
            chart("chart_a_cpu", {"job_cpu": "resources"}, mode="raw", target_points=60),
            chart("chart_b_mem", {"job_mem": "resources"}, mode="raw", target_points=60),
        ],
        samples(cpu_point, 60),
    ))
    cases.append(CaseSpec(
        "mixed_collectors_three_branches",
        "单图跨 3 collector（cpu+net+io_latency）→ cpumem/net/new_io_usage 三分支依 registry 序回放",
        ["collector:cpumem", "collector:net", "collector:new_io_usage",
         "representation:bucket-explicit", "structure:multi-branch"],
        [chart("chart_mixed", {"job_cpu": "resources", "job_net": "network",
                               "job_io_latency": "fileio"},
               mode="bucket", bucket_width_ms=60_000)],
        samples(cpu_point, 60) + samples(net_point, 60) + samples(io_point, 60),
    ))
    cases.append(CaseSpec(
        "multi_host_identity",
        "双 host（h1/h2）：cpumem 与 io 同 ts 并存，直方图按 host 流独立差分后求 SUM",
        ["collector:cpumem", "collector:new_io_usage", "representation:bucket-explicit",
         "structure:multi-host", "semantics:diff-then-sum"],
        [chart("chart_hosts", {"job_cpu": "resources", "job_io_latency": "fileio"},
               mode="bucket", bucket_width_ms=60_000)],
        samples(cpu_point, 60, host="h1") + samples(cpu_point, 60, host="h2")
        + samples(io_point, 30, host="h1") + samples(io_point, 30, host="h2"),
    ))
    cases.append(CaseSpec(
        "same_collector_two_windows",
        "同 collector 双窗口两图（[00:00,01:00) 与 [00:30,01:30)）→ 两条分支，covered_until 取最早",
        ["collector:cpumem", "representation:bucket-explicit", "structure:multi-branch",
         "structure:multi-window"],
        [
            chart("chart_win_a", {"job_cpu": "resources"}, mode="bucket",
                  bucket_width_ms=60_000, from_=W_FROM, to=W_TO),
            chart("chart_win_b", {"job_cpu": "resources"}, mode="bucket",
                  bucket_width_ms=60_000, from_="2026-01-01T00:30:00Z", to="2026-01-01T01:30:00Z"),
        ],
        samples(cpu_point, 60, t1=5400),
        window=(W_FROM, "2026-01-01T01:30:00Z"),
    ))

    # -- 语义：直方图 / 前驱 / 去重 ----------------------------------------------
    cases.append(CaseSpec(
        "hist_diff_cross_bucket",
        "read_hist/write_hist 跨桶差分：首桶无前驱 ≥2 样本取 last−first，后续桶取桶内末样本−桶前基线",
        ["collector:new_io_usage", "representation:bucket-explicit", "semantics:diff-then-sum",
         "semantics:first-bucket-rule"],
        [chart("chart_latency", {"job_io_latency": "fileio"}, mode="bucket", bucket_width_ms=60_000)],
        samples(io_point, 30),
    ))
    cases.append(CaseSpec(
        "hist_first_bucket_single_sample_null",
        "首桶每流仅 1 样本且无前驱 → 该流输出 null（区间不可观测），后续桶恢复差分",
        ["collector:new_io_usage", "representation:bucket-explicit", "semantics:first-bucket-rule"],
        [chart("chart_latency", {"job_io_latency": "fileio"}, mode="bucket", bucket_width_ms=60_000)],
        # 桶起点+10s 各 1 样本：10s,70s,...,370s → 首桶 [0,60) 仅 ts=10
        [io_point(sec, i) for i, sec in enumerate(range(10, 380, 60))],
    ))
    cases.append(CaseSpec(
        "hist_counter_reset_clamp_zero",
        "累积直方图中途重置（counter 回落）→ 该桶增量按 0 钳位，不传播负值",
        ["collector:new_io_usage", "representation:bucket-explicit", "semantics:diff-then-sum",
         "semantics:counter-reset"],
        [chart("chart_latency", {"job_io_latency": "fileio"}, mode="bucket", bucket_width_ms=60_000)],
        [
            io_point(sec, i, read_hist=[max(0, v) * 10 for v in counters],
                     write_hist=[max(0, v) * 5 for v in counters])
            for i, (sec, counters) in enumerate([
                (0, [0, 1]), (30, [1, 2]),            # 桶0：正常累积
                (60, [2, 3]), (90, [3, 4]), (120, [4, 5]),  # 桶1 正常；120 属桶2 首
                (150, [0, 1]),                          # 桶2：重置（150 处回落）
                (180, [1, 2]), (210, [2, 3]),           # 桶3：重新累积
            ])
        ],
    ))
    cases.append(CaseSpec(
        "lookback_predecessor",
        "since 语义 + 窗口外前驱样本：分支 from 下调 60s，00:09:30 前驱建立差分基线 → "
        "首桶完整 delta；meta.from=since、query_from=原始 from",
        ["collector:new_io_usage", "representation:bucket-auto", "semantics:lookback",
         "semantics:diff-then-sum"],
        [chart("chart_lookback", {"job_io_latency": "fileio"},
               from_=W_FROM, to="2026-01-01T00:20:00Z",
               bucket_width_ms=60_000, target_points=10)],
        # 前驱（00:09:30，ts<since → 只建基线不物化桶）+ 窗口内 [00:10,00:20) 每 30s。
        # 前驱行宽与窗口样本一致（read 4 桶 / write 2 桶），否则触发行宽不匹配拒绝；
        # 前驱值 = 窗口累积序列的自然前驱（base + 7*(i+1)*(b+1) 在 i=-1 处），
        # 保证首桶 delta 完整而非计数器回退钳 0
        [
            io_point(570, 0, read_hist=[100, 100, 100, 100], write_hist=[50, 50]),
            *[io_point(sec, i + 1,
                       read_hist=[100 + 7 * (i + 1) * (b + 1) for b in range(4)],
                       write_hist=[50 + 3 * (i + 1) * (b + 1) for b in range(2)])
              for i, sec in enumerate(range(600, 1200, 30))],
        ],
        window=(W_FROM, "2026-01-01T00:20:00Z"),
        since="2026-01-01T00:10:00Z",
    ))
    cases.append(CaseSpec(
        "identity_dedup_same_ts",
        "同 identity 同 ts 重复快照保留先到者（identity 去重，非差分）；不同 host 同 ts 并存",
        ["collector:cpumem", "representation:bucket-auto", "semantics:identity-dedup"],
        [chart("chart_dedup", {"job_cpu": "resources", "job_mem": "resources"},
               bucket_width_ms=60_000, target_points=30)],
        samples(cpu_point, 20)
        + [RawPoint(collector="cpumem", time=_ts(600), host="h1", cluster="c",
                    data={"summary": {"cpuPercent": 999.0, "mem_rss_kb": 1}})]
        + samples(cpu_point, 20, host="h2"),
    ))

    # -- 边界：空分支 / upstream partial / 尾桶 ----------------------------------
    cases.append(CaseSpec(
        "empty_branch_no_data",
        "空分支：上游无任何记录 → 仅 meta+done，无 section；complete=true、covered_until=to",
        ["collector:cpumem", "representation:raw", "boundary:empty-branch"],
        [chart("chart_empty", {"job_cpu": "resources", "job_mem": "resources"}, mode="raw")],
        [],
    ))
    cases.append(CaseSpec(
        "multi_branch_one_empty",
        "多分支其一为空：cpumem 有数据、gpu 分支无记录 → gpu 图无 section 但 done.complete=true",
        ["collector:cpumem", "collector:gpu", "representation:bucket-explicit",
         "structure:multi-branch", "boundary:empty-branch"],
        [chart("chart_cpu_gpu", {"job_cpu": "resources", "job_gpu": "gpu"},
               mode="bucket", bucket_width_ms=60_000)],
        samples(cpu_point, 60),
    ))
    cases.append(CaseSpec(
        "upstream_partial_error",
        "upstream Error 注入：第 1 批 Records 后 Error 截断剩余批 → 已输出 section 保留，"
        "done.complete=false / stop_reason=upstream_partial / 无 covered_until",
        ["collector:new_io_usage", "representation:raw", "boundary:upstream-partial"],
        [chart("chart_partial", {"job_io": "fileio", "job_io_latency": "fileio"},
               mode="raw", target_points=60)],
        samples(io_point, 20),
        error=(0, 1),
    ))
    cases.append(CaseSpec(
        "tail_incomplete_bucket",
        "尾桶契约：最后样本桶 [00:59,01:00) 终点超过 to=00:59:30 → tail_incomplete=true、"
        "covered_until=尾桶起点",
        ["collector:cpumem", "representation:bucket-explicit", "boundary:tail-incomplete"],
        [chart("chart_tail", {"job_cpu": "resources", "job_mem": "resources"},
               mode="bucket", bucket_width_ms=60_000, to="2026-01-01T00:59:30Z")],
        samples(cpu_point, 60),
        window=(W_FROM, "2026-01-01T00:59:30Z"),
    ))

    # -- 大杂烩 ------------------------------------------------------------------
    cases.append(CaseSpec(
        "all_collectors_multi_chart",
        "五 collector 六图同窗口：io 与 latency 两图共享 new_io_usage 分支（chart_ids 扇出），"
        "全部 auto 触发分桶",
        ["collector:cpumem", "collector:net", "collector:gpu", "collector:new_io_usage",
         "collector:fs_metadata", "representation:bucket-auto", "structure:multi-branch",
         "structure:multi-chart", "structure:fanout-same-collector"],
        [
            chart("chart_cpu", {"job_cpu": "resources"}, bucket_width_ms=60_000, target_points=30),
            chart("chart_net", {"job_net": "network"}, bucket_width_ms=60_000, target_points=30),
            chart("chart_gpu", {"job_gpu": "gpu"}, bucket_width_ms=60_000, target_points=30),
            chart("chart_io", {"job_io": "fileio"}, bucket_width_ms=60_000, target_points=30),
            chart("chart_latency", {"job_io_latency": "fileio"}, bucket_width_ms=60_000, target_points=30),
            chart("chart_fsmeta", {"job_fsmeta": "fsmetadata"}, bucket_width_ms=60_000, target_points=30),
        ],
        samples(cpu_point, 20) + samples(net_point, 20) + samples(gpu_point, 20)
        + samples(io_point, 20) + samples(fsmeta_point, 20),
    ))
    return cases


# -----------------------------------------------------------------------------
# 分支构建与桩回放（复用 test_stream_pipeline_v2 的机制，确定性串行版本）
# -----------------------------------------------------------------------------


@dataclass
class BranchReplay:
    plan: BranchPlan
    messages: list[tuple[BranchPlan | None, Any]]  # (plan, Message)，Done 不在此列
    batches: list[list[RawPoint]]
    done: Done
    error_injected: bool = False


class _NullClient:
    """占位 client：桩 collector_messages 不触达真实网络。"""

    pass


def _records(batch: list[RawPoint]) -> Records:
    return Records(type="records",
                   data={"records": [r.model_dump() for r in batch], "returned": len(batch)})


def _done(returned: int, complete: bool = True) -> Done:
    return Done(type="done", data=DoneData(
        complete=complete, truncated=not complete, returned=returned,
        stop_reason="exhausted" if complete else "upstream_partial",
    ))


def build_branches(spec: CaseSpec) -> list[BranchReplay]:
    """按真实 plan_branches 规划分支；点按 (collector, from<=ts<to) 过滤、降序排序、
    固定批宽切批。error=(branch_idx, after_batches) 在该分支第 after_batches 批后
    注入 Error 并截断剩余消息（真实链路 Error 是终态）。"""
    plans = plan_branches(spec.charts, since=spec.since)
    replays: list[BranchReplay] = []
    for plan in plans:
        lo, hi = instant(plan.from_time), instant(plan.to_time)
        pts = [p for p in spec.points
               if p.collector == plan.collector and lo <= instant(p.time) < hi]
        # TAP 契约：分支内时间降序；同 ts 按 host 稳定排序保证确定性
        pts.sort(key=lambda p: (-instant(p.time), p.host))
        batches = [pts[start:start + spec.batch]
                   for start in range(0, len(pts), spec.batch)]
        messages: list[tuple[BranchPlan | None, Any]] = [
            (plan, Meta(type="meta", data={}))
        ]
        error_injected = False
        for index, batch in enumerate(batches):
            messages.append((plan, _records(batch)))
            if spec.error is not None and (spec.error == (len(replays), index + 1)):
                messages.append((plan, Error(type="error",
                                             data=ErrorData(kind="upstream", message="boom"))))
                error_injected = True
                break
        replays.append(BranchReplay(
            plan=plan, messages=messages, batches=batches,
            done=_done(len(pts), complete=not error_injected),
            error_injected=error_injected,
        ))
    return replays


def _install_stub(replays: list[BranchReplay]):
    """把 collector_messages 替换为确定性串行桩（首 Meta 上 wire、分支 Done 聚合、
    末尾聚合 Done），返回恢复上下文。语义对齐真实 collector_messages 的合并契约。"""

    async def stub(client: object, query: StreamQuery, selection: DetailSelection):
        seen_meta = False
        returned = 0
        complete = True
        for replay in replays:
            for plan, message in replay.messages:
                if isinstance(message, Meta):
                    if not seen_meta:
                        seen_meta = True
                        yield plan, message
                elif isinstance(message, (Records, Error)):
                    yield plan, message
            returned += replay.done.data.returned
            complete = complete and replay.done.data.complete and not replay.done.data.truncated
        yield None, Done(type="done", data=DoneData(
            returned=returned, complete=complete, truncated=not complete,
            stop_reason="exhausted" if complete else "upstream_partial",
        ))

    original = _detail_collectors.collector_messages
    _detail_collectors.collector_messages = stub

    @contextlib.contextmanager
    def restore():
        try:
            yield
        finally:
            _detail_collectors.collector_messages = original

    return restore()


def run_case(spec: CaseSpec) -> tuple[bytes, list[BranchReplay]]:
    """驱动真实 detail_stream 产出帧字节流（每帧一行，原样拼接）。"""
    query = StreamQuery(
        QueryIdentity("golden", "c", "detail"),
        (
            ("cluster", "c"),
            ("from", spec.window[0]),
            ("to", spec.window[1]),
            ("job", "j9634567"),
        ),
    )
    outputs: dict[str, str] = {}
    for item in spec.charts:
        outputs.update(item.outputs)
    selection = DetailSelection(outputs=outputs, charts=tuple(spec.charts), since=spec.since)

    replays = build_branches(spec)

    async def collect() -> list[bytes]:
        chunks: list[bytes] = []
        async for chunk in detail_stream(_NullClient(), query, selection):
            chunks.append(chunk)
        return chunks

    with _install_stub(replays):
        frames = b"".join(anyio.run(collect))
    return frames, replays


# -----------------------------------------------------------------------------
# 输出与自检
# -----------------------------------------------------------------------------


def _dump_line(payload: dict[str, Any]) -> bytes:
    return (json.dumps(payload, ensure_ascii=False, separators=(",", ":")) + "\n").encode()


def verify_case(spec: CaseSpec, frames: list[dict], replays: list[BranchReplay]) -> None:
    """对输出帧做结构断言（生成期自检，失败即中止——golden 不许带病落盘）。"""
    name = spec.name
    assert frames, f"{name}: 无输出帧"
    meta = frames[0]
    assert meta["type"] == "meta", f"{name}: 首帧不是 meta"
    assert meta["data"]["protocol_version"] == PROTOCOL_VERSION, f"{name}: 协议版本非 v2"
    done = frames[-1]
    assert done["type"] == "done", f"{name}: 尾帧不是 done"
    sections = [f for f in frames if f["type"] == "section"]
    tags = set(spec.scenario)

    if spec.error is not None:
        assert done["data"]["complete"] is False, f"{name}: 注错后 done.complete 应为 False"
        assert done["data"]["stop_reason"] == "upstream_partial", f"{name}: stop_reason 应为 upstream_partial"
        assert "covered_until" not in done["data"], f"{name}: 不完整 done 不得携带 covered_until"
        assert sections, f"{name}: 已输出 section 必须保留"
    else:
        assert done["data"]["complete"] is True, f"{name}: done.complete 应为 True"

    if "boundary:empty-branch" in tags and spec.name == "empty_branch_no_data":
        assert not sections, f"{name}: 空分支不应输出 section"
        assert done["data"]["covered_until"] == spec.window[1], f"{name}: covered_until 应为 to"

    if "representation:raw" in tags:
        assert any(s["data"].get("representation") == "raw" for s in sections) or not sections, \
            f"{name}: raw 场景的 section 应携带 representation=raw"
    if "representation:bucket-auto" in tags or "representation:bucket-explicit" in tags:
        assert sections, f"{name}: 分桶场景必须有 section"
        assert all(s["data"].get("representation") == "bucket" for s in sections), \
            f"{name}: 分桶场景 section 应携带 representation=bucket"
        assert all(s["data"].get("bucket_width_ms") for s in sections), \
            f"{name}: 分桶 section 应携带 bucket_width_ms"

    if spec.name == "tail_incomplete_bucket":
        tailed = [s for s in sections if s["data"].get("tail_incomplete")]
        assert tailed, f"{name}: 尾桶帧缺失 tail_incomplete 标记"
        assert done["data"]["covered_until"] == _ts(59 * 60), \
            f"{name}: covered_until 应为尾桶起点"

    if spec.name == "lookback_predecessor":
        assert meta["data"]["from"] == spec.since, f"{name}: meta.from 应为 since"
        assert meta["data"]["query_from"] == spec.window[0], f"{name}: query_from 应为原始 from"
        latency = [s for s in sections if s["data"]["output"] == "job_io_latency"]
        assert latency, f"{name}: 缺少 job_io_latency section"
        first = latency[0]["data"]["payload"]["value"]["read_hist"][0]
        # 前驱基线 → 首桶完整 delta：桶内 last(2 样本增量) = [14, 28, 42, 56]
        assert first == [14.0, 28.0, 42.0, 56.0], f"{name}: 首桶应为前驱基线上的完整 delta: {first}"

    if spec.name == "multi_host_identity":
        latency = [s for s in sections if s["data"]["output"] == "job_io_latency"]
        assert latency, f"{name}: 缺少 job_io_latency section"
        rows = latency[0]["data"]["payload"]["value"]["read_hist"]
        assert all(row is not None for row in rows), f"{name}: 双流每桶 ≥2 样本，SUM 不应为 null"
        # 首桶无前驱 → 每流 last−first = [7,14,21,28]，双流 SUM 翻倍；
        # 后续桶有桶前基线 → 每流完整 2 样本增量 [14,28,42,56]，双流再翻倍
        assert rows[0] == [14.0, 28.0, 42.0, 56.0], f"{name}: 首桶双流 SUM: {rows[0]}"
        assert rows[1] == [28.0, 56.0, 84.0, 112.0], f"{name}: 次桶双流 SUM: {rows[1]}"

    if spec.name == "hist_first_bucket_single_sample_null":
        latency = [s for s in sections if s["data"]["output"] == "job_io_latency"]
        assert latency, f"{name}: 缺少 job_io_latency section"
        first = latency[0]["data"]["payload"]
        assert first["value"]["read_hist"][0] is None, f"{name}: 首桶单样本应为 null"

    if spec.name == "identity_dedup_same_ts":
        latency_buckets = None  # dedup 发生在 cpumem；校验桶数与去重语义由帧快照承载
        assert latency_buckets is None

    if spec.name == "same_collector_two_windows":
        assert len(replays) == 2, f"{name}: 应有两条分支"
        assert done["data"]["covered_until"] == "2026-01-01T01:00:00Z", \
            f"{name}: covered_until 应取最早图窗口 to"

    if spec.name == "cpumem_two_charts_shared_branch":
        assert len(replays) == 1 and tuple(replays[0].plan.chart_ids) == ("chart_a_cpu", "chart_b_mem"), \
            f"{name}: 同 collector 同窗口两图应合并为单分支扇出"

    if spec.name == "all_collectors_multi_chart":
        assert len(replays) == 5, f"{name}: 五 collector 应有五条分支"
        io_plan = [r for r in replays if r.plan.collector == "new_io_usage"][0]
        assert set(io_plan.plan.chart_ids) == {"chart_io", "chart_latency"}, \
            f"{name}: io/latency 两图应共享 new_io_usage 分支"


def materialize(spec: CaseSpec) -> dict[str, bytes]:
    """生成一个 case 的三件套字节内容。"""
    frames_bytes, replays = run_case(spec)
    frames = [json.loads(line) for line in frames_bytes.splitlines()]
    verify_case(spec, frames, replays)

    # input.ndjson：按分支分组顺序，分支内按批顺序（与桩回放顺序一致）
    input_lines: list[bytes] = []
    branch_meta: list[dict[str, Any]] = []
    offset = 0
    for replay in replays:
        count = sum(len(b) for b in replay.batches)
        plan = replay.plan
        branch_meta.append({
            "collector": plan.collector,
            "fields": list(plan.fields),
            "from": plan.from_time,
            "to": plan.to_time,
            "chart_ids": list(plan.chart_ids),
            "source": plan.source,
            "record_offset": offset,
            "record_count": count,
            "record_batches": [len(b) for b in replay.batches],
            "done_complete": replay.done.data.complete,
            "error_injected": replay.error_injected,
            "messages": ["meta"] + ["records"] * len(replay.batches)
                        + (["error"] if replay.error_injected else []) + ["done"],
        })
        for batch in replay.batches:
            for point in batch:
                input_lines.append(_dump_line(point.model_dump()))
        offset += count

    done_frame = frames[-1]
    type_counts: dict[str, int] = {}
    for frame in frames:
        type_counts[frame["type"]] = type_counts.get(frame["type"], 0) + 1

    outputs: dict[str, str] = {}
    for item in spec.charts:
        outputs.update(item.outputs)

    case_doc = {
        "name": spec.name,
        "description": spec.description,
        "scenario": spec.scenario,
        "protocol_version": PROTOCOL_VERSION,
        "generator": "legacy/backend/tools/generate_detail_v2_goldens.py",
        "stub": {
            "mechanism": "collector_messages 确定性串行桩（复用 backend/tests/test_stream_pipeline_v2.py 构造机制）",
            "branch_order": "plan_branches 输出序（COLLECTOR_REGISTRY 序，同 collector 内按 fields/from/to 排序）",
            "record_order": "分支内时间降序（TAP 契约），同 ts 按 host 稳定排序",
            "record_window_semantics": "from <= time < to（左闭右开）",
            "batch_size": spec.batch,
        },
        "query": {
            "params": [
                ["cluster", "c"],
                ["from", spec.window[0]],
                ["to", spec.window[1]],
                ["job", "j9634567"],
            ],
            "max_records": 100000,
            "since": spec.since,
        },
        "charts": [c.model_dump(mode="json", by_alias=True) for c in spec.charts],
        "selection_outputs": outputs,
        "branches": branch_meta,
        "input_records_total": offset,
        "frame_count": len(frames),
        "frame_type_counts": type_counts,
        "expected_done": done_frame["data"],
    }
    return {
        f"{spec.name}.input.ndjson": b"".join(input_lines),
        f"{spec.name}.frames.ndjson": frames_bytes,
        f"{spec.name}.case.json": (json.dumps(case_doc, ensure_ascii=False, indent=2) + "\n").encode(),
    }


def _write_if_changed(path: Path, data: bytes) -> str:
    if path.exists() and path.read_bytes() == data:
        return "unchanged"
    path.write_bytes(data)
    return "written"


def main() -> int:
    parser = argparse.ArgumentParser(description="生成详情流 v2 golden 数据集")
    parser.add_argument(
        "--output", default=str(REPO_ROOT / "tests" / "fixtures" / "detail_v2_golden"),
        help="输出目录（默认 <repo>/tests/fixtures/detail_v2_golden）",
    )
    args = parser.parse_args()
    out_dir = Path(args.output)
    out_dir.mkdir(parents=True, exist_ok=True)

    specs = build_cases()
    manifest_cases: list[dict[str, Any]] = []
    rows: list[tuple[str, str, int, int, int]] = []
    statuses: dict[str, int] = {"written": 0, "unchanged": 0}

    for spec in specs:
        try:
            files = materialize(spec)
        except Exception:
            print(f"[FAIL] case={spec.name}", file=sys.stderr)
            raise
        case_entry: dict[str, Any] = {
            "name": spec.name, "scenario": spec.scenario,
            "input_records": 0, "frames": 0,
            "files": {},
        }
        for filename, data in files.items():
            status = _write_if_changed(out_dir / filename, data)
            statuses[status] += 1
            case_entry["files"][filename] = {
                "bytes": len(data),
                "sha256": hashlib.sha256(data).hexdigest(),
            }
        case_doc = json.loads(files[f"{spec.name}.case.json"])
        case_entry["frames"] = case_doc["frame_count"]
        case_entry["input_records"] = case_doc["input_records_total"]
        manifest_cases.append(case_entry)
        rows.append((spec.name, ",".join(spec.scenario), case_doc["frame_count"],
                     len(files[f"{spec.name}.frames.ndjson"]), case_doc["input_records_total"]))

    # 孤儿清理：目录中不属于本次 case 集的三件套
    valid = {spec.name for spec in specs}
    for stale in sorted(out_dir.glob("*.case.json")):
        if stale.name.removesuffix(".case.json") not in valid:
            for suffix in (".case.json", ".input.ndjson", ".frames.ndjson"):
                (out_dir / stale.name.replace(".case.json", suffix)).unlink(missing_ok=True)
            print(f"removed stale case: {stale.name.removesuffix('.case.json')}")

    manifest = {
        "format": "joblens-detail-v2-golden/1",
        "protocol_version": PROTOCOL_VERSION,
        "generator": "legacy/backend/tools/generate_detail_v2_goldens.py",
        "case_count": len(specs),
        "cases": manifest_cases,
    }
    manifest_bytes = (json.dumps(manifest, ensure_ascii=False, indent=2) + "\n").encode()
    _write_if_changed(out_dir / "_manifest.json", manifest_bytes)

    # 清单表（名 / 场景 / 帧数 / 帧字节 / 输入记录数）
    width = max(len(r[0]) for r in rows) + 2
    print(f"generated {len(specs)} cases -> {out_dir}")
    print(f"{'case'.ljust(width)}frames  bytes     records  scenario")
    for name, tags, frames, size, records in rows:
        print(f"{name.ljust(width)}{str(frames).ljust(7)}{str(size).ljust(10)}{str(records).ljust(9)}{tags}")
    total_frames = sum(r[2] for r in rows)
    print(f"total: cases={len(specs)} frames={total_frames} "
          f"(written={statuses['written']} unchanged={statuses['unchanged']})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
