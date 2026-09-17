"""真实 nginx 双代理链路：长游标续传与边界拒绝。"""
import json
import os
import socket
import subprocess
from contextlib import asynccontextmanager, contextmanager
from pathlib import Path
from collections.abc import Iterator

import httpx
import pytest
from fastapi import FastAPI, Request
from starlette.responses import Response

from backend.api import streaming
from backend.clusters.resolver import ClusterConfig
from backend.db.engine import get_db, reset_db
from backend.tap.stream_client import stream_lifespan
from backend.tap.stream_cursor import CursorCodec, CursorError
from backend.tests.test_stream_http import serve


@contextmanager
def nginx_proxy(tmp_path: Path, upstream: str) -> Iterator[str]:
    binary = os.environ.get("TEST_NGINX_BINARY", "/tmp/opencode/nginx-1.27.5/objs/nginx")
    if not Path(binary).is_file():
        pytest.skip("设置 TEST_NGINX_BINARY 以运行真实代理回归")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    root = tmp_path / str(port)
    root.mkdir()
    (root / "logs").mkdir()
    config = root / "nginx.conf"
    config.write_text(
        f"pid {root}/nginx.pid; error_log {root}/error.log;\n"
        "events {} http { access_log off; client_body_temp_path " + str(root) + ";"
        f"server {{ listen 127.0.0.1:{port}; location / {{ proxy_pass {upstream}; "
        "proxy_http_version 1.1; proxy_buffering off; } } }", encoding="utf-8",
    )
    subprocess.run([binary, "-p", str(root), "-c", str(config)], check=True)
    try:
        yield f"http://127.0.0.1:{port}"
    finally:
        subprocess.run([binary, "-p", str(root), "-c", str(config), "-s", "quit"], check=True)


def test_large_resume_when_both_hops_use_nginx(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    # Given：实际 TCP 服务与两层默认 nginx，无请求头扩容。
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "share.db"))
    reset_db()
    monkeypatch.setattr(streaming.cluster_resolver, "get_cluster_config", lambda name: ClusterConfig(name=name, display_name=name, tags=["ops"], type="slurm"))
    token = str(get_db().create_share_token("c", "j", ["ops"], "alice", 1)["token"])
    tap_cursor = "p" * 22491
    calls: list[httpx.Request] = []
    tap = FastAPI()

    @tap.api_route("/data/raw/stream", methods=["GET", "POST"])
    async def raw(request: Request) -> Response:
        body = await request.body()
        calls.append(httpx.Request(request.method, str(request.url), content=body))
        resumed = request.method == "POST"
        if resumed:
            assert "cursor" not in request.query_params
            assert json.loads(body) == {"cursor": tap_cursor}
        page = 2 if resumed else 1
        messages = [
            {"type": "meta", "data": {}},
            {"type": "records", "data": {"returned": 1, "records": [{"collector": "new_io_usage", "page": page}]}},
            {"type": "done", "data": {"returned": 1, "complete": resumed, "truncated": not resumed, "stop_reason": "exhausted" if resumed else "limit", "cursor": "" if resumed else tap_cursor}},
        ]
        return Response("".join(json.dumps(item) + "\n" for item in messages), media_type="application/x-ndjson")

    try:
        with serve(tap) as tap_url, nginx_proxy(tmp_path, tap_url) as tap_proxy:
            @asynccontextmanager
            async def lifespan(app: FastAPI):
                async with stream_lifespan(tap_proxy) as client:
                    app.state.tap_stream = client
                    yield
            bff = FastAPI(lifespan=lifespan)
            bff.include_router(streaming.router, prefix="/api/v2")
            with serve(bff) as bff_url, nginx_proxy(tmp_path, bff_url) as proxy, httpx.Client(base_url=proxy, timeout=10) as client:
                path = f"/api/v2/share/{token}/stream"
                params = {"collector": "new_io_usage", "max_records": "1"}
                first = client.get(path, params=params)
                cursor = json.loads(first.text.splitlines()[-1])["data"]["cursor"]
                old = client.get(path, params={**params, "cursor": cursor})
                print(f"RED BFF cursor={len(cursor)} request_line={len(old.request.url.raw_path) + 13} status={old.status_code}")
                assert old.status_code == 414
                old_tap = client.get(tap_proxy + "/data/raw/stream", params={"cursor": tap_cursor})
                print(f"RED TAP cursor={len(tap_cursor)} request_line={len(old_tap.request.url.raw_path) + 13} status={old_tap.status_code}")
                assert old_tap.status_code == 414
                # When：相同查询改用 JSON 游标续传。
                resumed = client.post(path, params=params, json={"cursor": cursor})
                print(f"POST BFF request_line={len(resumed.request.url.raw_path) + 14} body={len(resumed.request.content)} status={resumed.status_code}")
                # Then：第二页且上游游标逐字节保持完整。
                assert resumed.status_code == 200, resumed.text
                messages = [json.loads(line) for line in resumed.iter_lines()]
                assert messages[1]["data"]["records"][0]["page"] == 2
                assert messages[-1]["data"]["complete"] is True
                assert calls[-1].method == "POST"
                print(f"POST TAP request_line={len(calls[-1].url.raw_path) + 14} body={len(calls[-1].content)} status=200")
                before = len(calls)
                for body, extra, status in [
                    ('{"cursor":"bad","cursor":' + json.dumps(cursor) + '}', {}, 400),
                    ('{"cursor":' + json.dumps(cursor) + ',"cursor":"bad"}', {}, 400),
                    ('{"cursor":"bad","curs\\u006fr":' + json.dumps(cursor) + '}', {}, 400),
                    (json.dumps({"cursor": cursor}) + '{}', {}, 400),
                    (json.dumps({"cursor": cursor}), {"cursor": ""}, 400),
                    (json.dumps({"cursor": cursor}), {"fields": "changed"}, 400),
                    ('{"cursor":', {}, 400),
                    ('{"cursor":null}', {}, 400),
                    ('{"cursor":""}', {}, 400),
                    ('{"cursor":"bad"}', {}, 400),
                    ('{"cursor":"bad","job":"other"}', {}, 400),
                    (" " * (128 * 1024 + 1), {}, 413),
                ]:
                    with client.stream("POST", path, params={**params, **extra}, content=body, headers={"Content-Type": "application/json"}) as response:
                        assert response.status_code == status
                assert len(calls) == before
                bff.state.tap_stream.cursors.ttl = -1
                expired = client.get(path, params=params)
                expired_cursor = json.loads(expired.text.splitlines()[-1])["data"]["cursor"]
                before = len(calls)
                assert client.post(path, params=params, json={"cursor": expired_cursor}).status_code == 400
                assert client.post("/api/v2/share/absent/stream", params=params, json={"cursor": cursor}).status_code == 404
                assert len(calls) == before
    finally:
        reset_db()


def test_codec_when_tap_cursor_reaches_64k_then_roundtrip_and_scope_remain() -> None:
    # Given：TAP 上限长度，两个 worker 共享密钥。
    writer = CursorCodec(b"k" * 32)
    reader = CursorCodec(b"k" * 32)
    cursor = "p" * 65536
    # When：签名后由另一个 worker 解封。
    sealed = writer.seal(cursor, "scope")
    # Then：不截断、不放宽权限。
    assert reader.open(sealed, "scope") == cursor
    with pytest.raises(CursorError):
        reader.open(sealed, "other")
