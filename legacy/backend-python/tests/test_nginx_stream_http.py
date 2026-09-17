import json
import os
import socket
import subprocess
from pathlib import Path
from threading import Event

import anyio
import httpx
import pytest
from fastapi import FastAPI, Request
from starlette.responses import StreamingResponse

from backend.tests.test_stream_http import serve
from backend.share.service import build_public_url, build_share_url, build_intro_url


def test_container_proxy_when_stream_waits_preserves_headers_and_hides_tokens(tmp_path: Path) -> None:
    binary = os.environ.get("JOBLENS_TEST_NGINX")
    if not binary:
        pytest.skip("设置JOBLENS_TEST_NGINX运行真实代理验证")
    upstream = FastAPI()
    release = Event()
    closed = Event()

    @upstream.api_route("/{path:path}", methods=["GET", "POST"])
    async def endpoint(path: str, request: Request):
        if request.query_params.get("urls") == "1":
            return {"legacy": build_share_url(request, "fixture"), "stream": build_public_url(request, "/api/v2/share/fixture/stream"), "guide": build_public_url(request, "/api/v2/agent/fixture/guide"), "intro": build_intro_url(request)}
        data = {"path": path, "prefix": request.headers.get("x-forwarded-prefix", ""), "cookie": request.headers.get("cookie"), "authorization": request.headers.get("authorization"), "csrf": request.headers.get("x-csrf-token")}
        if path.endswith("/stream"):
            async def chunks():
                try:
                    yield (json.dumps(data) + "\n").encode()
                    await anyio.to_thread.run_sync(release.wait, 4)
                    yield b'{"done":true}\n'
                finally:
                    closed.set()
            return StreamingResponse(chunks(), media_type="application/x-ndjson")
        return data

    with serve(upstream) as upstream_url, socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
        probe.close()
        template = (Path(__file__).parents[2] / "nginx/container.conf").read_text()
        rendered = template.replace("${BACKEND_UPSTREAM}", upstream_url.removeprefix("http://")).replace("listen 8080;", f"listen 127.0.0.1:{port};").replace("/var/log/nginx/", str(tmp_path) + "/")
        config = tmp_path / "nginx.conf"
        config.write_text(f"daemon off; master_process off; pid {tmp_path}/nginx.pid; error_log {tmp_path}/startup.log; events {{}} http {{ {rendered} }}")
        check = subprocess.run([binary, "-t", "-p", str(tmp_path), "-c", str(config), "-e", str(tmp_path / "startup.log")], capture_output=True, text=True, check=True)
        print(check.stderr)
        with subprocess.Popen([binary, "-p", str(tmp_path), "-c", str(config), "-e", str(tmp_path / "startup.log")], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as process:
            try:
                with httpx.Client(base_url=f"http://127.0.0.1:{port}", timeout=2, transport=httpx.HTTPTransport(retries=8)) as client:
                    headers = {"Cookie": "session=fixture", "Authorization": "Bearer fixture", "X-CSRF-Token": "fixture"}
                    for prefix in ("", "/joblens"):
                        for route in ("share/secret-fixture", "agent/secret-fixture/guide", "agent/secret-fixture/share", "share/secret-fixture/stream", "share/secret-fixture/availability", "joblens/job_monitor_data/stream", "docs/data-intro"):
                            links = client.get(prefix + "/api/v2/" + route, params={"urls": "1"}, headers={"X-Forwarded-Host": "attacker.invalid:9999", "X-Forwarded-Prefix": "/evil"}).json()
                            base = f"http://127.0.0.1:{port}{prefix}"
                            assert links == {"legacy": base + "/api/v2/share/fixture", "stream": base + "/api/v2/share/fixture/stream", "guide": base + "/api/v2/agent/fixture/guide", "intro": base + "/api/v2/docs/data-intro"}
                        release.clear()
                        closed.clear()
                        path = prefix + "/api/v2/share/secret-fixture/stream"
                        with client.stream("GET", path, headers=headers) as response:
                            row = json.loads(next(response.iter_lines()))
                            assert row == {"path": "api/v2/share/secret-fixture/stream", "prefix": prefix, "cookie": "session=fixture", "authorization": "Bearer fixture", "csrf": "fixture"}
                            assert "no-store" in response.headers["cache-control"]
                            assert not release.is_set()
                            assert "content-encoding" not in response.headers
                        release.set()
                        assert closed.wait(5)
                        for path in ("share/secret-fixture/availability", "share/secret-fixture", "agent/secret-fixture/guide", "agent/secret-fixture/collect"):
                            response = client.get(prefix + "/api/v2/" + path, headers=headers)
                            assert response.json()["prefix"] == prefix
                        release.clear()
                        with client.stream("POST", prefix + "/api/v2/joblens/job_monitor_data/stream", headers=headers) as response:
                            assert json.loads(next(response.iter_lines()))["prefix"] == prefix
                        release.set()
            finally:
                release.set()
                process.terminate()
                process.wait(timeout=10)
        logs = "".join(path.read_text() for path in tmp_path.glob("*.log"))
        assert "secret-fixture" not in logs
        print("nginx real HTTP: prefixed/unprefixed stream + availability + token routes, headers, early chunk, no token logs; process stopped")
