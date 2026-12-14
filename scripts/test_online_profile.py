"""Offline contract tests for the Spectra client, not evidence of a live capture."""
import copy
from io import BytesIO
import json
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest
from urllib.parse import parse_qs, urlsplit

import online_profile as client


def stream(preset="point-getrusage", duration=3000, number=1):
    cid = "%032x" % number
    receipt = dict(id=cid, JobID="123", execution_id="c"*64, preset=preset,
                   phase="pending", last_seq="0", clock="CLOCK_MONOTONIC")
    meta = dict(type="meta", capture_id=cid, version=1, after_seq="0", capture=receipt)
    deadline = str(100 + duration * 1000000)
    end = dict(type="end", capture_id=cid, capture=dict(
        receipt, phase="ended", last_seq="1", reason="deadline", begin_earliest_ns="100",
        begin_latest_ns="101", deadline_ns=deadline, stop_bound_ns=deadline, released=True,
        coverage_state="observed", tail_complete=True, kernel_quality_flags="0"))
    row = dict(seq="1", job_id="123", capture_id=cid, kind="sample",
               observed_begin_ns="123", observed_end_ns="145")
    member = dict(tgid=427, start_ticks="103")
    if preset == "point-getrusage":
        row.update(schema="point_count/v1", kind="summary", target=dict(kind="syscall", name="getrusage"),
                   groups=[dict(member=member, hits="3")], kernel_quality_flags="0")
    elif preset == "span-wall":
        row.update(schema="span_wall/v1", pairing="strict", begin_ns="123", end_ns="145",
                   elapsed_ns="22", member=member)
    elif preset == "file-io":
        row.update(schema="file_io_sample/v1", op="pread64", transferred_bytes="32", ret="32",
                   begin_ns="123", end_ns="145", coverage_state="observed", member=member)
    else:
        mode, unit = ("oncpu", "samples") if preset == "on-cpu" else ("offcpu", "nanoseconds")
        row.update(schema="job_cpu_flamegraph/v1", folded="job;main 3\njob;malloc 2\n",
                   total_weight=5, mode=mode, unit=unit, diagnostics={"ring_full": 0, "clipped_weight": 0})
    return [meta, dict(type="heartbeat", capture_id=cid),
            dict(type="record", capture_id=cid, record=row), end]


def encode(frames):
    return b"".join(json.dumps(f).encode()+b"\n" for f in frames)


def check(frames, previous=None, overrides=None):
    preset = frames[0]["capture"]["preset"]
    report = dict(preset=preset, duration_ms=3000)
    headers = {"X-JobLens-Job-Id": "123", "X-JobLens-Execution-Id": "c"*64,
               "X-JobLens-Preset": preset, "X-JobLens-Capture-Id": frames[0]["capture_id"]}
    headers.update(overrides or {})
    client.consume(BytesIO(encode(frames)), BytesIO(), report, headers, previous or [])
    return report


class Contracts(unittest.TestCase):
    def test_reject_corruption(self):
        cases = [
            lambda f: f[0].update(after_seq="1"),
            lambda f: f[1].update(capture_id="bad"),
            lambda f: f[2]["record"].update(seq="2"),
            lambda f: f[2]["record"].update(job_id="124"),
            lambda f: f[2]["record"].update(schema="other/v1"),
            lambda f: f[2]["record"].update(observed_begin_ns="99"),
            lambda f: f[2]["record"]["groups"][0].update(hits="0"),
            lambda f: f[-1]["capture"].update(execution_id="d"*64),
            lambda f: f[-1]["capture"].update(last_seq="2"),
            lambda f: f[-1]["capture"].update(released=False),
            lambda f: f[-1]["capture"].update(coverage_state="unobserved"),
            lambda f: f[-1].update(type="error", code="rpc_unavailable"),
            lambda f: f.pop(),
        ]
        for i, mutate in enumerate(cases):
            frames = stream()
            mutate(frames)
            with self.subTest(i=i), self.assertRaises(client.Invalid):
                check(frames)

    def test_initial_high_water_is_not_a_cursor(self):
        frames = stream()
        frames[0]["capture"] = copy.deepcopy(frames[-1]["capture"])
        self.assertEqual(check(frames)["records"], 1)

    def test_header_and_prior_identity(self):
        previous = check(stream())
        with self.assertRaisesRegex(client.Invalid, "reused_capture_id"):
            check(stream(), [previous])
        with self.assertRaisesRegex(client.Invalid, "execution_changed"):
            check(stream(number=2), [dict(previous, execution_id="a"*64)])
        with self.assertRaisesRegex(client.Invalid, "header_mismatch"):
            check(stream(), overrides={"X-JobLens-Capture-Id": "9"*32})

    def test_clipped_only_is_not_stack_evidence(self):
        frames = stream("on-cpu")
        row = frames[2]["record"]
        row.update(folded="[other-stacks] 5\n", diagnostics={"clipped_weight": 5})
        with self.assertRaisesRegex(client.Invalid, "no_retained_stacks"):
            check(frames)

    def test_invalid_payloads(self):
        for preset, change in [("span-wall", dict(elapsed_ns="15")), ("file-io", dict(ret="3")),
                               ("on-cpu", dict(unit="nanoseconds")), ("off-cpu", dict(total_weight=6))]:
            frames = stream(preset)
            frames[2]["record"].update(change)
            with self.subTest(preset=preset), self.assertRaises(client.Invalid):
                check(frames)

    def test_partial(self):
        frames = stream()
        frames[-1]["capture"].update(coverage_state="partial", kernel_quality_flags="131072",
                                      tail_complete=False)
        result = check(frames)
        self.assertEqual(result["status"], "partial")
        self.assertIn("open_interval", result["quality_issues"])
        self.assertEqual(result["hits"], 3)

    def test_spectra_session_sequential_presets_and_folded(self):
        calls = []

        class Spectra(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                if (self.path != "/joblens/auth/csrf" or
                        self.headers.get("Cookie") != "__Host-joblens_session=my-session"):
                    self.send_error(401)
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"csrf_token":"my-csrf"}')

            def do_POST(self):
                url = urlsplit(self.path)
                params = parse_qs(url.query)
                if (url.path != "/joblens/api/v2/joblens/profiles/capture"
                        or self.headers.get("X-CSRF-Token") != "my-csrf"
                        or "__Host-joblens_session=my-session" not in self.headers.get("Cookie", "")
                        or params["job_id"] != ["517.0"] or params["cluster"] != ["Condor+A"]):
                    self.send_error(403)
                    return
                preset = params["preset"][0]
                duration = int(params["duration_ms"][0])
                calls.append((preset, duration))
                frames = stream(preset, duration, len(calls))
                if preset == "off-cpu":
                    frames[-1]["capture"].update(coverage_state="partial", kernel_quality_flags="65536")
                self.send_response(200)
                self.send_header("Content-Type", "application/x-ndjson")
                self.send_header("X-JobLens-Capture-Id", frames[0]["capture_id"])
                self.send_header("X-JobLens-Job-Id", "123")
                self.send_header("X-JobLens-Execution-Id", "c"*64)
                self.send_header("X-JobLens-Preset", preset)
                self.end_headers()
                self.wfile.write(encode(frames))

        server = HTTPServer(("127.0.0.1", 0), Spectra)
        threading.Thread(target=server.serve_forever, args=(0.02,), daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        with tempfile.TemporaryDirectory() as tmp:
            session, out = Path(tmp)/"cookie", Path(tmp)/"out"
            session.write_text("my-session")
            cmd = [sys.executable, str(Path(__file__).with_name("online_profile.py")),
                   "--base", "http://127.0.0.1:%s/joblens" % server.server_port,
                   "--session-file", str(session), "--cluster", "Condor+A", "--job-id", "517.0",
                   "--out", str(out)]
            presets = ["point-getrusage", "span-wall", "file-io", "on-cpu", "off-cpu"]
            for name in presets:
                cmd.extend(["--preset", name + (":500" if name == "file-io" else "")])
            result = subprocess.run(cmd, capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 3, (result.stdout, result.stderr))
            self.assertEqual(calls, [(n, 500 if n == "file-io" else 3000) for n in presets])
            report = json.loads((out/"summary.json").read_text())
            self.assertEqual([r["status"] for r in report["captures"]], ["complete"]*4+["partial"])
            self.assertEqual(len(list(out.glob("*.ndjson"))), 5)
            folded = list(out.glob("*.folded"))
            self.assertEqual(len(folded), 2)
            self.assertEqual(sorted(folded[0].read_text().splitlines()), ["job;main 3", "job;malloc 2"])
            self.assertNotRegex(result.stdout+result.stderr+"".join(f.read_text() for f in out.iterdir()),
                                "my-session|my-csrf")


if __name__ == "__main__":
    unittest.main()
