#!/usr/bin/env python3
"""Recompute the two experimental streams from their raw counters, offline."""
import argparse
import json
import math
from pathlib import Path


def require(condition, message):
    if not condition:
        raise ValueError(message)


def count(value):
    require(type(value) is int and value >= 0, "expected a non-negative integer counter")
    return value


def samples(directory, name, source):
    require(Path(name).name == name, "invalid collector name")
    previous_end = 0
    seq = 0
    with (directory / (name + ".ndjson")).open() as stream:
        meta = json.loads(next(stream))
        require(meta["type"] == "meta" and meta["collector_name"] == name and
                all(meta[k] == source[k] for k in ("JobID", "execution_id", "stream_id")),
                "meta does not match the capture summary")
        for line in stream:
            frame = json.loads(line)
            require(frame["stream_id"] == meta["stream_id"], "stream changed")
            if frame["type"] in ("heartbeat", "end"):
                continue
            seq += 1
            begin, end = int(frame["observed_begin_ns"]), int(frame["observed_end_ns"])
            require(frame["type"] == "profile" and frame["sequence"] == seq, "missing profile")
            require(0 < begin <= end and end > previous_end, "invalid observation window")
            yield frame["data"], begin, end
            previous_end = end
    require(seq == source["profiles"] and seq >= 2, "need at least two complete samples per source")


def verify_stream(frames, cpu):
    rows_key, birth_key = ("process_data", "starttime") if cpu else ("processes", "start_ticks")
    rates = ("cpuPercent",) if cpu else ("rchar_speed", "wchar_speed")
    counters = ("utime", "stime", "cutime", "cstime") if cpu else ("rchar", "wchar")
    checks = {k: 0 for k in rates}
    largest_error = {k: 0.0 for k in rates}
    previous = {}
    last_clock = last_cores = 0
    omitted = 0

    def check(field, value, reference):
        require(type(value) in (float, int) and math.isfinite(value) and value >= 0,
                f"invalid {field}")
        error = abs(value - reference)
        require(error <= max(0.01, abs(reference) * 0.001), f"{field} outside tolerance")
        largest_error[field] = max(largest_error[field], error)

    for data, begin, end in frames:
        clock = count(data["system_cpu_ticks" if cpu else "sample_mono_ns"])
        cores = count(data["online_cpus"]) if cpu else 1
        if not cpu:
            require(begin <= clock <= end and clock > last_clock, "invalid IO sample time")
        current = {}
        cpu_total = []
        for row in data[rows_key]:
            key = count(row["pid"]), count(row[birth_key])
            require(all(key) and key not in current, "invalid or repeated process identity")
            current[key] = tuple(count(row[k]) for k in counters)
            if not any(field in row for field in rates):
                omitted += 1
                continue
            require(key in previous and cores == last_cores and cores > 0 and clock > last_clock,
                    "rate without a valid baseline")
            deltas = [n - p for n, p in zip(current[key], previous[key])]
            require(min(deltas) >= 0, "rate across a counter reset")
            if cpu:
                reference = [100 * cores * sum(deltas) / (clock - last_clock)]
                cpu_total.extend(reference)
            else:
                require(begin <= last_clock, "IO window excludes the baseline")
                reference = [delta * 1_000_000_000 / (clock - last_clock) for delta in deltas]
            for field, expected in zip(rates, reference):
                check(field, row[field], expected)
                checks[field] += 1
        require(current, "empty profile")
        if cpu:
            summary = data["summary"]
            require(("cpuPercent" in summary) == bool(cpu_total), "invalid CPU summary availability")
            if cpu_total:
                check("cpuPercent", summary["cpuPercent"], math.fsum(cpu_total))
            require(summary["mem_rss_kb"] == sum(count(r["mem_rss_kb"]) for r in data[rows_key]),
                    "RSS summary mismatch")
        previous, last_clock, last_cores = current, clock, cores
    require(all(checks.values()), "no usable rate pairs")
    return dict(checked=checks, max_absolute_error=largest_error, rows_without_rate=omitted)


def verify(directory, cpu_name, io_name):
    summary = json.loads((directory / "summary.json").read_text())
    require(summary["ok"] is True and cpu_name != io_name, "incomplete experiment")
    cpu, io = (summary["sources"][name] for name in (cpu_name, io_name))
    require(all(cpu[k] == io[k] for k in ("JobID", "execution_id")) and cpu["stream_id"] != io["stream_id"],
            "inconsistent execution")
    return {"cpu": verify_stream(samples(directory, cpu_name, cpu), True),
            "io": verify_stream(samples(directory, io_name, io), False)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--collectors", nargs=2, default=["cpumem_collector", "new_io_usage"])
    args = parser.parse_args()
    try:
        print(json.dumps(verify(args.directory, *args.collectors), indent=2, allow_nan=False))
    except (OSError, ValueError, TypeError, KeyError, RuntimeError, OverflowError) as exc:
        parser.exit(1, f"verification failed: {exc}\n")
