"""免认证数据中转的核心逻辑：TAP 按页聚合 + 进程内 TTL/LRU 缓存。

设计约束（来自计划）：
- 页数上限 20、整体 wall-clock 预算 90s，任一达到即返回已聚合数据并标记 truncated。
- 缓存仅用于「不带时间范围」的全量查询：TTL 60s、容量 16、单条 >32MB 不缓存、失败不缓存。
- 缓存 key 为 token；调用方必须先校验 token 有效性再查缓存，保证撤销即时生效。
"""
from __future__ import annotations

import json
import logging
import threading
import time
from typing import Any, Optional

from ..clusters import resolver as cluster_resolver
from ..tap.router import tap_query_raw_by_cluster

logger = logging.getLogger(__name__)

PAGE_SIZE = 10000
PAGE_CAP = 20
WALL_CLOCK_BUDGET_SECONDS = 90.0
CACHE_TTL_SECONDS = 60.0
CACHE_CAPACITY = 16
CACHE_MAX_ENTRY_BYTES = 32 * 1024 * 1024


class TTLCache:
    """进程内线程安全 TTL + LRU 缓存（stdlib 实现，无外部依赖）。"""

    def __init__(self, ttl_seconds: float, capacity: int, max_entry_bytes: int) -> None:
        self._ttl = ttl_seconds
        self._capacity = capacity
        self._max_entry_bytes = max_entry_bytes
        self._lock = threading.Lock()
        self._store: dict[str, tuple[float, Any]] = {}

    def get(self, key: str) -> Optional[Any]:
        """命中且未过期则返回值并刷新 LRU 次序，否则返回 None。"""
        now = time.monotonic()
        with self._lock:
            entry = self._store.get(key)
            if entry is None:
                return None
            stored_at, value = entry
            if now - stored_at > self._ttl:
                self._store.pop(key, None)
                return None
            # LRU：命中后移到末尾（重新插入维持插入序）
            self._store.pop(key, None)
            self._store[key] = (stored_at, value)
            return value

    def set(self, key: str, value: Any) -> None:
        """写入缓存；超过单条大小上限则跳过，超过容量则淘汰最旧条目。"""
        try:
            size = len(json.dumps(value))
        except (TypeError, ValueError):
            logger.warning("relay cache set skipped: value not JSON serializable")
            return
        if size > self._max_entry_bytes:
            logger.info("relay cache set skipped: entry_bytes=%s over limit", size)
            return
        with self._lock:
            self._store.pop(key, None)
            self._store[key] = (time.monotonic(), value)
            while len(self._store) > self._capacity:
                oldest_key = next(iter(self._store))
                self._store.pop(oldest_key, None)

    def clear(self) -> None:
        with self._lock:
            self._store.clear()


_relay_cache = TTLCache(CACHE_TTL_SECONDS, CACHE_CAPACITY, CACHE_MAX_ENTRY_BYTES)


def get_relay_cache() -> TTLCache:
    """获取进程内缓存单例（测试可 clear() 隔离）。"""
    return _relay_cache


def _records_of(response: dict[str, Any]) -> list[Any]:
    data = response.get("data")
    if not isinstance(data, dict):
        return []
    records = data.get("records")
    return records if isinstance(records, list) else []


def _pagination_of(response: dict[str, Any]) -> dict[str, Any]:
    data = response.get("data")
    if not isinstance(data, dict):
        return {}
    pagination = data.get("pagination")
    return pagination if isinstance(pagination, dict) else {}


def aggregate_job_data(
    cluster_name: str,
    job_id: str,
    user_groups: list[str],
    from_time: Optional[str] = None,
    to_time: Optional[str] = None,
) -> dict[str, Any]:
    """按页聚合 TAP /data/raw 原始数据。

    不带 from/to 时使用 full_range 全量聚合；带 from/to 时查询该时间范围。
    返回 {"records": [...], "pagination": {...}}，达到页数/预算上限时 truncated=True。
    """
    config = cluster_resolver.get_cluster_config(cluster_name)
    has_range = bool(from_time and to_time)
    full_range = not has_range

    records: list[Any] = []
    pages_fetched = 0
    total = 0
    has_more = False
    truncated = False
    cursor: Optional[str] = None
    started_at = time.monotonic()

    while pages_fetched < PAGE_CAP:
        if time.monotonic() - started_at > WALL_CLOCK_BUDGET_SECONDS:
            logger.warning(
                "relay aggregation budget exceeded: cluster=%s job=%s pages=%s",
                cluster_name,
                job_id,
                pages_fetched,
            )
            truncated = True
            break

        query_params: dict[str, Any] = {
            "config": config,
            "cluster_name": cluster_name,
            "job": job_id,
            "size": PAGE_SIZE,
            "full_range": full_range,
            "user_groups": user_groups,
        }
        if from_time is not None:
            query_params["from_time"] = from_time
        if to_time is not None:
            query_params["to_time"] = to_time
        if cursor is not None:
            query_params["cursor"] = cursor

        response = tap_query_raw_by_cluster(**query_params)
        if response.get("code") != 0:
            raise RuntimeError(str(response.get("message") or "TAP query failed"))

        records.extend(_records_of(response))
        pages_fetched += 1

        pagination = _pagination_of(response)
        page_total = pagination.get("total")
        if isinstance(page_total, int) and page_total > total:
            total = page_total
        has_more = bool(pagination.get("has_more"))
        next_cursor = pagination.get("next_cursor")
        cursor = str(next_cursor) if next_cursor else None
        if has_more and not cursor:
            truncated = True
            break
        if not has_more:
            break
    else:
        # 页数上限用尽仍有更多数据 → 标记截断（绝不静默丢弃）
        if has_more:
            truncated = True

    if truncated:
        has_more = True

    return {
        "records": records,
        "pagination": {
            "total": total or len(records),
            "has_more": has_more,
            "truncated": truncated,
            "pages_fetched": pages_fetched,
        },
    }
