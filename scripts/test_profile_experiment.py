"""Offline client contract tests; no live job or node required."""
import json
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit


class CaptureTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.secret = "private-test-session"
        (self.directory / "session").write_text(self.secret)
        self.ready = threading.Barrier(2, timeout=2)
        self.stop = threading.Event()
        self.change = lambda frames: None
        self.deny = False
        case = self

        class Server(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                url = urlsplit(self.path)
                params = parse_qs(url.query)
                name = params.pop("collector")[0]
                if (url.path != "/joblens/api/v2/joblens/profiles/stream" or
                        params != {"cluster": ["test+cluster"], "job_id": ["517.0"], "format": ["ndjson"]} or
                        self.headers.get("Cookie") != "__Host-joblens_session=" + case.secret):
                    self.send_error(400)
                    return
                case.ready.wait()  # A sequential client cannot open both.
                if case.deny:
                    self.send_response(429)
                    self.end_headers()
                    self.wfile.write(json.dumps({"code": "rate_limited", "message": case.secret}).encode())
                    return
                self.send_response(200)
                self.send_header("Content-Type", "application/x-ndjson")
                self.send_header("X-JobLens-Job-Id", "4160")
                self.send_header("X-JobLens-Stream-Id", name)
                self.send_header("X-JobLens-Collector", name)
                self.send_header("X-JobLens-Format", "ndjson")
                self.end_headers()
                frames = [
                    dict(type="meta", version=1, JobID="4160", execution_id="a"*64,
                         collector_name=name, format="ndjson"),
                    dict(type="heartbeat"),
                    dict(type="profile", sequence=1, observed_begin_ns="100",
                         observed_end_ns="105", data={"count": 1}, channel="document", payload_format="json"),
                    dict(type="end", reason="job_retired", ok=True),
                ]
                if name == "new_io_usage":
                    case.change(frames)
                self.wfile.write(b"".join(json.dumps(dict(f, stream_id=name)).encode()+b"\n" for f in frames))
                if case.hold:
                    case.stop.wait(5)

        self.hold = False
        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Server)
        threading.Thread(target=self.httpd.serve_forever, args=(0.02,), daemon=True).start()
        self.addCleanup(self.httpd.server_close)
        self.addCleanup(self.httpd.shutdown)
        self.addCleanup(self.stop.set)

    def capture(self, expected, duration=2, collectors=()):
        if len(collectors) == 1:
            self.ready = threading.Barrier(1)
        out = self.directory / "run"
        proc = subprocess.run([
            sys.executable, str(Path(__file__).with_name("profile_experiment.py")),
            "--base", "http://127.0.0.1:%d/joblens/" % self.httpd.server_port,
            "--cluster", "test+cluster", "--job-id", "517.0", "--out", str(out),
            "--session-file", str(self.directory / "session"), "--duration", str(duration),
            *(["--collectors", *collectors] if collectors else []),
        ], capture_output=True, text=True, timeout=4)
        self.assertEqual(proc.returncode, expected, (proc.stdout, proc.stderr))
        self.assertNotIn(self.secret, proc.stdout + proc.stderr + "".join(p.read_text() for p in out.iterdir()))
        return json.loads((out / "summary.json").read_text())

    def test_concurrent_streams(self):
        result = self.capture(0)
        self.assertTrue(result["ok"])
        for source, stats in result["sources"].items():
            self.assertEqual((stats["profiles"], stats["heartbeats"]), (1, 1))
            records = (self.directory / "run" / (source + ".ndjson")).read_text().splitlines()
            self.assertEqual(json.loads(records[2])["data"], {"count": 1})

    def test_single_collector(self):
        result = self.capture(0, collectors=["point"])
        self.assertEqual(list(result["sources"]), ["point"])
        self.assertEqual(result["sources"]["point"]["profiles"], 1)

    def verify_online(self, data, expected=0):
        def replace(frames):
            base = frames.pop(2)
            for seq, payload in enumerate(data, 1):
                doc = dict(collector="new_io_usage", job_id="4160", **payload)
                frames.insert(-1, dict(base, sequence=seq, data=doc))
        self.change = replace
        self.capture(0, collectors=["new_io_usage"])
        proc = subprocess.run([
            sys.executable, "-B", str(Path(__file__).with_name("verify_online_stream.py")),
            str(self.directory / "run"),
        ], capture_output=True, text=True, timeout=3)
        self.assertEqual(proc.returncode, expected, (proc.stdout, proc.stderr))
        return json.loads(proc.stdout)["sources"]["new_io_usage"]

    def point(self, hits):
        return dict(schema="point_count/v1", kind="summary", target=dict(kind="function", name="work"),
                    backend="uprobe", group_by="target", groups=[dict(hits=hits)],
                    capture_id="a", window_seq="1", coverage_state="observed",
                    observed_begin_ns="101", observed_end_ns="105")

    def test_function_point(self):
        self.assertEqual(self.verify_online([self.point("7")])["hits"], 7)

    def test_usdt_point(self):
        event = self.point("13")
        event.update(backend="usdt", target=dict(kind="usdt", provider="joblens", name="loop"))
        result = self.verify_online([event])
        self.assertEqual((result["provider"], result["target"], result["hits"]), ("joblens", "loop", 13))

    def test_no_point_hits(self):
        self.assertFalse(self.verify_online([self.point("0")], 1)["ok"])

    def test_offcpu_weight_and_quality(self):
        data = dict(schema="job_cpu_flamegraph/v1", mode="offcpu", unit="nanoseconds",
                    folded="a;b 10\na;c 25\n", total_weight=35,
                    diagnostics=dict(ring_full=1, clipped_weight=0))
        result = self.verify_online([data])
        self.assertEqual(result["total_weight"], 35)
        self.assertIn("ring_full", result["quality_issues"])
        self.assertFalse(result["quality_complete"])

    def test_false_folded_total(self):
        data = dict(schema="job_cpu_flamegraph/v1", mode="oncpu", unit="samples",
                    folded="a;b 3\n", total_weight=4, diagnostics={"clipped_weight": 0})
        self.assertIn("weight mismatch", self.verify_online([data], 1)["error"])

    def test_no_usable_stack(self):
        data = dict(schema="job_cpu_flamegraph/v1", mode="oncpu", unit="samples",
                    folded="worker;[no-stack] 2\n", total_weight=2,
                    diagnostics=dict(clipped_weight=0, unresolved_samples=2))
        self.assertFalse(self.verify_online([data], 1)["ok"])

    def test_span_summary_and_tail(self):
        base = dict(schema="span_wall/v1", target=dict(kind="function", name="work"),
                    backend="uprobe_uretprobe", capture_id="a", window_seq="1",
                    coverage_state="observed", observed_begin_ns="100", observed_end_ns="105")
        summary = dict(base, kind="summary", completed="1", sum_ns="5", min_ns="5", max_ns="5",
                       hist=dict(unit="ns", bins=[[3, "1"]]), tail_kept="1", tail_omitted="0",
                       quality=dict(count_overflow=False, sum_overflow=False, histogram_valid=True,
                                    tails_valid=True, faults=[], partial=False, orphan_end="0",
                                    overlap="0", mismatch="0", ignored="0", censored="0", pending_full="0"))
        tail = dict(base, kind="sample", begin_ns="100", end_ns="105", elapsed_ns="5",
                    member=dict(tgid=42, start_ticks="7"))
        result = self.verify_online([summary, tail])
        self.assertEqual((result["completed"], result["sum_ns"], result["samples"]), (1, 5, 1))

    def io_records(self):
        base = dict(schema="file_io_sample/v1", backend="syscall_fd_only", coverage_state="observed",
                    capture_id="a", window_seq="1", observed_begin_ns="100", observed_end_ns="105")
        sample = dict(base, kind="sample", op="read", member=dict(tgid=42, start_ticks="7"),
                      call_id="1:0:1", begin_ns="100", end_ns="105", ret="16", result="short_positive",
                      requested_bytes="32", transferred_bytes="16", stack=dict(state="disabled"))
        summary = dict(base, kind="summary", quality=dict(counter_conservation=True, counter_overflow=False),
                       ops=[dict(op="read", matched="1", unique_kept="1", results=dict(short_positive="1"),
                                 request_hist=dict(unit="byte", bins=[[6, "1"]]))],
                       sampling=dict(unique_enqueued="1", unique_ring_dropped="0",
                                     random=dict(selection_truncated=False), tail=dict(selection_truncated=False)),
                       ring_capture_totals=dict(rejected="0"))
        return [summary, sample]

    def test_io_summary_before_sample(self):
        result = self.verify_online(self.io_records())
        self.assertEqual((result["matched"], result["sampled_bytes"]), (1, 16))

    def test_unrelated_io_summary(self):
        frames = self.io_records()
        frames[0]["capture_id"] = "another"
        self.assertFalse(self.verify_online(frames, 1)["ok"])

    def test_deadline_while_peer_idle(self):
        self.hold = True
        self.change = lambda frames: frames.pop()
        result = self.capture(0, duration=0.4)
        self.assertEqual(result["sources"]["new_io_usage"]["stop"], "duration")

    def test_wrong_execution(self):
        self.change = lambda frames: frames[0].update(execution_id="b"*64)
        result = self.capture(1)
        self.assertIn("execution_id_mismatch", result["errors"])
        self.assertTrue(any(s["profiles"] == 0 for s in result["sources"].values()))

    def test_wrong_internal_job(self):
        self.change = lambda frames: frames[0].update(JobID="517")
        self.assertEqual(self.capture(1)["sources"]["new_io_usage"]["stop"], "header_mismatch")

    def test_heartbeat_only(self):
        self.change = lambda frames: frames.pop(2)
        self.assertIn("new_io_usage:no_profiles", self.capture(1)["errors"])

    def test_gap_overrides_clean_end(self):
        self.change = lambda frames: frames.insert(-1, dict(type="gap", reason="queue_full"))
        result = self.capture(1)["sources"]["new_io_usage"]
        self.assertEqual((result["stop"], result["reason"]), ("gap", "queue_full"))

    def test_missing_sequence(self):
        self.change = lambda frames: frames[2].update(sequence=2)
        self.assertEqual(self.capture(1)["sources"]["new_io_usage"]["stop"], "invalid_sequence")

    def test_reversed_observation(self):
        self.change = lambda frames: frames[2].update(observed_begin_ns="106")
        self.assertEqual(self.capture(1)["sources"]["new_io_usage"]["stop"], "invalid_window")

    def test_early_eof(self):
        self.change = lambda frames: frames.pop()
        self.assertEqual(self.capture(1)["sources"]["new_io_usage"]["stop"], "unexpected_eof")

    def test_denied(self):
        self.deny = True
        self.assertEqual(self.capture(1)["sources"]["new_io_usage"]["stop"], "http_429_rate_limited")


if __name__ == "__main__":
    unittest.main()
