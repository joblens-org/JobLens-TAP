"""单进程准入计数；无等待队列，批量读取不能占满交互容量。"""
from collections import Counter, OrderedDict
from collections.abc import Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from time import monotonic
from typing import Literal


@dataclass(frozen=True, slots=True)
class QueryIdentity:
    subject: str
    cluster: str
    lane: Literal["agent", "detail"]


class AdmissionError(Exception):
    pass


class Admission:
    def __init__(self, *, total: int = 12, agent: int = 8, subject: int = 2, cluster: int = 10) -> None:
        self.limits = (total, agent, subject, cluster)
        self.active = 0
        self.agents = 0
        self.subjects: Counter[str] = Counter()
        self.clusters: Counter[str] = Counter()

    @contextmanager
    def enter(self, identity: QueryIdentity) -> Iterator[None]:
        total, agent, subject, cluster = self.limits
        bulk = identity.lane == "agent"
        if (self.active >= total or (bulk and self.agents >= agent)
                or self.subjects[identity.subject] >= subject - int(bulk)
                or any(self.clusters[name] >= cluster - int(bulk) for name in identity.cluster.split(","))):
            raise AdmissionError()
        self.active += 1
        self.agents += int(bulk)
        self.subjects[identity.subject] += 1
        for name in identity.cluster.split(","):
            self.clusters[name] += 1
        try:
            yield
        finally:
            self.active -= 1
            self.agents -= int(bulk)
            self.subjects[identity.subject] -= 1
            for name in identity.cluster.split(","):
                self.clusters[name] -= 1
                if not self.clusters[name]:
                    del self.clusters[name]
            if not self.subjects[identity.subject]:
                del self.subjects[identity.subject]


class CompletedCache:
    def __init__(self, *, max_bytes: int = 8 * 1024 * 1024, entries: int = 32, ttl: float = 30) -> None:
        self.max_bytes, self.entries, self.ttl = max_bytes, entries, ttl
        self.bytes = 0
        self.items: OrderedDict[str, tuple[float, tuple[bytes, ...]]] = OrderedDict()

    def get(self, key: str) -> tuple[bytes, ...] | None:
        for old_key, (expiry, chunks) in tuple(self.items.items()):
            if expiry <= monotonic():
                del self.items[old_key]
                self.bytes -= sum(map(len, chunks))
        item = self.items.get(key)
        if item is None:
            return None
        self.items.move_to_end(key)
        return item[1]

    def put(self, key: str, chunks: tuple[bytes, ...]) -> None:
        size = sum(map(len, chunks))
        if size > min(self.max_bytes, 512 * 1024):
            return
        previous = self.items.pop(key, None)
        if previous:
            self.bytes -= sum(map(len, previous[1]))
        while self.items and (self.bytes + size > self.max_bytes or len(self.items) >= self.entries):
            _, (_, removed) = self.items.popitem(last=False)
            self.bytes -= sum(map(len, removed))
        self.items[key] = (monotonic() + self.ttl, chunks)
        self.bytes += size
