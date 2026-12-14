"""Offline exercise of the official Python MCP transport with a simulated gateway."""
import json
import os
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
        self.session = self.root / "session"
        self.session.write_text("test-cookie")
        self.grant = self.root / "issued"
        self.out = self.root / "run"
        self.calls = []
        self.control = []
        self.reject = False
        self.client_class = httpx.AsyncClient
        self.args = ["--base", "https://spectra.example/joblens", "--cluster", "pool",
                     "--job-id", "526.0"]
        self.owner = ["--session-file", str(self.session)]
        self.dest = ["--out", str(self.out)]

    def gateway(self, request):
        path = request.url.path.removeprefix("/joblens")
        if path != "/api/v2/joblens/mcp":
            self.assertNotIn("Authorization", request.headers)
            self.assertIn("__Host-joblens_session=test-cookie", request.headers["Cookie"])
            self.control.append(request.method)
            if request.method == "GET":
                self.assertEqual(path, "/auth/csrf")
                return httpx.Response(200, json={"csrf_token": "test-csrf"})
            self.assertEqual(request.headers["X-CSRF-Token"], "test-csrf")
            if request.method == "POST":
                self.assertEqual(path, "/api/v2/joblens/mcp-grants")
                self.assertEqual(json.loads(request.content), {"cluster": "pool", "job_id": "526.0"})
                return httpx.Response(201, json={"id": "test-id", "token": "private-grant",
                                                 "expires_at": "2027-01-01T00:00:00Z"})
            self.assertEqual((request.method, path), ("DELETE", "/api/v2/joblens/mcp-grants/test-id"))
            return httpx.Response(204)
        self.assertEqual(request.headers["Authorization"], "Bearer private-grant")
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
                data = {"status": "running", "operation_id": args["operation_id"]}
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
            result = {"structuredContent": data, "content": [], "isError": self.reject}
        return httpx.Response(200, json={"jsonrpc": "2.0", "id": rpc["id"], "result": result})

    async def invoke(self, options):
        def factory(**kwargs):
            return self.client_class(transport=httpx.MockTransport(self.gateway), **kwargs)
        with patch.object(agent.httpx, "AsyncClient", factory):
            return await agent.run(agent.arguments(self.args + options))

    async def test_real_sdk_sequence_stop_and_redaction(self):
        await self.invoke(self.owner + self.dest + ["--test-stop"])
        self.assertEqual(self.control[-1], "DELETE")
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
        self.assertNotRegex(text+json.dumps(report), "private-|test-cookie|test-id|test-csrf")

    async def test_grant_only_and_external_run(self):
        await self.invoke(self.owner + ["--issue-grant", str(self.grant)])
        self.assertEqual(self.control, ["GET", "POST"])
        self.assertEqual(os.stat(self.grant).st_mode & 0o777, 0o600)
        self.assertEqual(self.grant.read_text().strip(), "private-grant")
        self.control.clear()
        await self.invoke(["--grant-file", str(self.grant)] + self.dest)
        self.assertFalse(self.control)

    async def test_revoke_after_mcp_failure(self):
        self.reject = True
        with self.assertRaises(Exception):
            await self.invoke(self.owner + self.dest)
        self.assertEqual(self.control[-1], "DELETE")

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
