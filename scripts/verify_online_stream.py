#!/usr/bin/env python3
"""Verify one or two online v1 profile streams from a profile_experiment.py run."""
import argparse
from collections import Counter
import json
from pathlib import Path
import re

from profile_experiment import MAX_LINE, accept, is_decimal


def require(ok, message):
    if not ok:
        raise ValueError(message)


def number(value):
    require(is_decimal(value), "invalid decimal counter")
    return int(value)


def histogram(hist, unit, expected):
    require(hist["unit"] == unit and sum(number(n) for _, n in hist["bins"]) == expected,
            "histogram count or unit mismatch")


def member(row):
    pid = row["tgid"]
    birth = number(row["start_ticks"])
    require(type(pid) is int and pid > 0 and birth, "invalid process identity")
    return pid, birth


class Evidence:
    def __init__(self):
        self.fields = {}
        self.counts = Counter()
        self.issues = Counter()
        self.windows = set()
        self.io_ops = {}
        self.calls = set()
        self.io_kept = {}
        self.io_seen = Counter()
        self.transfers = set()

    def fixed(self, **fields):
        for key, value in fields.items():
            require(self.fields.setdefault(key, value) == value, f"{key} changed within stream")

    def issue(self, key, count=1):
        if count:
            self.issues[key] += count

    def add(self, data, begin, end):
        schema = data["schema"]
        self.fixed(schema=schema)
        if schema == "job_cpu_flamegraph/v1":
            self.flame(data)
            return
        self.fixed(backend=data["backend"])
        kind = data["kind"]
        require(kind in ("sample", "summary"), "not an observation")
        left, right = number(data["observed_begin_ns"]), number(data["observed_end_ns"])
        require(begin <= left <= right <= end, "payload outside envelope window")
        coverage = data["coverage_state"]
        require(coverage in ("observed", "partial"), "no coverage")
        if coverage == "partial":
            self.issue("partial_coverage")
        if number(data.get("kernel_quality_flags", "0")):
            self.issue("kernel_quality_flags")
        window = data["capture_id"], number(data["window_seq"])
        require(window[0] and window[1], "missing capture or window identity")
        if kind == "summary":
            require(window not in self.windows, "duplicate summary window")
            self.windows.add(window)
            self.counts["summaries"] += 1
        else:
            member(data["member"])
            require((left, right) == (number(data["begin_ns"]), number(data["end_ns"])),
                    "sample time mismatch")
            self.counts["samples"] += 1

        if schema == "point_count/v1":
            require(kind == "summary", "unexpected point sample")
            self.point(data)
        elif schema == "span_wall/v1":
            self.span(data, right - left)
        elif schema == "file_io_sample/v1":
            if kind == "sample":
                self.io_sample(data, window)
            else:
                self.io_summary(data, window)
        else:
            raise ValueError("unsupported profiler schema")

    def point(self, d):
        target = d["target"]
        require({"syscall": "syscall_tracepoint", "function": "uprobe", "usdt": "usdt"}.get(target["kind"]) ==
                d["backend"] and target["name"], "point target/backend mismatch")
        if target["kind"] == "usdt":
            require(isinstance(target["provider"], str) and target["provider"], "missing USDT provider")
            self.fixed(provider=target["provider"])
        self.fixed(target_kind=target["kind"], target=target["name"], group_by=d["group_by"])
        groups = d.get("groups", [])
        if d["coverage_state"] == "partial" and not groups:
            self.issue("no_verified_groups")
            return
        if d["group_by"] == "member":
            require(len({member(g["member"]) for g in groups}) == len(groups), "duplicate point member")
        else:
            require(d["group_by"] == "target" and len(groups) == 1, "invalid point grouping")
        self.counts["hits"] += sum(number(group["hits"]) for group in groups)

    def span(self, d, elapsed):
        target = d["target"]
        require({"function": "uprobe_uretprobe", "usdt_pair": "usdt_pair"}.get(target["kind"]) ==
                d["backend"], "span target/backend mismatch")
        self.fixed(target_kind=target["kind"], target=target.get("name", "usdt_pair"))
        if d["kind"] == "sample":
            require(number(d["elapsed_ns"]) == elapsed, "span elapsed time mismatch")
            self.counts["sample_elapsed_ns"] += elapsed
            return
        q = d["quality"]
        for key in ("partial", "count_overflow", "sum_overflow"):
            if q[key]:
                self.issue(key)
        for key in ("histogram_valid", "tails_valid"):
            if not q[key]:
                self.issue("invalid_" + key.split("_")[0])
        for key in ("orphan_end", "overlap", "mismatch", "ignored", "censored", "pending_full"):
            self.issue(key, number(q[key]))
        for fault in q["faults"]:
            self.issue("fault:" + fault)
        n, total = number(d["completed"]), number(d["sum_ns"])
        if q["histogram_valid"]:
            histogram(d["hist"], "ns", n)
        if n:
            low, high = number(d["min_ns"]), number(d["max_ns"])
            require(low * n <= total <= high * n, "span duration outside extrema")
            self.fields["min_ns"] = min(low, self.fields.get("min_ns", low))
            self.fields["max_ns"] = max(high, self.fields.get("max_ns", high))
        else:
            require(total == 0 and d["min_ns"] is None and d["max_ns"] is None, "empty span has duration")
        self.counts.update(completed=n, sum_ns=total, tail_kept=number(d["tail_kept"]))
        self.issue("tail_omitted", number(d["tail_omitted"]))

    def op(self, name):
        require(name in ("read", "write", "pread64", "pwrite64"), "unsupported I/O operation")
        return self.io_ops.setdefault(name, Counter())

    def io_sample(self, d, window):
        key = window[0], d["call_id"]
        require(key not in self.calls and key[1].startswith(str(window[1]) + ":"), "invalid or duplicate I/O call")
        self.calls.add(key)
        require(re.fullmatch(r"-?[0-9]{1,20}", d["ret"]), "invalid I/O return value")
        ret, requested, transferred = int(d["ret"]), number(d["requested_bytes"]), number(d["transferred_bytes"])
        if ret < 0:
            result = "restart" if ret in (-512, -513, -514, -516) else "errno" if ret >= -4095 else "unexpected"
        elif not ret:
            result = "zero"
        else:
            result = "short_positive" if ret < requested else "full_positive"
        require(d["result"] == result and transferred == max(0, ret), "I/O result or byte count mismatch")
        op = self.op(d["op"])
        op.update(samples=1, sampled_bytes=transferred)
        self.counts["sampled_bytes"] += transferred
        key = window, d["op"]
        self.io_seen[key] += 1
        if transferred:
            self.transfers.add(key)
        if d["stack"]["state"] in ("partial", "unavailable"):
            self.issue("stack_" + d["stack"]["state"])

    def io_summary(self, d, window):
        q, sampling = d["quality"], d["sampling"]
        require(q["counter_conservation"] is True and q["counter_overflow"] is False,
                "I/O counters lost conservation or overflowed")
        for key, value in q.items():
            if key not in ("counter_conservation", "counter_overflow"):
                self.issue(key, number(value))
        kept = 0
        for row in d["ops"]:
            matched, unique = number(row["matched"]), number(row["unique_kept"])
            histogram(row["request_hist"], "byte", matched)
            require(sum(map(number, row["results"].values())) == matched and unique <= matched,
                    "I/O results inconsistent with matched count")
            self.op(row["op"]).update(matched=matched, kept=unique)
            key = window, row["op"]
            require(key not in self.io_kept, "duplicate I/O operation summary")
            self.io_kept[key] = unique
            kept += unique
            self.counts["matched"] += matched
        require(kept == number(sampling["unique_enqueued"]), "I/O retained count mismatch")
        self.counts["enqueued"] += kept
        self.issue("ring_dropped", number(sampling["unique_ring_dropped"]))
        for key, value in d.get("stack_quality", {}).items():
            self.issue("summary_stack_" + key, number(value))
        for route in ("random", "tail"):
            if sampling[route]["selection_truncated"]:
                self.issue(route + "_selection_truncated")
        # Capture totals are cumulative. They are not per-window deltas.
        rejected = number(d["ring_capture_totals"]["rejected"])
        if rejected:
            self.issues["ring_rejected"] = max(self.issues["ring_rejected"], rejected)

    def flame(self, d):
        mode, unit = d["mode"], d["unit"]
        require((mode, unit) in (("oncpu", "samples"), ("offcpu", "nanoseconds")),
                "flamegraph mode/unit mismatch")
        self.fixed(mode=mode, unit=unit)
        total = clipped = 0
        for line in d["folded"].splitlines():
            stack, _, value = line.rpartition(" ")
            weight = number(value)
            require(stack.strip() and weight, "invalid folded stack")
            total += weight
            if stack == "[other-stacks]":
                clipped += weight
            elif any(frame and not frame.startswith("[") for frame in stack.split(";")[1:]):
                self.counts["stack_rows"] += 1
            else:
                self.issue("no_resolved_stack")
        require(type(d["total_weight"]) is int and total == d["total_weight"] and
                clipped == d["diagnostics"]["clipped_weight"], "folded weight mismatch")
        self.counts["total_weight"] += total
        for key, value in d["diagnostics"].items():
            require(type(value) is int and value >= 0, "invalid diagnostic")
            if key == "instance_pending_reclaimed_total":
                self.fields[key] = max(value, self.fields.get(key, 0))
            else:
                self.issue(key, value)

    def result(self):
        c = self.counts
        if self.io_ops:
            self.fields["ops"] = self.io_ops
            # The stream may start/end mid-window; summaries and samples
            # arrive independently. Never equate all seen calls to enqueued.
            for key, kept in self.io_kept.items():
                require(self.io_seen[key] <= kept, "more I/O calls than kept in the reported window")
                self.issue("enqueued_not_seen", kept - self.io_seen[key])
            self.counts["samples_outside_summaries"] = sum(
                n for key, n in self.io_seen.items() if key not in self.io_kept)
            ok = any(self.io_kept.get(key, 0) for key in self.transfers)
            reason = "need a positive I/O transfer and matching capture, window and operation summary"
        else:
            ok = bool(c["hits"] or c["completed"] or c["stack_rows"])
            reason = "no positive point hits, completed spans or weighted stacks"
        result = dict(self.fields, **c, ok=ok, quality_complete=ok and not self.issues, quality_issues=self.issues)
        if not ok:
            result["error"] = reason
        return result


def verify_source(path, name, source, native_id):
    evidence = Evidence()
    stats = dict(profiles=0, heartbeats=0)
    terminal = None
    with path.open("rb") as stream:
        for line in iter(lambda: stream.readline(MAX_LINE + 1), b""):
            require(not terminal and len(line) <= MAX_LINE and line.endswith(b"\n"), "truncated or trailing frame")
            frame = json.loads(line)
            terminal = accept(name, stats, frame, None)
            require(terminal in (None, "end"), terminal)
            if frame["type"] != "profile":
                continue
            data = frame["data"]
            require(data["job_id"] == stats["JobID"] and data["collector"] == name and
                    data.get("job_native_id", native_id) == native_id, "payload identity mismatch")
            begin, end = int(frame["observed_begin_ns"]), int(frame["observed_end_ns"])
            require(begin > 0, "invalid observation window")
            evidence.add(data, begin, end)
    require(stats["profiles"] and all(source.get(k) == v for k, v in stats.items()) and
            source["stop"] == (terminal or "duration"), "capture summary mismatch or no profiles")
    return dict(evidence.result(), profiles=stats["profiles"], heartbeats=stats["heartbeats"])


def verify(directory):
    summary = json.loads((directory / "summary.json").read_text())
    sources = summary["sources"]
    require(summary["ok"] is True and isinstance(sources, dict) and 1 <= len(sources) <= 2,
            "need one or two successful captures")
    require(len({(s["JobID"], s["execution_id"]) for s in sources.values()}) == 1 and
            len({s["stream_id"] for s in sources.values()}) == len(sources), "inconsistent execution or streams")
    results = {}
    for name, source in sources.items():
        require(re.fullmatch(r"[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}", name), "invalid collector name")
        try:
            results[name] = verify_source(directory / (name + ".ndjson"), name, source, summary["job_id"])
        except (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError) as exc:
            results[name] = dict(ok=False, quality_complete=False, error=str(exc))
    return dict(ok=all(s["ok"] for s in results.values()),
                quality_complete=all(s["quality_complete"] for s in results.values()), sources=results)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        report = verify(args.directory)
    except (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError) as exc:
        report = dict(ok=False, quality_complete=False, error=str(exc))
    print(json.dumps(report, indent=2, allow_nan=False))
    raise SystemExit(0 if report["ok"] else 1)
