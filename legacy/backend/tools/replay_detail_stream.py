#!/usr/bin/env python3
"""真实数据回放与跨实现对拍（Phase 2 Task 12 真机验证）。

把 TAP ``/data/raw/stream`` 的捕获帧喂给 **Python** ``detail_stream``，产出帧序列；
与 Go 侧 ``cmd/detail-replay``（同 spec、同捕获输入）产出的帧序列逐帧比对，
从而在真实数据上验证 Go 管线与 Python 基线一致——无需 ES 直连凭据（TAP 即网关）。

用法（在 ``legacy/`` 下执行）::

    # 1) Python 侧回放 → 帧文件
    python3 -m backend.tools.replay_detail_stream replay \
        --spec /tmp/realfiff/spec.json --out /tmp/realfiff/py-frames.ndjson

    # 2) 与 Go 侧帧文件逐帧比对
    python3 -m backend.tools.replay_detail_stream compare \
        --go /tmp/realfiff/go-frames.ndjson --py /tmp/realfiff/py-frames.ndjson

复用 ``generate_detail_v2_goldens`` 的确定性串行桩（分支合并契约单一来源）。
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any

import anyio

from backend.services.detail_collectors import BranchPlan, plan_branches
from backend.services.detail_models import ChartRequest, DetailSelection
from backend.services.stream_detail import detail_stream
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery
from backend.tap.stream_protocol import Done, DoneData, Meta, Records
from backend.tools.generate_detail_v2_goldens import BranchReplay, _NullClient, _install_stub

WHITELIST = {"id", "cursor", "duration_ms", "timestamp"}


def load_spec(path: str) -> dict[str, Any]:
    return json.loads(Path(path).read_text())


def build_charts(spec: dict[str, Any]) -> list[ChartRequest]:
    charts: list[ChartRequest] = []
    for item in spec["charts"]:
        body: dict[str, Any] = {
            "chart_id": item["chart_id"],
            "outputs": item["outputs"],
            "from": item["from"],
            "to": item["to"],
            "mode": item.get("mode", "auto"),
        }
        if item.get("bucket_width_ms") is not None:
            body["bucket_width_ms"] = item["bucket_width_ms"]
        if item.get("target_points") is not None:
            body["target_points"] = item["target_points"]
        charts.append(ChartRequest.model_validate(body))
    return charts


def read_tap_stream(path: str) -> tuple[list[list[dict[str, Any]]], int, bool]:
    """解析 TAP NDJSON 捕获：records 帧按原分批返回，done 帧取完整性。"""
    batches: list[list[dict[str, Any]]] = []
    returned = 0
    complete = True
    for line in Path(path).read_text().splitlines():
        line = line.strip()
        if not line:
            continue
        frame = json.loads(line)
        kind = frame.get("type")
        if kind == "records":
            records = frame["data"].get("records") or []
            batches.append(records)
            returned += len(records)
        elif kind == "done":
            complete = bool(frame["data"].get("complete", True))
    return batches, returned, complete


def build_replays(spec: dict[str, Any], charts: list[ChartRequest]) -> list[BranchReplay]:
    """按参考实现 plan_branches 规划分支，并装载各采集器的 TAP 捕获帧。"""
    plans = plan_branches(charts, since=spec.get("since"))
    captured: dict[str, tuple[list[list[dict[str, Any]]], int, bool]] = {}
    for collector, path in spec["record_files"].items():
        captured[collector] = read_tap_stream(path)

    replays: list[BranchReplay] = []
    for plan in plans:
        source = captured.get(plan.collector)
        if source is None:
            continue
        batches, returned, complete = source
        messages: list[tuple[BranchPlan | None, Any]] = [(plan, Meta(type="meta", data={}))]
        for batch in batches:
            messages.append((plan, Records(type="records", data={"records": batch, "returned": len(batch)})))
        replays.append(
            BranchReplay(
                plan=plan,
                messages=messages,
                batches=batches,
                done=Done(
                    type="done",
                    data=DoneData(
                        complete=complete,
                        truncated=not complete,
                        returned=returned,
                        stop_reason="exhausted" if complete else "upstream_partial",
                    ),
                ),
                error_injected=False,
            )
        )
    return replays


def cmd_replay(args: argparse.Namespace) -> int:
    spec = load_spec(args.spec)
    charts = build_charts(spec)
    replays = build_replays(spec, charts)

    outputs: dict[str, str] = {}
    for item in spec["charts"]:
        outputs.update(item["outputs"])
    query = StreamQuery(
        QueryIdentity("replay", spec["cluster"], "detail"),
        (
            ("cluster", spec["cluster"]),
            ("from", spec["from"]),
            ("to", spec["to"]),
            ("job", spec["job"]),
        ),
    )
    selection = DetailSelection(
        outputs=outputs,
        charts=tuple(charts),
        since=spec.get("since"),
        max_points=spec.get("max_points"),
    )

    async def collect() -> list[bytes]:
        chunks: list[bytes] = []
        async for chunk in detail_stream(_NullClient(), query, selection):
            chunks.append(chunk)
        return chunks

    with _install_stub(replays):
        frames = b"".join(anyio.run(collect))

    Path(args.out).write_bytes(frames)
    line_count = sum(1 for line in frames.split(b"\n") if line.strip())
    print(f"py-frames={line_count} replays={len(replays)} out={args.out}")
    return 0


def normalize(value: Any) -> Any:
    """归一化：剔除白名单键，并把整型统一为浮点。

    与项目 difftest 的归一化口径一致（Go 侧 json.Unmarshal 把 JSON 数字一律解为
    float64，故 ``10`` 与 ``10.0`` 等价）；Python 的 json.loads 会区分 int/float，
    若不统一会把 Go 的 ``10`` 与 Python 的 ``10.0`` 误判为差异。
    """
    if isinstance(value, dict):
        return {k: normalize(v) for k, v in value.items() if k not in WHITELIST}
    if isinstance(value, list):
        return [normalize(v) for v in value]
    if isinstance(value, bool):
        return value
    if isinstance(value, int):
        return float(value)
    return value


def load_frames(path: str) -> list[Any]:
    frames: list[Any] = []
    for line in Path(path).read_text().splitlines():
        line = line.strip()
        if line:
            frames.append(json.loads(line))
    return frames


def first_diff(a: Any, b: Any, path: str = "$") -> str | None:
    if type(a) is not type(b):
        return f"{path}: type {type(a).__name__} != {type(b).__name__}"
    if isinstance(a, dict):
        for key in sorted(set(a) | set(b)):
            if key not in a:
                return f"{path}.{key}: missing in go"
            if key not in b:
                return f"{path}.{key}: missing in py"
            diff = first_diff(a[key], b[key], f"{path}.{key}")
            if diff:
                return diff
        return None
    if isinstance(a, list):
        if len(a) != len(b):
            return f"{path}: len {len(a)} != {len(b)}"
        for i, (x, y) in enumerate(zip(a, b)):
            diff = first_diff(x, y, f"{path}[{i}]")
            if diff:
                return diff
        return None
    if a != b:
        return f"{path}: {a!r} != {b!r}"
    return None


def cmd_compare(args: argparse.Namespace) -> int:
    go_frames = load_frames(args.go)
    py_frames = load_frames(args.py)
    if len(go_frames) != len(py_frames):
        print(f"FAIL frame count: go={len(go_frames)} py={len(py_frames)}")
        for i in range(min(len(go_frames), len(py_frames))):
            diff = first_diff(normalize(go_frames[i]), normalize(py_frames[i]))
            if diff:
                print(f"  first diff at frame {i}: {diff}")
                break
        return 1
    mismatches = 0
    for i, (g, p) in enumerate(zip(go_frames, py_frames)):
        diff = first_diff(normalize(g), normalize(p))
        if diff:
            mismatches += 1
            if mismatches <= 3:
                print(f"  frame {i} mismatch: {diff}")
    if mismatches:
        print(f"FAIL {mismatches}/{len(go_frames)} frames differ")
        return 1
    print(f"PASS frames={len(go_frames)} identical (whitelist={sorted(WHITELIST)})")
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p_replay = sub.add_parser("replay", help="Python 侧回放 TAP 捕获帧 → 帧文件")
    p_replay.add_argument("--spec", required=True)
    p_replay.add_argument("--out", required=True)
    p_replay.set_defaults(func=cmd_replay)

    p_cmp = sub.add_parser("compare", help="逐帧比对 Go 与 Python 帧文件")
    p_cmp.add_argument("--go", required=True)
    p_cmp.add_argument("--py", required=True)
    p_cmp.set_defaults(func=cmd_compare)

    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
