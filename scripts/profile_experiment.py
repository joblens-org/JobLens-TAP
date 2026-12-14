#!/usr/bin/env python3
"""Capture one or two v1 NDJSON profile streams for your own running Condor job."""
import argparse
from contextlib import ExitStack
from datetime import datetime, timezone
import http.client
import json
import math
from pathlib import Path
from queue import Empty, Queue
import re
import socket
import sys
import threading
import time
from urllib.parse import urlencode, urlsplit


SESSION = "__Host-joblens_session="
MAX_LINE = 512 * 1024  # Trigger limits metadata to 16 KiB and NDJSON payload to 256 KiB.
HTTP_CODES = {
    "invalid_request", "unauthorized", "forbidden", "rate_limited", "profile_not_found",
    "profile_unavailable", "lease_conflict", "execution_unverified", "dependency_unavailable",
    "upstream_unavailable", "profile_agent_unconfigured", "internal_error", "lease_expired",
    "upstream_timeout", "invalid_upstream", "ambiguous_target", "upstream_aborted",
}
REASONS = {"closed", "job_retired", "queue_full", "payload_too_large", "budget_exhausted",
           "encoding_failed", "interrupted"}


def read_source(args, name, headers, events, sockets):
    """Only the main thread writes files, so stalled readers cannot extend the run."""
    base = args.base
    transport = http.client.HTTPSConnection if base.scheme == "https" else http.client.HTTPConnection
    connection = transport(base.hostname, base.port, timeout=args.duration)
    query = urlencode(dict(cluster=args.cluster, job_id=args.job_id, collector=name, format="ndjson"))
    target = base.path.rstrip("/") + "/api/v2/joblens/profiles/stream?" + query
    try:
        connection.request("GET", target, headers=headers)
        sockets[name] = connection.sock
        with connection.getresponse() as response:
            if response.status != 200:
                reason = "http_%d" % response.status
                try:
                    body = json.loads(response.read(8192))
                    if isinstance(body, dict) and str(body.get("code")) in HTTP_CODES:
                        reason += "_" + body["code"]
                except (ValueError, RecursionError):
                    pass
                events.put((name, reason, None))
                return
            if response.headers.get_content_type() != "application/x-ndjson":
                events.put((name, "not_ndjson", None))
                return
            while True:
                line = response.readline(MAX_LINE + 1)
                if not line:
                    events.put((name, "unexpected_eof", None))
                    return
                if len(line) > MAX_LINE or not line.endswith(b"\n"):
                    events.put((name, "oversized_or_partial_frame", None))
                    return
                events.put((name, line, response.headers))
    except (OSError, http.client.HTTPException):
        events.put((name, "transport_error", None))
    finally:
        connection.close()


def is_decimal(value):
    return isinstance(value, str) and re.fullmatch(r"[0-9]{1,20}", value) and int(value) < 2**64


def accept(name, stats, frame, headers):
    """Return a terminal status or None; never copy server messages into the summary."""
    if not isinstance(frame, dict):
        return "invalid_frame"
    kind = frame.get("type")
    if kind == "error":
        return "stream_error"
    if "stream_id" not in stats:
        if (kind != "meta" or type(frame.get("version")) is not int or frame["version"] != 1
                or frame.get("format") != "ndjson" or frame.get("collector_name") != name
                or not is_decimal(frame.get("JobID")) or not int(frame["JobID"])
                or not isinstance(frame.get("execution_id"), str)
                or not re.fullmatch(r"[a-fA-F0-9]{64}", frame["execution_id"])
                or not isinstance(frame.get("stream_id"), str)
                or not re.fullmatch(r"[a-zA-Z0-9_-]{1,128}", frame["stream_id"])):
            return "invalid_meta"
        for header, field in (("Job-Id", "JobID"), ("Collector", "collector_name"),
                              ("Stream-Id", "stream_id"), ("Format", "format")):
            # Offline replay has only the saved frames and capture summary.
            if headers is not None and headers.get("X-JobLens-" + header) != frame[field]:
                return "header_mismatch"
        stats.update({key: frame[key] for key in ("JobID", "execution_id", "stream_id")})
        return None
    if frame.get("stream_id") != stats["stream_id"]:
        return "stream_id_mismatch"
    if kind == "heartbeat":
        stats["heartbeats"] += 1
        return None
    if kind in ("gap", "end"):
        reason = frame.get("reason")
        stats["reason"] = reason if isinstance(reason, str) and reason in REASONS else "unknown"
        if kind == "gap":
            return "gap"
        return "end" if frame.get("ok") is True and reason in ("closed", "job_retired") else "failed_end"
    if (kind != "profile" or frame.get("channel") != "document"
            or frame.get("payload_format") != "json" or "data" not in frame):
        return "invalid_frame"
    seq = frame.get("sequence")
    if type(seq) is not int or seq != stats["profiles"] + 1:
        return "invalid_sequence"
    start, end = frame.get("observed_begin_ns"), frame.get("observed_end_ns")
    if not is_decimal(start) or not is_decimal(end) or int(start) > int(end):
        return "invalid_window"
    stats["profiles"] = seq
    stats["min_begin_ns"] = min(int(start), stats.get("min_begin_ns", int(start)))
    stats["max_end_ns"] = max(int(end), stats.get("max_end_ns", int(end)))
    return None


def capture(args, headers, files):
    events = Queue(maxsize=32)
    sockets = {}
    sources = {name: dict(profiles=0, heartbeats=0) for name in files}
    started = datetime.now(timezone.utc).isoformat()
    t0 = time.monotonic()
    deadline = t0 + args.duration
    stop = "duration"
    active = set(files)
    errors = []
    try:
        for name in files:
            threading.Thread(target=read_source, daemon=True,
                             args=(args, name, headers, events, sockets)).start()
        while active:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            name, raw, response_headers = events.get(timeout=remaining)
            if name not in active:
                continue
            stats = sources[name]
            if response_headers is None:
                terminal = raw
            else:
                try:
                    frame = json.loads(raw)
                    terminal = accept(name, stats, frame, response_headers)
                except (ValueError, RecursionError):
                    terminal = "invalid_json"
                if terminal is None and frame["type"] == "meta":
                    for field in ("JobID", "execution_id"):
                        if len({s[field] for s in sources.values() if field in s}) > 1:
                            errors.append(field + "_mismatch")
                    if errors:
                        stop = "identity_mismatch"
                        break
                if terminal in (None, "gap", "end", "failed_end"):
                    files[name].write(raw)
            if terminal:
                stats["stop"] = terminal
                active.remove(name)
    except Empty:
        pass
    except KeyboardInterrupt:
        stop = "interrupted"
    finally:
        for sock in list(sockets.values()):
            try:
                sock.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
    for name, stats in sources.items():
        stats.setdefault("stop", stop)
        if stats["stop"] not in ("end", "duration"):
            errors.append(name + ":" + stats["stop"])
        if not stats["profiles"]:
            errors.append(name + ":no_profiles")
    return dict(ok=not errors, errors=errors, cluster=args.cluster, job_id=args.job_id,
                started_utc=started, duration_s=args.duration, elapsed_s=round(time.monotonic() - t0, 6),
                sources=sources)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True, type=urlsplit, help="Spectra origin, optionally with /joblens")
    parser.add_argument("--cluster", required=True)
    parser.add_argument("--job-id", required=True, help="native Condor ID, e.g. 517.0")
    parser.add_argument("--collectors", nargs="+", default=["cpumem_collector", "new_io_usage"],
                        help="one or two distinct collector instance names")
    parser.add_argument("--duration", type=float, required=True, help="seconds, including connection setup")
    parser.add_argument("--out", type=Path, required=True, help="new run directory")
    parser.add_argument("--session-file", type=Path, help="file containing the Spectra session cookie value")
    args = parser.parse_args()
    base = args.base
    if (base.scheme not in ("http", "https") or not base.hostname or base.username is not None
            or base.query or base.fragment or base.path.rstrip("/") not in ("", "/joblens")):
        parser.error("expected an HTTP(S) origin, optionally with /joblens")
    try:
        _ = base.port
    except ValueError:
        parser.error("invalid port")
    if not math.isfinite(args.duration) or not 0 < args.duration <= threading.TIMEOUT_MAX:
        parser.error("duration must be a positive finite number of seconds")
    if not args.cluster.strip() or not re.fullmatch(r"[0-9]+\.[0-9]+", args.job_id):
        parser.error("provide a cluster and full Condor job ID")
    if not 1 <= len(args.collectors) == len(set(args.collectors)) <= 2 or not all(
            re.fullmatch(r"[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}", name) for name in args.collectors):
        parser.error("provide one or two distinct collector names")
    headers = {"Accept": "application/x-ndjson"}
    if args.session_file:
        try:
            value = args.session_file.read_text(encoding="ascii").strip()
        except (UnicodeError, OSError):
            parser.error("cannot read session file")
        if value.startswith(SESSION):
            value = value[len(SESSION):]
        if not re.fullmatch(r"[A-Za-z0-9._~+/=-]+", value):
            parser.error("expected a single Spectra session cookie value")
        headers["Cookie"] = SESSION + value
    try:
        args.out.mkdir(mode=0o700, parents=True)
        with ExitStack() as stack:
            files = {name: stack.enter_context((args.out / (name + ".ndjson")).open("xb"))
                     for name in args.collectors}
            result = capture(args, headers, files)
        summary = json.dumps(result, indent=2) + "\n"
        (args.out / "summary.json").write_text(summary, encoding="utf-8")
    except FileExistsError:
        parser.error("output directory already exists; use a new run directory")
    except OSError:
        parser.error("cannot create or write run output")
    sys.stdout.write(summary)
    return 0 if result["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
