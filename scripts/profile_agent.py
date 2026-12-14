#!/usr/bin/env python3
"""Rule-based Spectra MCP experiment for a running Condor job you own."""
import argparse
import asyncio
from datetime import datetime, timedelta, timezone
import json
import logging
import math
import os
from pathlib import Path
import re
import ssl
import stat
import sys
from urllib.parse import urlsplit
import uuid

import httpx
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client


API = "/api/v2/joblens"
GRANTS = API + "/mcp-grants"
SESSION = "__Host-joblens_session="
TOOLS = {"attach_job", "get_job_metrics", "list_profile_capabilities", "capture_profile", "stop_profile"}
PRESETS = ("on-cpu", "off-cpu", "file-io", "span-wall", "point-getrusage")
IO_FIELDS = ("io_read_bytes_per_second", "io_write_bytes_per_second")
REASONS = {"deadline", "stopped", "stopped_before_arm", "target_ended_or_changed",
           "counter_read_failed", "attach_failed", "result_limit"}
ISSUES = REASONS | {"producer_loss", "open_interval", "invalid_observation", "other_kernel_flags",
                    "partial_coverage", "incomplete_tail", "record_quality", "no_records", "no_hits",
                    "no_elapsed_time", "no_transferred_bytes", "no_retained_stacks",
                    "no_public_hotspots", "unobserved"}


class AgentError(Exception):
    """Only local, controlled messages may be displayed."""


def require(condition, message):
    if not condition:
        raise AgentError(message)


def credential(value):
    require(isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9._~+/=-]+", value), "凭据格式无效")
    return value


def read_secret(path, grant=False):
    with path.open("r", encoding="ascii") as f:
        info = os.fstat(f.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_size <= 16384, "凭据文件无效")
        if grant:
            require(stat.S_IMODE(info.st_mode) == 0o600, "授权文件权限必须为 0600")
        value = f.read().strip()
    return credential(value if grant else value.removeprefix(SESSION))


def arguments(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True, help="HTTPS Spectra origin, optionally with /joblens")
    parser.add_argument("--ca-file", type=Path, help="trusted CA PEM")
    parser.add_argument("--cluster", required=True)
    parser.add_argument("--job-id", required=True)
    auth = parser.add_mutually_exclusive_group(required=True)
    auth.add_argument("--session-file", type=Path)
    auth.add_argument("--grant-file", type=Path, help="existing 0600 bearer token file")
    output = parser.add_mutually_exclusive_group(required=True)
    output.add_argument("--out", type=Path, help="new directory for report.json and report.md")
    output.add_argument("--issue-grant", type=Path, help="issue only; save a new 0600 token file")
    parser.add_argument("--test-stop", action="store_true", help="start and explicitly stop a 60 s capture")
    parser.add_argument("--duration-ms", type=int, default=3000)
    args = parser.parse_args(argv)
    args.base = args.base.rstrip("/")
    base = urlsplit(args.base)
    if (base.scheme != "https" or not base.hostname or base.username is not None
            or base.path not in ("", "/joblens") or base.query or base.fragment):
        parser.error("expected an HTTPS origin, optionally with /joblens")
    if args.issue_grant and (args.grant_file or args.test_stop):
        parser.error("--issue-grant requires --session-file without --test-stop")
    if not args.cluster.strip() or not re.fullmatch(r"[0-9]+\.[0-9]+", args.job_id):
        parser.error("expected a cluster and native Condor ID")
    if not 100 <= args.duration_ms <= 60000:
        parser.error("duration must be 100–60000 ms")
    return args


def nonnegative(v):
    return type(v) in (float, int) and math.isfinite(v) and v >= 0


def clean_metrics(data):
    """Keep sample counts, since a missing measurement differs from an observed zero."""
    status = data.get("status")
    if status not in ("ok", "partial", "no_data", "unavailable"):
        status = "unavailable"
    result = {"status": status, "metrics": {}}
    if status in ("unavailable", "no_data"):
        return result
    for key in ("cpu_percent", "rss_bytes", *IO_FIELDS):
        row = data.get("metrics", {}).get(key, {})
        count = row.get("samples")
        if type(count) is not int or count < 0:
            continue
        values = {"samples": count}
        if count:
            values.update({k: row[k] for k in ("avg", "max") if nonnegative(row.get(k))})
        result["metrics"][key] = values
    return result


def clean_capture(data, preset, operation):
    require(data.get("preset") == preset and data.get("operation_id") == operation
            and data.get("released") is True and data.get("reason") in REASONS
            and data.get("status") in ("complete", "partial", "zero", "unobserved"),
            "采集终态、操作编号或释放证据无效")
    result = {key: data[key] for key in ("preset", "status", "reason", "released")}
    for key in ("records", "heartbeats", "kernel_quality_flags", "hits", "sampled_bytes",
                "total_weight", "clipped_weight", "completed_spans", "elapsed_ns_min",
                "elapsed_ns_max", "elapsed_ns_sum"):
        if type(data.get(key)) is int and data[key] >= 0:
            result[key] = data[key]
    if data.get("coverage_state") in ("observed", "partial", "unobserved"):
        result["coverage_state"] = data["coverage_state"]
    if type(data.get("tail_complete")) is bool:
        result["tail_complete"] = data["tail_complete"]
    result["quality_issues"] = sorted(ISSUES.intersection(data.get("quality_issues", [])))
    if preset in ("on-cpu", "off-cpu"):
        unit = "samples" if preset == "on-cpu" else "nanoseconds"
        require(data.get("unit") == unit and "total_weight" in result, "火焰图计量单位或权重无效")
        result.update(unit=unit, hotspots=[])
        for hot in data.get("hotspots", [])[:5]:
            frame = hot.get("frame", "")
            if (re.fullmatch(r"(k:[A-Za-z_][A-Za-z0-9_.]{0,95}|u:[0-9a-f]{40}\+0x[0-9a-f]{1,16})", frame)
                    and type(hot.get("weight")) is int and hot["weight"] > 0):
                result["hotspots"].append({"frame": frame, "weight": hot["weight"]})
    return result


def followup(metrics, captures, presets):
    """Select at most one additional window; these rules do not infer causation."""
    rows = metrics["metrics"]
    io_active = any(k in rows and rows[k]["samples"] > 0 and "avg" in rows[k] and rows[k]["avg"] > 0
                    for k in IO_FIELDS)
    measured = [c for c in captures if c["status"] in ("complete", "partial") and c["total_weight"] > 0]
    io_leaf = any(re.search(r"^k:(?:__)?(?:io_schedule|vfs_|filemap_|blk_|folio_wait)", h["frame"])
                  for c in measured for h in c["hotspots"])
    if (io_active or io_leaf) and "file-io" in presets:
        cue = "历史读写速率有正值" if io_active else "短窗出现 I/O 相关内核热点"
        return "file-io", cue + "，追问实际文件调用与采样字节。"
    if measured and "span-wall" in presets:
        cue = "观测到已完成的阻塞" if any(c["preset"] == "off-cpu" for c in measured) else "采到 CPU 执行样本"
        return "span-wall", cue + "，检查预设目标的已完成区间耗时。"
    return None, "现有证据或可用预设不足，停止追加采集。"


def describe(row):
    name = row["preset"]
    if row["status"] in ("zero", "unobserved"):
        why = "未覆盖观测窗口" if row["status"] == "unobserved" else "未获得有效正值"
        return f"{name}：{why}，不能据此推断作业没有活动。"
    if name == "on-cpu":
        text = f"采到 {row['total_weight']} 次 CPU 执行样本"
    elif name == "off-cpu":
        text = f"已完成阻塞的累计权重为 {row['total_weight'] / 1e6:.3f} 毫秒"
    elif name == "span-wall":
        text = f"保留 {row['completed_spans']} 个已完成区间，耗时合计 {row['elapsed_ns_sum'] / 1e6:.3f} 毫秒"
    else:
        text = f"文件调用样本传输 {row['sampled_bytes']} 字节，不代表全量吞吐"
    if row.get("hotspots"):
        text += ("，主要等待调用点为 " if name=="off-cpu" else "，最高权重叶帧为 ") + row["hotspots"][0]["frame"]
    if row["status"] == "partial":
        text += "（部分覆盖：" + "、".join(row["quality_issues"] or [row["reason"]]) + "）"
    return name + "：" + text + "。"


async def call(session, name, **kwargs):
    value = await session.call_tool(name, kwargs)
    require(not value.isError, name + " 返回错误")
    data = value.structuredContent
    if data is None and value.content and value.content[0].type == "text":
        data = json.loads(value.content[0].text)
    require(isinstance(data, dict), name + " 未返回对象")
    return data


async def investigate(session, args):
    await session.initialize()
    tools = {tool.name for tool in (await session.list_tools()).tools}
    require(TOOLS <= tools, "MCP 缺少必要工具")
    attached = await call(session, "attach_job", cluster=args.cluster, job_id=args.job_id)
    aid = attached.get("attach_id")
    require(isinstance(aid, str) and aid, "未取得作业绑定")
    metrics = clean_metrics(await call(session, "get_job_metrics", attach_id=aid, seconds=300))
    caps = await call(session, "list_profile_capabilities", attach_id=aid)
    presets = [p for p in PRESETS if p in caps.get("presets", [])]
    captures = []

    async def capture(name, stop=False):
        operation = str(uuid.uuid4())
        params = dict(attach_id=aid, operation_id=operation, preset=name,
                      duration_ms=60000 if stop else args.duration_ms, background=stop)
        data = await call(session, "capture_profile", **params)
        if stop:
            require(data.get("status") == "running" and data.get("operation_id") == operation,
                    "后台采集未返回运行回执")
            try:
                await asyncio.sleep(1.25)
            finally:
                data = await call(session, "stop_profile", attach_id=aid, operation_id=operation)
            require(data.get("reason") in ("stopped", "stopped_before_arm"), "未确认提前停止")
        return clean_capture(data, name, operation)

    for name in ("on-cpu", "off-cpu"):
        if name in presets:
            captures.append(await capture(name))
    chosen, decision = followup(metrics, captures, presets)
    if chosen:
        captures.append(await capture(chosen))
    report = dict(cluster=args.cluster, job_id=args.job_id, tools=sorted(TOOLS), metrics=metrics,
                  presets=presets, captures=captures, duration_ms=args.duration_ms,
                  followup=chosen, decision=decision)
    if args.test_stop:
        require(presets, "节点无可用预设，无法验证提前停止")
        report["test_stop"] = await capture(presets[0], stop=True)
    return report


async def mcp_run(args, token, tls):
    async def bearer_only(request):
        request.headers.pop("Cookie", None)
        require(request.url == httpx.URL(url), "MCP 请求入口已变化")

    url = args.base + API + "/mcp"
    async with httpx.AsyncClient(headers={"Authorization": "Bearer " + credential(token)},
                                 timeout=95, verify=tls, trust_env=False,
                                 event_hooks={"request": [bearer_only]}) as http:
        async with streamable_http_client(url, http_client=http) as (reader, writer, _):
            async with ClientSession(reader, writer, read_timeout_seconds=timedelta(seconds=95)) as session:
                return await investigate(session, args)


async def with_session(args, tls):
    cookie = SESSION + read_secret(args.session_file)
    async with httpx.AsyncClient(headers={"Cookie": cookie}, timeout=20, verify=tls, trust_env=False) as ctrl:
        csrf = await ctrl.get(args.base + "/auth/csrf")
        require(csrf.status_code == 200, "获取 CSRF 失败，HTTP %d" % csrf.status_code)
        headers = {"X-CSRF-Token": credential(csrf.json().get("csrf_token"))}
        url = args.base + GRANTS
        issued = await ctrl.post(url, headers=headers, json={"cluster": args.cluster, "job_id": args.job_id})
        require(issued.status_code in (200, 201), "签发失败，HTTP %d" % issued.status_code)
        grant = issued.json()
        ident = grant.get("id")
        require(isinstance(ident, str) and re.fullmatch(r"[A-Za-z0-9_-]+", ident), "签发回执标识无效")
        exported = False
        try:
            token = credential(grant.get("token"))
            if args.issue_grant:
                fd = os.open(args.issue_grant, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                with os.fdopen(fd, "w", encoding="ascii") as f:
                    f.write(token + "\n")
                exported = True
                return None
            return await mcp_run(args, token, tls)
        finally:
            if not exported:
                try:
                    response = await ctrl.delete(url + "/" + ident, headers=headers)
                except httpx.HTTPError:
                    raise AgentError("无法确认临时授权撤销") from None
                require(response.status_code in (200, 204), "临时授权未确认撤销，HTTP %d" % response.status_code)


def write_reports(args, report):
    metrics = report["metrics"]
    state = {"unavailable": "不可用", "no_data": "没有可见样本", "partial": "部分可用", "ok": "可用"}
    notes = ["最近 300 秒历史指标：" + state[metrics["status"]] + "。"]
    for name, label, unit in (("cpu_percent", "CPU", "%"), ("rss_bytes", "RSS", " 字节"),
                              (IO_FIELDS[0], "读取", " 字节/秒"), (IO_FIELDS[1], "写入", " 字节/秒")):
        sample = metrics["metrics"].get(name, {})
        if "avg" in sample:
            notes.append(f"{label}均值 {sample['avg']:.2f}{unit}（{sample['samples']} 条样本）。")
    captures = report["captures"]
    for name in ("on-cpu", "off-cpu"):
        row = next((c for c in captures if c["preset"] == name), None)
        notes.append(describe(row) if row else name + "：未提供此预设，未观测。")
    notes.append(report["decision"])
    if report["followup"]:
        notes.append(describe(captures[-1]))
    notes.append("各预设顺序采样，不能据此计算时间占比或断定等待原因。")
    if report.get("test_stop"):
        notes.append("额外长窗已提前停止，服务端确认资源释放。")
    report["diagnosis"] = notes
    report["method"] = "rules"
    text = "# 作业 " + args.job_id + " 在线画像（规则驱动）\n\n" + "\n\n".join(notes) + "\n"
    (args.out / "report.json").write_text(json.dumps(report, indent=2, ensure_ascii=False, allow_nan=False)
                                          + "\n", encoding="utf-8")
    (args.out / "report.md").write_text(text, encoding="utf-8")


async def run(args):
    tls = ssl.create_default_context(cafile=args.ca_file)
    started = datetime.now(timezone.utc).isoformat()
    if args.out:
        args.out.mkdir(mode=0o700, parents=True)
    if args.session_file:
        report = await with_session(args, tls)
        if report is None:
            return
        report["temporary_grant_revoked"] = True
    else:
        report = await mcp_run(args, read_secret(args.grant_file, grant=True), tls)
    report["started_utc"] = started
    write_reports(args, report)


def main():
    # SDK 的传输异常可能含服务端原文，只向命令行报告本地生成的消息。
    logging.disable(logging.CRITICAL)
    try:
        args = arguments()
        asyncio.run(run(args))
    except AgentError as exc:
        sys.exit(str(exc))
    except FileExistsError:
        sys.exit("输出目录或授权文件已存在，未覆盖")
    except KeyboardInterrupt:
        sys.exit("实验中断")
    except Exception:
        sys.exit("实验未完成：检查 TLS、会话、工具响应和输出路径。")
    print("已签发到私有文件。" if args.issue_grant else "已写入 report.json 和 report.md。")


if __name__ == "__main__":
    main()
