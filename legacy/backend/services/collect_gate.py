from collections.abc import Iterator
from contextlib import contextmanager
from threading import Lock

from ..tap.stream_budget import AdmissionError
from ..tap.stream_config import StreamSettings


class CollectGate:
    def __init__(self) -> None:
        self.lock = Lock()
        self.active: set[tuple[str, str]] = set()

    @contextmanager
    def enter(self, cluster: str, job: str) -> Iterator[None]:
        key = (cluster, job)
        with self.lock:
            if key in self.active or len(self.active) >= StreamSettings().collect_limit:
                raise AdmissionError()
            self.active.add(key)
        try:
            yield
        finally:
            with self.lock:
                self.active.remove(key)


collect_gate = CollectGate()
