"""JobList 服务端查询逻辑：TTL 缓存 + 筛选 + 排序 + 分页 + 统计。

condor_restd / slurmrestd 均不支持服务端分页排序，故在此统一实现。
纯函数便于单测；缓存类进程内维护，key 按 (cluster, username, groups) 归一。
"""
from __future__ import annotations

import logging
import time
from collections.abc import Awaitable, Callable
from typing import Optional

import anyio

logger = logging.getLogger(__name__)

# 排序字段白名单（前端可选值须为其子集）
VALID_SORT_FIELDS = frozenset({
    "jobId",
    "jobSubmitTime",
    "jobStartTime",
    "jobStatus",
    "owner",
    "HepJob_RealGroup",
    "HepJob_JobType",
})
DEFAULT_SORT_BY = "jobSubmitTime"
DEFAULT_SORT_ORDER = "desc"


def _short_hostname_from_nodelist(node_list: str) -> str:
    """从 remotehost（如 'slot1@node01.example.com'）提取短主机名 'node01'。"""
    if not node_list:
        return ""
    part = node_list.split("@")[-1] if "@" in node_list else node_list
    return part.split(".")[0]


def filter_jobs(
    jobs: list[dict],
    status: Optional[str],
    service_node: Optional[str],
    user_group: Optional[str],
    *,
    job_id: Optional[str] = None,
    work_node: Optional[str] = None,
    submit_time_start: Optional[str] = None,
    submit_time_end: Optional[str] = None,
    start_time_start: Optional[str] = None,
    start_time_end: Optional[str] = None,
) -> list[dict]:
    """按多维度过滤作业。None/空串表示该维度不过滤。

    - status/user_group: 精确匹配
    - service_node: 短主机名精确匹配（下拉筛选）
    - job_id/work_node: 子串模糊匹配（work_node 大小写不敏感）
    - submit_time_*/start_time_*: 时间区间（含端点）。时间格式统一为
      "YYYY-MM-DD HH:MM:SS"，字典序即时间序，可直接字符串比较。
      对区间筛选，字段为空串的作业（如未开始作业无 start_time）一律排除。
    """
    result = jobs
    if status:
        result = [j for j in result if j.get("jobStatus") == status]
    if user_group:
        result = [j for j in result if j.get("HepJob_RealGroup") == user_group]
    if service_node:
        result = [
            j for j in result
            if _short_hostname_from_nodelist(str(j.get("JobNodeList") or "")) == service_node
        ]
    if job_id:
        result = [j for j in result if job_id in str(j.get("jobId") or "")]
    if work_node:
        needle = work_node.lower()
        result = [j for j in result if needle in str(j.get("JobNodeList") or "").lower()]
    result = _filter_time_range(result, "jobSubmitTime", submit_time_start, submit_time_end)
    result = _filter_time_range(result, "jobStartTime", start_time_start, start_time_end)
    return result


def _filter_time_range(
    jobs: list[dict],
    field: str,
    start: Optional[str],
    end: Optional[str],
) -> list[dict]:
    """按时间字段区间过滤（含端点）。空区间不过滤；字段空值在有区间时被排除。"""
    if not start and not end:
        return jobs
    filtered: list[dict] = []
    for j in jobs:
        value = str(j.get(field) or "")
        if not value:
            continue
        if start and value < start:
            continue
        if end and value > end:
            continue
        filtered.append(j)
    return filtered


def _jobid_sort_key(job: dict) -> tuple[int, int]:
    """jobId '4.0' → (4, 0) 数值元组，避免字符串序错乱。"""
    raw = str(job.get("jobId") or "")
    parts = raw.split(".")
    try:
        cluster = int(parts[0])
    except (ValueError, IndexError):
        cluster = 0
    try:
        proc = int(parts[1])
    except (ValueError, IndexError):
        proc = 0
    return (cluster, proc)


def sort_jobs(jobs: list[dict], sort_by: str, sort_order: str) -> list[dict]:
    """按字段排序。非法字段回退到默认（jobSubmitTime desc）。"""
    if sort_by not in VALID_SORT_FIELDS:
        sort_by = DEFAULT_SORT_BY
        sort_order = DEFAULT_SORT_ORDER
    reverse = sort_order != "asc"

    if sort_by == "jobId":
        return sorted(jobs, key=_jobid_sort_key, reverse=reverse)
    return sorted(jobs, key=lambda j: str(j.get(sort_by) or ""), reverse=reverse)


def paginate(jobs: list[dict], page: int, limit: int) -> list[dict]:
    """按 1-based page 与 limit 切片。越界返回空列表。"""
    if page < 1 or limit < 1:
        return []
    start = (page - 1) * limit
    end = start + limit
    return jobs[start:end]


def compute_stats(jobs: list[dict]) -> dict[str, int]:
    """统计各状态数量（基于筛选后、切片前的列表）。"""
    stats = {"total": len(jobs), "running": 0, "idle": 0,
             "holding": 0, "completed": 0, "other": 0}
    mapping = {
        "RUNNING": "running", "IDLE": "idle", "HOLDING": "holding",
        "COMPLETED": "completed", "OTHER": "other",
    }
    for j in jobs:
        key = mapping.get(str(j.get("jobStatus") or ""), "other")
        stats[key] += 1
    return stats


def build_cache_key(cluster_name: str, username: str, groups: Optional[list[str]]) -> str:
    """缓存 key：按用户组排序归一，保证顺序无关。"""
    group_part = ",".join(sorted(groups)) if groups else ""
    return f"{cluster_name}|{username}|{group_part}"


class JobQueryCache:
    """进程内 TTL 缓存：缓存汇聚后的全量作业列表。"""

    def __init__(self, ttl_seconds: int) -> None:
        self._ttl = ttl_seconds
        self._store: dict[str, dict] = {}

    def get(self, key: str) -> Optional[dict]:
        entry = self._store.get(key)
        if entry is None:
            return None
        if time.monotonic() - entry["ts"] >= self._ttl:
            # 过期，惰性删除
            self._store.pop(key, None)
            return None
        return {"jobs": entry["jobs"], "partial": entry["partial"]}

    def set(self, key: str, value: dict) -> None:
        self._store[key] = {
            "jobs": value.get("jobs", []),
            "partial": bool(value.get("partial", False)),
            "ts": time.monotonic(),
        }

    def invalidate(self, key: str) -> None:
        self._store.pop(key, None)


class _PendingLookup:
    """单飞槽位：一个未命中的 key 只允许一个 loader 执行，其余等待结果。"""

    __slots__ = ("event", "value", "error")

    def __init__(self) -> None:
        self.event = anyio.Event()
        self.value: bool | None = None
        self.error: BaseException | None = None


class VisibilityCache:
    """进程内「作业可见」正结果缓存 + 并发单飞（single-flight）。

    ``job_visible_to_user`` 的语义是「调度器中存在 **或** 有历史监控记录」。
    本地无记录时才需要询问调度器（RESTD），而该往返在一次详情请求中实测
    约 640 ms。本缓存只作用于「无本地记录」这一支路：

    - **正结果**（调度器报告存在）缓存 ``positive_ttl`` 秒；
    - **负结果**只缓存 ``negative_ttl`` 秒（默认 2s），避免刚提交、尚未被
      调度器索引到的作业被隐藏；
    - **单飞**：同一 key 的并发未命中合并为一次上游调用，突发流量不会惊群；
    - **容量上限**：进程内缓存有界，超限时按插入顺序淘汰最旧条目。

    最终一致性窗口：命中的正结果最多滞后 ``positive_ttl`` 秒；作业被删除后
    可见性最多多保留 ``positive_ttl`` 秒。该判定只回答「是否曾存在 / 是否有
    权查看」，不承担实时状态语义，因此短窗口的滞后是可接受的。
    """

    def __init__(
        self,
        positive_ttl_seconds: int,
        *,
        negative_ttl_seconds: float = 2.0,
        max_entries: int = 1024,
    ) -> None:
        self._positive_ttl = positive_ttl_seconds
        self._negative_ttl = negative_ttl_seconds
        self._max_entries = max_entries
        self._store: dict[str, tuple[bool, float]] = {}
        self._pending: dict[str, _PendingLookup] = {}

    def clear(self) -> None:
        """清空缓存与单飞槽位（测试用）。"""
        self._store.clear()
        self._pending.clear()

    def _get(self, key: str, now: float) -> Optional[bool]:
        entry = self._store.get(key)
        if entry is None:
            return None
        value, expires_at = entry
        if now >= expires_at:
            self._store.pop(key, None)
            return None
        return value

    def _set(self, key: str, value: bool, now: float) -> None:
        ttl = self._positive_ttl if value else self._negative_ttl
        if ttl <= 0:
            return
        if key not in self._store and len(self._store) >= self._max_entries:
            # 有界：按插入顺序淘汰最旧条目（dict 保序，惰性即可）
            self._store.pop(next(iter(self._store)))
        self._store[key] = (value, now + ttl)

    async def lookup(self, key: str, loader: Callable[[], Awaitable[bool]]) -> bool:
        """返回 key 的可见性；未命中时用 loader 拉取并按结果 TTL 缓存。"""
        now = time.monotonic()
        cached = self._get(key, now)
        if cached is not None:
            return cached
        pending = self._pending.get(key)
        if pending is None:
            pending = _PendingLookup()
            self._pending[key] = pending
            try:
                value = bool(await loader())
                self._set(key, value, time.monotonic())
                pending.value = value
                return value
            except BaseException as exc:  # 保留异常类型向等待者原样重抛
                pending.error = exc
                raise
            finally:
                self._pending.pop(key, None)
                pending.event.set()
        # 已有同 key 的加载在飞：等待它，避免重复打上游
        await pending.event.wait()
        if pending.error is not None:
            raise pending.error
        return bool(pending.value)
