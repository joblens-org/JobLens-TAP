"""Offline exercise of the official Python MCP transport with a simulated gateway."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import httpx

import profile_agent as agent


class AgentTest(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.token = self.root / "token"
        self.token.write_text("private-agent-token\n")
        self.token.chmod(0o600)
        self.out = self.root / "run"
        self.calls = []
        self.background_status = "accepted"
        self.client_class = httpx.AsyncClient
        self.args = ["--base", "https://spectra.example/joblens", "--cluster", "pool",
                     "--job-id", "526.0", "--token-file", str(self.token), "--out", str(self.out)]

    def gateway(self, request):
        self.assertEqual(request.url.path, "/joblens/api/v2/joblens/mcp")
        self.assertEqual(request.headers["Authorization"], "Bearer private-agent-token")
        self.assertNotIn("Cookie", request.headers)
        self.assertNotIn("X-CSRF-Token", request.headers)
        rpc = json.loads(request.content)
        if rpc["method"] == "initialize":
            result = {"protocolVersion": rpc["params"]["protocolVersion"],
                      "capabilities": {"tools": {}}, "serverInfo": {"name": "test", "version": "1"}}
        elif rpc["method"] == "notifications/initialized":
            return httpx.Response(202)
        elif rpc["method"] == "tools/list":
            result = {"tools": [{"name": name, "inputSchema": {"type": "object"}} for name in
                                ("attach_job", "get_job_metrics", "list_profile_capabilities",
                                 "capture_profile", "stop_profile")]}
        else:
            self.assertEqual(rpc["method"], "tools/call")
            name = rpc["params"]["name"]
            args = rpc["params"]["arguments"]
            self.calls.append((name, args))
            if name == "attach_job":
                data = {"attach_id": "private-attachment"}
            elif name == "get_job_metrics":
                self.assertEqual(args["seconds"], 300)
                data = {"status": "unavailable"}
            elif name == "list_profile_capabilities":
                data = {"presets": ["on-cpu", "off-cpu", "span-wall", "file-io"]}
            elif name == "capture_profile" and args["background"]:
                data = {"status": self.background_status, "operation_id": args["operation_id"]}
            else:
                stopping = name == "stop_profile"
                preset = "on-cpu" if stopping else args["preset"]
                data = {"status": "partial" if stopping else "complete", "preset": preset,
                        "operation_id": args["operation_id"], "released": True, "records": 1,
                        "reason": "stopped" if stopping else "deadline", "secret": "private-text"}
                if preset.endswith("-cpu"):
                    data.update(total_weight=37, unit="samples" if preset == "on-cpu" else "nanoseconds")
                elif preset == "span-wall":
                    data.update(completed_spans=2, elapsed_ns_sum=28)
            result = {"structuredContent": data, "content": [], "isError": False}
        return httpx.Response(200, json={"jsonrpc": "2.0", "id": rpc["id"], "result": result})

    async def invoke(self, options):
        def factory(**kwargs):
            return self.client_class(transport=httpx.MockTransport(self.gateway), **kwargs)
        with patch.object(agent.httpx, "AsyncClient", factory):
            return await agent.run(agent.arguments(self.args + options))

    async def test_real_sdk_sequence_stop_and_redaction(self):
        await self.invoke(["--test-stop"])
        self.assertEqual([args["duration_ms"] for tool, args in self.calls if tool == "capture_profile"],
                         [1600, 1600, 1600, 60000])
        self.assertEqual([args["preset"] for name, args in self.calls
                          if name == "capture_profile" and not args["background"]],
                         ["on-cpu", "off-cpu", "span-wall"])
        self.assertEqual(self.calls[-1][0], "stop_profile")
        self.assertEqual(self.calls[-1][1]["operation_id"], self.calls[-2][1]["operation_id"])
        report = json.loads((self.out/"report.json").read_text())
        self.assertTrue(report["test_stop"]["released"])
        text = (self.out/"report.md").read_text()
        self.assertIn("规则", text)
        self.assertIn("不可用", text)
        self.assertNotIn("temporary_grant_revoked", report)
        self.assertNotIn("private-", text + json.dumps(report))

    async def test_running_receipt_and_custom_duration(self):
        self.background_status = "running"
        await self.invoke(["--duration-ms", "2000", "--test-stop"])
        self.assertEqual([args["duration_ms"] for tool, args in self.calls if tool == "capture_profile"],
                         [2000, 2000, 2000, 60000])
        self.assertEqual(self.calls[-1][0], "stop_profile")

    async def test_private_token_file_required(self):
        self.token.chmod(0o644)
        with self.assertRaisesRegex(agent.AgentError, "0600"):
            await self.invoke([])
        self.assertFalse(self.calls)
        self.assertFalse(self.out.exists())

    def test_data_dependent_followup(self):
        options = ["file-io", "span-wall"]
        metrics = {"status": "partial", "metrics": {"io_read_bytes_per_second": {"avg": 16, "samples": 3}}}
        self.assertEqual(agent.followup(metrics, [], options)[0], "file-io")
        metrics["metrics"]["io_read_bytes_per_second"]["samples"] = 0
        self.assertIsNone(agent.followup(metrics, [], options)[0])

    def test_missing_metrics_and_empty_windows_are_not_measurements(self):
        metrics = agent.clean_metrics({"status": "partial", "metrics": {
            "cpu_percent": {"samples": 2, "avg": 0},
            "io_read_bytes_per_second": {"samples": 1, "avg": None},
            "io_write_bytes_per_second": {"samples": 0, "avg": 9},
        }})
        self.assertEqual(metrics["metrics"]["cpu_percent"]["avg"], 0)
        for key in agent.IO_FIELDS:
            self.assertNotIn("avg", metrics["metrics"][key])
        empty = [{"status": "unobserved", "preset": "on-cpu"},
                 {"status": "zero", "preset": "off-cpu"}]
        self.assertIsNone(agent.followup(metrics, empty, ["file-io", "span-wall"])[0])
        for capture in empty:
            self.assertIn("不能据此推断", agent.describe(capture))


if __name__ == "__main__":
    unittest.main()
