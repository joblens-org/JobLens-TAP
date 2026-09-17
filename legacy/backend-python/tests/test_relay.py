"""免认证数据中转端点 GET /api/v2/share/{token} 的测试。

覆盖：多页聚合、页数截断、缓存命中、撤销即时生效、404/410/400/502 错误语义、
日志不含 token、以及聚合期间 ready 探针不被阻塞。
"""
from __future__ import annotations

import inspect
import logging
import os
import sys
import threading
import time
from typing import Any, List, Optional

import pytest
from fastapi.testclient import TestClient

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.api.relay import get_shared_job_data
from backend.app.main import app
from backend.db.engine import get_db, reset_db
from backend.share import relay as relay_module


@pytest.fixture(autouse=True)
def _isolated(tmp_path, monkeypatch):
    monkeypatch.setenv("SQLITE_DB_PATH", str(tmp_path / "relay_test.db"))
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "dev")
    monkeypatch.setenv("JOBLENS_PUBLIC_BASE_URL", "https://public.example")
    reset_db()
    relay_module.get_relay_cache().clear()
    yield
    relay_module.get_relay_cache().clear()
    reset_db()


def _make_token(cluster: str = "cluster-a", job: str = "123.0", groups: Optional[List[str]] = None) -> str:
    row = get_db().create_share_token(cluster, job, groups or ["ops"], "alice", 168)
    return str(row["token"])


def _install_fake_tap(monkeypatch, page_records: list[list[dict[str, object]]]) -> list[dict[str, object]]:
    """安装 TAP 替身：按调用次序返回 page_records 的各页；返回调用记录列表。"""
    calls: list[dict[str, object]] = []
    total = sum(len(page) for page in page_records)

    def fake(
        config=None,
        cluster_name=None,
        job=None,
        from_time=None,
        to_time=None,
        collector=None,
        fields=None,
        size=10000,
        full_range=False,
        cursor=None,
        flatten=True,
        user_groups=None,
    ):
        calls.append(
            {
                "cursor": cursor,
                "full_range": full_range,
                "from": from_time,
                "to": to_time,
                "size": size,
                "user_groups": user_groups,
            }
        )
        idx = len(calls) - 1
        records = page_records[idx] if idx < len(page_records) else []
        has_more = idx < len(page_records) - 1
        return {
            "code": 0,
            "message": "success",
            "data": {
                "records": records,
                "pagination": {
                    "has_more": has_more,
                    "next_cursor": f"cur{idx + 1}" if has_more else None,
                    "total": total,
                },
            },
        }

    monkeypatch.setattr(relay_module, "tap_query_raw_by_cluster", fake)
    monkeypatch.setattr(relay_module.cluster_resolver, "get_cluster_config", lambda name: object())
    return calls


def _app_log_messages(caplog) -> list[str]:
    """仅取应用自身 logger 的日志（排除 httpx 测试客户端自身的请求日志）。"""
    return [
        record.getMessage()
        for record in caplog.records
        if record.name.startswith(("joblens", "backend"))
    ]


def test_relay_endpoint_is_sync_def():
    """端点必须是普通 def，FastAPI 才会放入线程池、不阻塞事件循环。"""
    assert not inspect.iscoroutinefunction(get_shared_job_data)


def test_aggregates_all_pages_in_order(monkeypatch):
    token = _make_token()
    calls = _install_fake_tap(monkeypatch, [[{"i": 1}, {"i": 2}], [{"i": 3}], [{"i": 4}, {"i": 5}]])

    response = TestClient(app).get(f"/api/v2/share/{token}")

    assert response.status_code == 200
    body = response.json()
    assert [item["i"] for item in body["data"]["records"]] == [1, 2, 3, 4, 5]
    assert body["data"]["pagination"] == {
        "total": 5,
        "has_more": False,
        "truncated": False,
        "pages_fetched": 3,
    }
    assert body["job"] == {"cluster_name": "cluster-a", "job_id": "123.0"}
    assert body["introduction_url"] == "https://public.example/api/v2/docs/data-intro"
    assert len(calls) == 3
    assert calls[0]["full_range"] is True
    assert calls[0]["cursor"] is None
    assert calls[1]["cursor"] == "cur1"
    assert calls[0]["user_groups"] == ["ops"]


def test_truncates_at_page_cap(monkeypatch):
    token = _make_token()
    calls = _install_fake_tap(monkeypatch, [[{"i": i}] for i in range(25)])

    response = TestClient(app).get(f"/api/v2/share/{token}")

    assert response.status_code == 200
    pagination = response.json()["data"]["pagination"]
    assert pagination["pages_fetched"] == 20
    assert pagination["truncated"] is True
    assert pagination["has_more"] is True
    assert len(calls) == 20
    assert len(response.json()["data"]["records"]) == 20


def test_time_range_query_passes_from_to(monkeypatch):
    token = _make_token()
    calls = _install_fake_tap(monkeypatch, [[{"i": 1}]])

    response = TestClient(app).get(
        f"/api/v2/share/{token}?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z"
    )

    assert response.status_code == 200
    assert calls[0]["full_range"] is False
    assert calls[0]["from"] == "2026-01-01T00:00:00Z"
    assert calls[0]["to"] == "2026-01-02T00:00:00Z"


def test_from_without_to_returns_400(monkeypatch):
    token = _make_token()
    _install_fake_tap(monkeypatch, [[{"i": 1}]])

    response = TestClient(app).get(f"/api/v2/share/{token}?from=2026-01-01T00:00:00Z")

    assert response.status_code == 400
    assert response.json() == {"error": "from and to must be provided together"}


def test_unknown_token_returns_404():
    response = TestClient(app).get("/api/v2/share/does-not-exist")
    assert response.status_code == 404
    assert response.json() == {"error": "share token not found"}


def test_expired_token_returns_410():
    token = _make_token()
    with get_db()._get_connection() as conn:
        conn.execute(
            "UPDATE share_tokens SET expires_at = ? WHERE token = ?",
            ("2000-01-01T00:00:00+00:00", token),
        )
        conn.commit()

    response = TestClient(app).get(f"/api/v2/share/{token}")
    assert response.status_code == 410
    assert response.json() == {"error": "share token expired or revoked"}


def test_revoked_token_returns_410():
    token = _make_token()
    with get_db()._get_connection() as conn:
        conn.execute("UPDATE share_tokens SET revoked = 1 WHERE token = ?", (token,))
        conn.commit()

    response = TestClient(app).get(f"/api/v2/share/{token}")
    assert response.status_code == 410


def test_tap_failure_returns_502_without_token(monkeypatch, caplog):
    token = _make_token()

    def boom(**kwargs):
        raise RuntimeError("TAP unavailable")

    monkeypatch.setattr(relay_module, "tap_query_raw_by_cluster", boom)
    monkeypatch.setattr(relay_module.cluster_resolver, "get_cluster_config", lambda name: object())

    with caplog.at_level(logging.DEBUG):
        response = TestClient(app).get(f"/api/v2/share/{token}")

    assert response.status_code == 502
    assert "share token" not in response.text
    assert token not in response.text
    assert all(token not in message for message in _app_log_messages(caplog))


def test_second_request_served_from_cache(monkeypatch):
    token = _make_token()
    calls = _install_fake_tap(monkeypatch, [[{"i": 1}], [{"i": 2}]])
    client = TestClient(app)

    first = client.get(f"/api/v2/share/{token}")
    second = client.get(f"/api/v2/share/{token}")

    assert first.status_code == 200
    assert second.status_code == 200
    assert len(calls) == 2  # 两次分页仅发生在第一次请求
    assert first.json()["data"]["records"] == second.json()["data"]["records"]


def test_revocation_takes_effect_after_cache_hit(monkeypatch):
    token = _make_token()
    _install_fake_tap(monkeypatch, [[{"i": 1}]])
    client = TestClient(app)

    assert client.get(f"/api/v2/share/{token}").status_code == 200
    with get_db()._get_connection() as conn:
        conn.execute("UPDATE share_tokens SET revoked = 1 WHERE token = ?", (token,))
        conn.commit()
    assert client.get(f"/api/v2/share/{token}").status_code == 410


def test_logs_redact_token_and_never_contain_it(monkeypatch, caplog):
    token = _make_token()
    _install_fake_tap(monkeypatch, [[{"i": 1}]])

    with caplog.at_level(logging.DEBUG):
        response = TestClient(app).get(f"/api/v2/share/{token}")

    assert response.status_code == 200
    messages = _app_log_messages(caplog)
    assert all(token not in message for message in messages)
    assert any("/api/v2/share/***" in message for message in messages)


def test_ready_probe_not_blocked_during_slow_aggregation(monkeypatch):
    token = _make_token()
    started = threading.Event()
    release = threading.Event()

    def slow(**kwargs):
        started.set()
        release.wait(timeout=5)
        return {
            "code": 0,
            "message": "success",
            "data": {
                "records": [{"i": 1}],
                "pagination": {"has_more": False, "next_cursor": None, "total": 1},
            },
        }

    monkeypatch.setattr(relay_module, "tap_query_raw_by_cluster", slow)
    monkeypatch.setattr(relay_module.cluster_resolver, "get_cluster_config", lambda name: object())

    client = TestClient(app)
    result: dict[str, Any] = {}

    def call_relay() -> None:
        result["relay"] = client.get(f"/api/v2/share/{token}")

    worker = threading.Thread(target=call_relay)
    worker.start()
    assert started.wait(timeout=5)

    # 慢聚合进行中，ready 探针必须仍返回 200
    ready = client.get("/api/v2/joblens/ready")
    assert ready.status_code == 200

    release.set()
    worker.join(timeout=5)
    assert result["relay"].status_code == 200


def test_empty_records_returns_200_with_empty_list(monkeypatch):
    token = _make_token()
    _install_fake_tap(monkeypatch, [[]])

    response = TestClient(app).get(f"/api/v2/share/{token}")

    assert response.status_code == 200
    body = response.json()
    assert body["data"]["records"] == []
    assert body["data"]["pagination"]["truncated"] is False
    assert body["data"]["pagination"]["has_more"] is False


def test_failure_response_is_not_cached(monkeypatch):
    token = _make_token()
    calls = {"n": 0}

    def flaky(**kwargs):
        calls["n"] += 1
        if calls["n"] == 1:
            raise RuntimeError("transient boom")
        return {
            "code": 0,
            "message": "success",
            "data": {
                "records": [{"i": 1}],
                "pagination": {"has_more": False, "next_cursor": None, "total": 1},
            },
        }

    monkeypatch.setattr(relay_module, "tap_query_raw_by_cluster", flaky)
    monkeypatch.setattr(relay_module.cluster_resolver, "get_cluster_config", lambda name: object())
    client = TestClient(app)

    assert client.get(f"/api/v2/share/{token}").status_code == 502
    retry = client.get(f"/api/v2/share/{token}")
    assert retry.status_code == 200
    assert calls["n"] == 2  # 失败未被缓存，第二次重新查询


def test_ttl_cache_expires_entries():
    cache = relay_module.TTLCache(ttl_seconds=0.05, capacity=4, max_entry_bytes=1000)
    cache.set("k", {"v": 1})
    assert cache.get("k") == {"v": 1}
    time.sleep(0.08)
    assert cache.get("k") is None


def test_ttl_cache_evicts_least_recently_used_beyond_capacity():
    cache = relay_module.TTLCache(ttl_seconds=60, capacity=2, max_entry_bytes=1000)
    cache.set("a", 1)
    cache.set("b", 2)
    assert cache.get("a") == 1  # 触碰 a，使 b 成为最旧
    cache.set("c", 3)
    assert cache.get("b") is None
    assert cache.get("a") == 1
    assert cache.get("c") == 3


def test_ttl_cache_skips_oversize_entries():
    cache = relay_module.TTLCache(ttl_seconds=60, capacity=4, max_entry_bytes=10)
    cache.set("big", {"payload": "x" * 100})
    assert cache.get("big") is None


def test_relay_legacy_json_key_sets_pinned_additive_only(monkeypatch):
    """遗留 JSON 车道（guide 标注"仅为旧客户端兼容"）的对外键集相对 v1 只允许 additive。

    钉死来源：v2 协议动工前 main（git a8352e8）的 relay 响应形状；
    v2 详情协议演进不得波及本车道（detail-pipeline-performance todo #8）。
    """
    from backend.tests.test_share_api import assert_contract_keys_additive_only

    token = _make_token()
    _install_fake_tap(monkeypatch, [[{"i": 1}]])

    body = TestClient(app).get(f"/api/v2/share/{token}").json()

    assert_contract_keys_additive_only(
        frozenset({"job", "introduction_url", "generated_at", "data"}),
        set(body),
        where="relay 顶层",
    )
    assert_contract_keys_additive_only(
        frozenset({"records", "pagination"}),
        set(body["data"]),
        where="relay data",
    )
    assert_contract_keys_additive_only(
        frozenset({"total", "has_more", "truncated", "pages_fetched"}),
        set(body["data"]["pagination"]),
        where="relay data.pagination",
    )
    assert body["job"] == {"cluster_name": "cluster-a", "job_id": "123.0"}
    assert body["introduction_url"] == "https://public.example/api/v2/docs/data-intro"
    assert isinstance(body["generated_at"], str)
    assert isinstance(body["data"]["records"], list)
    pagination = body["data"]["pagination"]
    assert isinstance(pagination["truncated"], bool)
    assert isinstance(pagination["has_more"], bool)
    assert isinstance(pagination["total"], int) and isinstance(pagination["pages_fetched"], int)
