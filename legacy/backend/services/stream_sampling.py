"""固定时间桶保留极值；统计来自全部输入而非展示点。"""

from dataclasses import dataclass

from pydantic import JsonValue


@dataclass(frozen=True, slots=True)
class Point:
    instant: float
    timestamp: str
    value: float | int


class ScalarSampler:
    def __init__(self, budget: int, window: tuple[float, float]) -> None:
        self.budget = budget
        self.window = window
        self.buckets: dict[int, tuple[Point, Point]] = {}
        self.count = 0
        self.total: float | int = 0
        self.minimum: float | int | None = None
        self.maximum: float | int | None = None

    def add(self, instant: float, timestamp: str, value: float) -> None:
        point = Point(instant, timestamp, value)
        bucket_count = max(1, self.budget // 2)
        start, end = self.window
        bucket = min(
            bucket_count - 1,
            max(0, int((instant - start) / max(end - start, 1) * bucket_count)),
        )
        low, high = self.buckets.get(bucket, (point, point))
        self.buckets[bucket] = (
            min(low, point, key=lambda p: p.value),
            max(high, point, key=lambda p: p.value),
        )
        self.count += 1
        self.total += value
        self.minimum = value if self.minimum is None else min(self.minimum, value)
        self.maximum = value if self.maximum is None else max(self.maximum, value)

    def payload(self) -> dict[str, JsonValue]:
        points = sorted(
            {point for pair in self.buckets.values() for point in pair},
            key=lambda point: point.instant,
        )
        if self.budget == 1:
            points = sorted(points, key=lambda point: point.value, reverse=True)[:1]
        return {
            "timestamp": [point.timestamp for point in points],
            "value": [point.value for point in points],
            "stats": {
                "count": self.count,
                "sum": self.total,
                "min": self.minimum,
                "max": self.maximum,
                "mean": self.total / self.count if self.count else None,
            },
        }
