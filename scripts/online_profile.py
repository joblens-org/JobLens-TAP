#!/usr/bin/env python3
"""Run sequential, bounded Spectra captures for your own running Condor job."""
import argparse
from collections import Counter
from contextlib import closing
from datetime import datetime, timezone
import http.client
import json
from pathlib import Path
import re
import sys
import time
from urllib.parse import urlencode, urlsplit


PRESETS = {
    "point-getrusage": ("point_count/v1", "summary"),
    "span-wall": ("span_wall/v1", "sample"),
    "file-io": ("file_io_sample/v1", "sample"),
    "on-cpu": ("job_cpu_flamegraph/v1", "sample"),
    "off-cpu": ("job_cpu_flamegraph/v1", "sample"),
}
SESSION = "__Host-joblens_session="
MAX_LINE = 512 * 1024  # A 64 KiB Core record may expand during ASCII escaping.
CODES = set("""
    invalid_request unauthorized forbidden rate_limited profile_not_found profile_unavailable
    execution_unverified execution_mismatch dependency_unavailable upstream_unavailable
    profile_agent_unconfigured internal_error lease_expired lease_conflict upstream_timeout
    invalid_upstream ambiguous_target upstream_aborted capture_conflict capture_preset_unconfigured
    capture_disabled capture_quota follow_quota not_found rpc_unavailable follow_deadline
    stream_unavailable stream_expired capture_unavailable
""".split())
REASONS = {"deadline", "stopped", "result_limit", "target_ended_or_changed", "counter_read_failed",
           "attach_failed", "stopped_before_arm"}


class Invalid(Exception):
    """Only controlled error labels are reported, never raw response text."""


def require(condition, code):
    if not condition:
        raise Invalid(code)


def decimal(value, field):
    require(isinstance(value, str) and re.fullmatch(r"[0-9]{1,20}", value)
            and int(value) < 2**64, "invalid_" + field)
    return int(value)


def member(group):
    value = group.get("member")
    require(isinstance(value, dict) and type(value.get("tgid")) is int and value["tgid"] > 0
            and decimal(value.get("start_ticks"), "start_ticks") > 0, "invalid_member")


def measure(rows, report):
    """Keep sampled counts/weights separate from elapsed wall time and true totals."""
    preset = report["preset"]
    degraded = False
    stacks = Counter()
    if preset == "point-getrusage":
        hits = 0
        for row in rows:
            require(row.get("target") == {"kind": "syscall", "name": "getrusage"}
                    and isinstance(row.get("groups"), list) and row["groups"], "invalid_point")
            degraded |= bool(decimal(row.get("kernel_quality_flags"), "point_quality"))
            for group in row["groups"]:
                require(isinstance(group, dict), "invalid_group")
                member(group)
                hits += decimal(group.get("hits"), "hits")
        report["hits"] = hits
        require(hits > 0, "no_hits")
    elif preset in ("span-wall", "file-io"):
        spans = []
        ops = Counter()
        transferred = 0
        for row in rows:
            member(row)
            require(row.get("begin_ns") == row["observed_begin_ns"]
                    and row.get("end_ns") == row["observed_end_ns"], "endpoint_mismatch")
            if preset == "span-wall":
                elapsed = decimal(row.get("elapsed_ns"), "elapsed_ns")
                require(row.get("pairing") == "strict"
                        and elapsed == int(row["end_ns"]) - int(row["begin_ns"]), "invalid_span")
                spans.append(elapsed)
            else:
                op = row.get("op")
                ret = row.get("ret")
                require(op in ("read", "write", "pread64", "pwrite64") and isinstance(ret, str)
                        and re.fullmatch(r"-?[0-9]{1,20}", ret), "invalid_io")
                count = decimal(row.get("transferred_bytes"), "transferred_bytes")
                require(count == max(int(ret), 0), "io_result_mismatch")
                require(row.get("coverage_state") in ("observed", "partial"), "invalid_io_coverage")
                degraded |= row["coverage_state"] == "partial"
                transferred += count
                ops[op] += 1
        if spans:
            report.update(completed_spans=len(spans), elapsed_ns_min=min(spans),
                          elapsed_ns_max=max(spans), elapsed_ns_sum=sum(spans))
            require(max(spans) > 0, "no_elapsed_time")
        else:
            report.update(sampled_operations=dict(ops), sampled_bytes=transferred)
            require(transferred > 0, "no_transferred_bytes")
    else:
        mode, unit = ("oncpu", "samples") if preset == "on-cpu" else ("offcpu", "nanoseconds")
        for row in rows:
            require((row.get("mode"), row.get("unit")) == (mode, unit)
                    and isinstance(row.get("folded"), str), "invalid_flamegraph")
            weight = clipped = 0
            for line in row["folded"].splitlines():
                stack, _, value = line.rpartition(" ")
                require(stack.strip() and re.fullmatch(r"[1-9][0-9]{0,19}", value), "invalid_folded")
                weight += int(value)
                stacks[stack] += int(value)
                if stack == "[other-stacks]":
                    clipped += int(value)
            require(type(row.get("total_weight")) is int and weight == row["total_weight"] > 0,
                    "weight_mismatch")
            diagnostics = row.get("diagnostics")
            require(isinstance(diagnostics, dict) and all(type(v) is int and v >= 0
                    for v in diagnostics.values()), "invalid_diagnostics")
            require(diagnostics.get("clipped_weight") == clipped, "clipped_weight_mismatch")
            degraded |= any(diagnostics.values())
        retained = len(stacks) - int("[other-stacks]" in stacks)
        require(retained, "no_retained_stacks")
        report.update(unit=unit, total_weight=sum(stacks.values()), unique_stacks=retained,
                      clipped_weight=stacks["[other-stacks]"])
    return stacks, degraded


def finish(report, initial, final, rows):
    require(final.get("phase") == "ended", "missing_terminal_phase")
    reason = final.get("reason")
    coverage = final.get("coverage_state")
    require(isinstance(reason, str) and reason in REASONS, "invalid_reason")
    require(coverage in ("observed", "partial", "unobserved"), "invalid_coverage")
    require(type(final.get("tail_complete")) is bool and type(final.get("released")) is bool,
            "invalid_terminal_flags")
    flags = decimal(final.get("kernel_quality_flags"), "kernel_quality_flags")
    last = decimal(final.get("last_seq"), "last_seq")
    report.update(reason=reason, coverage_state=coverage, released=final["released"],
                  tail_complete=final["tail_complete"], kernel_quality_flags=flags, last_seq=last)
    require(final["released"], "not_released")
    require(last == len(rows) and last >= decimal(initial.get("last_seq"), "initial_last_seq"),
            "last_seq_mismatch")
    require(coverage != "unobserved", "unobserved")
    require(rows, "no_records")
    first, armed, deadline, stop = [decimal(final.get(key), key) for key in
                                    ("begin_earliest_ns", "begin_latest_ns", "deadline_ns", "stop_bound_ns")]
    require(0 < first <= armed <= stop <= deadline and armed < deadline
            and deadline - first == report["duration_ms"] * 1000000
            and (reason != "deadline" or stop == deadline), "invalid_capture_window")
    for key in ("begin_earliest_ns", "begin_latest_ns", "deadline_ns", "stop_bound_ns"):
        require(initial.get(key) in (None, final[key]), "changed_capture_window")
        report[key] = final[key]
    for row in rows:
        start = decimal(row.get("observed_begin_ns"), "observed_begin_ns")
        end = decimal(row.get("observed_end_ns"), "observed_end_ns")
        require(first <= start <= end <= stop, "outside_capture_window")
    stacks, degraded = measure(rows, report)
    issues = [label for bit, label in ((16, "producer_loss"), (17, "open_interval"),
                                      (18, "invalid_observation")) if flags & (1 << bit)]
    if flags & ~(7 << 16):
        issues.append("other_kernel_flags")
    if coverage != "observed":
        issues.append("partial_coverage")
    if not final["tail_complete"]:
        issues.append("incomplete_tail")
    if reason != "deadline":
        issues.append(reason)
    if degraded:
        issues.append("record_quality")
    report.update(quality_issues=issues, status="partial" if issues else "complete")
    return stacks


def known_code(body):
    code = body.get("code") if isinstance(body, dict) else None
    return code if isinstance(code, str) and code in CODES else "unknown"


def consume(response, raw, report, headers, previous):
    """Validate one append-only log; the initial high-water mark is not the cursor."""
    rows = []
    initial = None
    preset = report["preset"]
    report.update(records=0, heartbeats=0, schema=PRESETS[preset][0])
    expires = time.monotonic() + 80
    while time.monotonic() < expires:
        line = response.readline(MAX_LINE + 1)
        require(line, "unexpected_eof")
        require(len(line) <= MAX_LINE and line.endswith(b"\n"), "partial_or_oversized_frame")
        frame = json.loads(line)
        require(isinstance(frame, dict), "invalid_frame")
        kind = frame.get("type")
        cid = frame.get("capture_id")
        require(isinstance(cid, str) and re.fullmatch(r"[a-f0-9]{32}", cid), "invalid_capture_id")
        if initial is None:
            require(kind == "meta" and type(frame.get("version")) is int and frame["version"] == 1
                    and frame.get("after_seq") == "0", "invalid_meta")
            initial = frame.get("capture")
            require(isinstance(initial, dict) and initial.get("id") == cid
                    and initial.get("preset") == preset and initial.get("clock") == "CLOCK_MONOTONIC"
                    and initial.get("phase") in ("pending", "running", "stopping", "ended"), "invalid_receipt")
            job, execution = initial.get("JobID"), initial.get("execution_id")
            require(decimal(job, "JobID") > 0 and isinstance(execution, str)
                    and re.fullmatch(r"[a-f0-9]{64}", execution), "invalid_identity")
            require(decimal(initial.get("last_seq"), "last_seq") <= 64, "invalid_high_water")
            for key, value in (("Capture-Id", cid), ("Job-Id", job), ("Execution-Id", execution),
                               ("Preset", preset)):
                require(headers.get("X-JobLens-" + key) == value, "header_mismatch")
            require(all(p.get("capture_id") != cid for p in previous), "reused_capture_id")
            require(all((p["JobID"], p["execution_id"]) == (job, execution) for p in previous),
                    "execution_changed")
            report.update(capture_id=cid, JobID=job, execution_id=execution)
        else:
            require(cid == report["capture_id"], "capture_id_mismatch")
            if kind == "record":
                row = frame.get("record")
                require(isinstance(row, dict) and row.get("capture_id") == cid
                        and row.get("job_id") == report["JobID"], "record_identity_mismatch")
                require(row.get("seq") == str(len(rows) + 1) and len(rows) < 64, "invalid_sequence")
                require((row.get("schema"), row.get("kind")) == PRESETS[preset], "schema_mismatch")
                rows.append(row)
                report["records"] = len(rows)
            elif kind == "heartbeat":
                report["heartbeats"] += 1
            elif kind == "error":
                raise Invalid("stream_error_" + known_code(frame))
            elif kind == "end":
                final = frame.get("capture")
                require(isinstance(final, dict) and all(final.get(k) == initial[k] for k in
                        ("id", "JobID", "execution_id", "preset", "clock")), "terminal_identity_mismatch")
                raw.write(line)
                return finish(report, initial, final, rows)
            else:
                raise Invalid("unexpected_frame")
        raw.write(line)
    raise Invalid("follow_timeout")


def connect(base):
    cls = http.client.HTTPSConnection if base.scheme == "https" else http.client.HTTPConnection
    return cls(base.hostname, base.port, timeout=15)


def check_status(response, stage):
    if response.status != 200:
        try:
            code = known_code(json.loads(response.read(8192)))
        except (ValueError, RecursionError):
            code = "unknown"
        raise Invalid("%s_http_%s_%s" % (stage, response.status, code))


def authenticate(base, cookie):
    with closing(connect(base)) as conn:
        conn.request("GET", base.path.rstrip("/") + "/auth/csrf", headers={"Cookie": cookie})
        with conn.getresponse() as response:
            check_status(response, "csrf")
            body = json.loads(response.read(8192))
            token = body.get("csrf_token") if isinstance(body, dict) else None
            require(isinstance(token, str) and re.fullmatch(r"[A-Za-z0-9._~+/=-]+", token),
                    "invalid_csrf_response")
            return {"Cookie": cookie, "X-CSRF-Token": token, "Accept": "application/x-ndjson"}


def capture(args, headers, report, previous):
    base = args.base
    query = urlencode(dict(cluster=args.cluster, job_id=args.job_id, preset=report["preset"],
                           duration_ms=report["duration_ms"]))
    path = base.path.rstrip("/") + "/api/v2/joblens/profiles/capture?" + query
    stem = "%02d-%s" % (len(previous) + 1, report["preset"])
    with closing(connect(base)) as conn:
        conn.request("POST", path, body=b"", headers=headers)
        with conn.getresponse() as response:
            check_status(response, "capture")
            require(response.headers.get_content_type() == "application/x-ndjson", "not_ndjson")
            report["raw"] = stem + ".ndjson"
            with (args.out / report["raw"]).open("xb") as raw:
                stacks = consume(response, raw, report, response.headers, previous)
    if stacks:
        report["folded"] = stem + ".folded"
        with (args.out / report["folded"]).open("x", encoding="utf-8") as output:
            for stack, weight in sorted(stacks.items()):
                output.write("%s %d\n" % (stack, weight))


def arguments():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True, type=urlsplit, help="Spectra origin, optionally with /joblens")
    parser.add_argument("--cluster", required=True)
    parser.add_argument("--job-id", required=True, help="native Condor ID, e.g. 517.0")
    parser.add_argument("--session-file", required=True, type=Path, help="Spectra session cookie value")
    parser.add_argument("--out", required=True, type=Path, help="new run directory")
    parser.add_argument("--duration-ms", type=int, default=3000, help="default per capture (100–60000)")
    parser.add_argument("--preset", required=True, action="append", metavar="NAME[:MS]",
                        help="repeat in order: " + ", ".join(PRESETS))
    args = parser.parse_args()
    base = args.base
    if (base.scheme not in ("http", "https") or not base.hostname or base.username is not None
            or base.query or base.fragment or base.path.rstrip("/") not in ("", "/joblens")):
        parser.error("expected an HTTP(S) origin, optionally with /joblens")
    try:
        _ = base.port
    except ValueError:
        parser.error("invalid port")
    if not args.cluster.strip() or not re.fullmatch(r"[0-9]+\.[0-9]+", args.job_id):
        parser.error("provide a cluster and full Condor ID")
    if not 100 <= args.duration_ms <= 60000:
        parser.error("duration must be 100–60000 ms")
    runs = []
    for spec in args.preset:
        preset, sep, value = spec.partition(":")
        if preset not in PRESETS or (sep and not re.fullmatch(r"[0-9]{3,5}", value)):
            parser.error("expected known preset NAME[:MS]")
        duration = int(value) if sep else args.duration_ms
        if not 100 <= duration <= 60000:
            parser.error("duration must be 100–60000 ms")
        runs.append((preset, duration))
    try:
        value = args.session_file.read_text(encoding="ascii").strip()
    except (UnicodeError, OSError):
        parser.error("cannot read session file")
    if value.startswith(SESSION):
        value = value[len(SESSION):]
    if not re.fullmatch(r"[A-Za-z0-9._~+/=-]+", value):
        parser.error("expected one Spectra session cookie value")
    try:
        args.out.mkdir(mode=0o700, parents=True)
    except OSError:
        parser.error("provide a new writable output directory")
    return args, runs, SESSION + value


def main():
    args, runs, cookie = arguments()
    results = []
    summary = dict(started_utc=datetime.now(timezone.utc).isoformat(), cluster=args.cluster,
                   job_id=args.job_id, requested=len(runs), captures=results)
    current = summary
    try:
        headers = authenticate(args.base, cookie)
        for preset, duration in runs:
            current = dict(preset=preset, duration_ms=duration)
            capture(args, headers, current, results)
            results.append(current)
            current = summary
        summary["status"] = "partial" if any(r["status"] == "partial" for r in results) else "complete"
    except (Invalid, ValueError, RecursionError, OSError, http.client.HTTPException, KeyboardInterrupt) as err:
        if isinstance(err, Invalid):
            error = str(err)
        elif isinstance(err, KeyboardInterrupt):
            error = "interrupted"
        elif isinstance(err, (ValueError, RecursionError)):
            error = "invalid_json"
        else:
            error = "io_or_transport_error"
        current.update(status="failed", error=error)
        if current is not summary:
            results.append(current)
        summary["status"] = "failed"
    text = json.dumps(summary, indent=2) + "\n"
    try:
        (args.out / "summary.json").write_text(text, encoding="utf-8")
    except OSError:
        sys.exit("cannot save run summary")
    sys.stdout.write(text)
    return {"complete": 0, "partial": 3, "failed": 1}[summary["status"]]


if __name__ == "__main__":
    sys.exit(main())
