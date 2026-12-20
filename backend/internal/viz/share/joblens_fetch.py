#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = []
# ///
# 运行：设置 JOBLENS_BASE_URL、JOBLENS_TOKEN 后执行
# python3 joblens_fetch.py --cluster CLUSTER --job JOB --from START --to END
from __future__ import annotations

import argparse
import contextlib
import json
import math
import os
import sys
import tempfile
import time
import urllib.parse
import urllib.request
from collections import Counter
from dataclasses import dataclass
from datetime import datetime, timezone
from http.client import HTTPException, HTTPResponse
from pathlib import Path
from collections.abc import Callable, Iterable, Iterator
from typing import Final, TypeAlias, final

Json: TypeAlias = str | int | float | bool | None | list["Json"] | dict[str, "Json"]
Record: TypeAlias = dict[str, Json]
MAX_BYTES: Final = 128 * 1024 * 1024
MAX_FRAME_BYTES: Final = 16 * 1024 * 1024
MAX_REQUESTS: Final = 128
MAX_DEPTH: Final = 16
MAX_SECONDS: Final = 120


@dataclass(frozen=True, slots=True)
class FetchError(Exception):
    message: str

    def __str__(self) -> str:
        return self.message


class Arguments(argparse.Namespace):
    cluster: str = ""
    job: str = ""
    from_time: str = ""
    to_time: str = ""
    output: str = "/tmp/tap-result.json"
    mode: str = "stream"
    collector: str = ""


def instant(value: str) -> datetime:
    result = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if result.tzinfo is None:
        raise FetchError("时间必须包含时区")
    return result.astimezone(timezone.utc)


def json_object(value: Json) -> Record:
    if not isinstance(value, dict):
        raise FetchError("协议要求 JSON 对象")
    return value


def unique_object(pairs: list[tuple[str, Json]]) -> Record:
    result = dict(pairs)
    if len(result) != len(pairs):
        raise FetchError("JSON 含重复字段")
    return result


def finite_number(value: str) -> float:
    number = float(value)
    if not math.isfinite(number):
        raise FetchError("JSON 含非有限数字")
    return number


def decode(raw: bytes) -> Record:
    value: Json = json.loads(raw, object_pairs_hook=unique_object,
                             parse_float=finite_number, parse_constant=finite_number)
    return json_object(value)


def record_list(value: Json) -> list[Record]:
    if not isinstance(value, list):
        raise FetchError("协议要求记录数组")
    return [json_object(item) for item in value]


def count(value: Json) -> int:
    if not isinstance(value, int) or isinstance(value, bool) or value < 0:
        raise FetchError("协议计数无效")
    return value


def flag(value: Json) -> bool:
    if not isinstance(value, bool):
        raise FetchError("协议布尔字段缺失或无效")
    return value


def stream_result(lines: Iterable[bytes]) -> tuple[list[Record], bool]:
    records: list[Record] = []
    started = finished = truncated = False
    for line in lines:
        if not line.strip():
            continue
        frame = decode(line)
        data = json_object(frame.get("data"))
        if finished or (not started and frame.get("type") != "meta"):
            raise FetchError("流消息顺序无效")
        match frame.get("type"):
            case "meta":
                if started:
                    raise FetchError("流元信息重复")
                started = True
            case "records":
                batch = record_list(data.get("records"))
                if count(data.get("returned")) != len(batch):
                    raise FetchError("流批次计数不一致")
                records.extend(batch)
            case "done":
                complete = flag(data.get("complete"))
                truncated = flag(data.get("truncated"))
                reason = data.get("stop_reason")
                if count(data.get("returned")) != len(records) or data.get("failed_clusters", []) != []:
                    raise FetchError("流计数不一致或存在失败集群")
                if data.get("status", "ok") not in ("ok", "success"):
                    raise FetchError("流状态失败")
                if not ((complete and not truncated and reason == "exhausted" and not data.get("cursor"))
                        or (not complete and truncated and reason in ("record_limit", "byte_limit", "upstream_partial"))):
                    raise FetchError("流未完整结束")
                finished = True
            case _:
                # 带帧类型便于排障（当前实现流内不产生 error 帧，见指南）。
                raise FetchError(f"流报告错误或未知消息: type={frame.get('type')!r}")
    if not finished:
        raise FetchError("流缺少结束消息")
    return records, truncated


def response_lines(response: HTTPResponse, account: Callable[[int], None]) -> Iterator[bytes]:
    while True:
        line = response.readline(MAX_FRAME_BYTES + 1)
        account(len(line))
        if len(line) > MAX_FRAME_BYTES:
            raise FetchError("流单帧字节预算耗尽")
        if not line:
            if getattr(response, "length", None) not in (None, 0):
                raise FetchError("HTTP 响应被提前截断")
            return
        yield line


def record_key(row: Record) -> str:
    normalized = dict(row)
    value = row.get("time")
    if isinstance(value, str):
        normalized["time"] = instant(value).isoformat()
    return json.dumps(normalized, sort_keys=True, ensure_ascii=False)


@final
class Fetcher:
    """单次采集的请求、字节和时间预算累加器。"""

    def __init__(self, args: Arguments) -> None:
        base = os.environ.get("JOBLENS_BASE_URL", "").rstrip("/")
        token = os.environ.get("JOBLENS_TOKEN", "")
        parts = urllib.parse.urlsplit(base)
        if (parts.scheme not in ("http", "https") or not parts.hostname or not token
                or parts.username or parts.password or parts.query or parts.fragment):
            raise FetchError("基础地址或令牌配置无效")
        self.args = args
        self.url = base + "/api/v2/agent/" + "/".join(
            urllib.parse.quote(part, safe="") for part in (token, "jobs", args.cluster, args.job))
        self.requests = 0
        self.bytes = 0
        self.deadline = time.monotonic() + MAX_SECONDS
        # 显式安装处理器，不安装重定向及环境代理，避免令牌转发到其他地址。
        self.opener = urllib.request.OpenerDirector()
        for handler in (urllib.request.HTTPHandler(), urllib.request.HTTPSHandler(),
                        urllib.request.HTTPDefaultErrorHandler(), urllib.request.HTTPErrorProcessor()):
            self.opener.add_handler(handler)

    def account(self, size: int) -> None:
        self.bytes += size
        if self.bytes > MAX_BYTES or time.monotonic() >= self.deadline:
            raise FetchError("采集下载字节或时间预算耗尽")

    def request(self, window: tuple[datetime, datetime], stream: bool) -> Iterator[bytes]:
        if self.requests >= MAX_REQUESTS or time.monotonic() >= self.deadline:
            raise FetchError("采集请求或时间预算耗尽")
        query = {"from": window[0].isoformat().replace("+00:00", "Z"),
                 "to": window[1].isoformat().replace("+00:00", "Z")}
        if stream and self.args.collector:
            query["collector"] = self.args.collector
        url = self.url + ("/stream" if stream else "") + "?" + urllib.parse.urlencode(query)
        self.requests += 1
        response: HTTPResponse = self.opener.open(url, timeout=min(30, self.deadline - time.monotonic()))
        with response:
            if stream:
                yield from response_lines(response, self.account)
                return
            while True:
                chunk = response.read1(65536)
                self.account(len(chunk))
                if not chunk:
                    if response.length not in (None, 0):
                        raise FetchError("HTTP 响应被提前截断")
                    break
                yield chunk

    def stream(self, window: tuple[datetime, datetime], depth: int = 0) -> Iterator[Record]:
        with contextlib.closing(self.request(window, True)) as lines:
            records, truncated = stream_result(lines)
        if not truncated:
            yield from records
            return
        del records
        start, end = window
        middle = start + (end - start) / 2
        if depth >= MAX_DEPTH or middle <= start or middle >= end:
            raise FetchError("切窗预算耗尽，结果仍被截断")
        # 仅消除切分边界的完全相同记录，并保留同一窗口内的重复次数。
        overlaps: Counter[str] = Counter()
        for row in self.stream((start, middle), depth + 1):
            if at_boundary(row, middle):
                overlaps[record_key(row)] += 1
            yield row
        for row in self.stream((middle, end), depth + 1):
            key = record_key(row) if at_boundary(row, middle) else ""
            if at_boundary(row, middle) and overlaps[key] > 0:
                overlaps[key] -= 1
            else:
                yield row

    def fetch(self, window: tuple[datetime, datetime]) -> Iterator[Record]:
        records: list[Record] = []
        truncated = True
        if self.args.mode == "auto":
            payload = decode(b"".join(self.request(window, False)))
            # 兼容 JSON 为裸 JSON（无 code 包裹），data 缺失即协议错误。
            data = json_object(payload.get("data"))
            records = record_list(data.get("records"))
            pagination = json_object(data.get("pagination"))
            truncated = flag(pagination.get("truncated")) | flag(pagination.get("has_more"))
            total = count(pagination.get("total"))
            _ = count(pagination.get("pages_fetched"))
            if total < len(records) or (not truncated and total != len(records)):
                raise FetchError("分页计数不一致")
        if truncated:
            records.clear()
        for row in self.stream(window) if truncated else records:
            if not self.args.collector or row.get("collector") == self.args.collector:
                yield row


def at_boundary(row: Record, middle: datetime) -> bool:
    value = row.get("time")
    if not isinstance(value, str):
        return False
    try:
        return instant(value) == middle
    except (ValueError, FetchError):
        return False


def write_atomic(path: Path, records: Iterable[Record], pages: Callable[[], int] = lambda: 0) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    descriptor, temporary = tempfile.mkstemp(prefix=path.name + ".", dir=path.parent)
    try:
        with os.fdopen(descriptor, "w", encoding="utf-8") as handle:
            handle.write('{"records":[')
            total = 0
            for row in records:
                if total:
                    handle.write(",")
                json.dump(row, handle, ensure_ascii=False, allow_nan=False, separators=(",", ":"))
                total += 1
            handle.write('],"pagination":')
            json.dump({"total": total, "has_more": False, "truncated": False,
                       "pages_fetched": pages()}, handle)
            handle.write("}\n")
        os.replace(temporary, path)
    finally:
        Path(temporary).unlink(missing_ok=True)


def main() -> int:
    parser = argparse.ArgumentParser(description="采集 JobLens 完整原始数据")
    for name in ("cluster", "job", "from", "to"):
        _ = parser.add_argument("--" + name, dest=name + "_time" if name in ("from", "to") else name, required=True)
    _ = parser.add_argument("--output", default="/tmp/tap-result.json")
    _ = parser.add_argument("--mode", choices=("auto", "stream"), default="stream")
    _ = parser.add_argument("--collector", default="")
    args = parser.parse_args(namespace=Arguments())
    try:
        window = (instant(args.from_time), instant(args.to_time))
        if window[0] >= window[1]:
            raise FetchError("时间范围必须递增")
        fetcher = Fetcher(args)
        with contextlib.closing(fetcher.fetch(window)) as records:
            write_atomic(Path(args.output), records, lambda: fetcher.requests)
    except (FetchError, OSError, ValueError, HTTPException, RecursionError):
        # 不输出异常正文、远端错误体或 traceback，其中可能含凭据 URL。
        print("joblens-fetch: 采集失败（配置、网络、协议或预算错误）；原结果未替换", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
