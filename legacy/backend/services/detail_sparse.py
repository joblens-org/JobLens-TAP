"""详情专用稀疏桶：按叶子实际时间择新，脏对象按自身观测轴输出。

收编说明（detail-pipeline-performance todo #7）：分桶表示（epoch 对齐）已不再
经此模块，嵌套明细由 ``detail_buckets.ChartBucketAccumulator`` 的桶内 last-wins
快照承载；但 **raw 表示**（宽文档图锁定 raw）仍以本树的稀疏补丁增量输出嵌套
明细，故保留。其窗口相对网格来自 ``detail_downsample`` 的存活部件
（``bucket_index`` / ``bucket_timestamps`` / ``leaf_kind``）。"""
from collections.abc import Iterator
from dataclasses import dataclass, field
from datetime import datetime, timezone
from typing import final

from pydantic import JsonValue

from .detail_downsample import bucket_index, bucket_timestamps, leaf_kind
from .detail_frames import StateBudget

type Path = tuple[str, ...]


def sparse_path(path: Path) -> bool:
    return "processes" in path or "fileIO" in path


def estimate_leaf_bytes(value: JsonValue) -> int:
    """叶值字节的近似计量，替代逐叶 ``json.dumps``（贴近最短表示，仅用于预算）。"""
    if isinstance(value, str):
        return len(value.encode()) + 3
    if value is None:
        return 4
    if isinstance(value, bool):
        return 5
    if isinstance(value, int):
        return len(str(value))
    if isinstance(value, float):
        return len(repr(value))
    if isinstance(value, list):
        total = 2
        for item in value:
            kind = type(item)
            if kind is float:
                total += len(repr(item)) + 1
            elif kind is int:
                total += len(str(item)) + 1
            elif item is None:
                total += 5
            else:
                total += estimate_leaf_bytes(item) + 1
        return total
    if isinstance(value, dict):
        return 2 + sum(
            len(key.encode()) + 3 + estimate_leaf_bytes(item) + 1 for key, item in value.items()
        )
    return 96


@dataclass(frozen=True, slots=True)
class Cell:
    epoch: float
    value: JsonValue
    size: int
    index: int = -1


@dataclass(slots=True)
class Leaf:
    """累加器叶子需要原地更新已观察桶及其脏索引。"""
    histogram: bool
    cells: list[Cell] = field(default_factory=list)
    dirty: list[int] | None = None
    dense_reserve: int = 0

    def get(self, index: int) -> Cell | None:
        cells = self.cells
        lo, hi = 0, len(cells)
        while lo < hi:
            mid = (lo + hi) // 2
            if cells[mid].index > index:
                lo = mid + 1
            elif cells[mid].index < index:
                hi = mid
            else:
                return cells[mid]
        return None

    def put(self, cell: Cell) -> None:
        cells = self.cells
        lo, hi = 0, len(cells)
        while lo < hi:
            mid = (lo + hi) // 2
            if cells[mid].index > cell.index:
                lo = mid + 1
            elif cells[mid].index < cell.index:
                hi = mid
            else:
                cells[mid] = cell
                return
        cells.insert(lo, cell)


def assign(root: dict[str, JsonValue], path: Path, value: JsonValue) -> None:
    node = root
    for name in path[:-1]:
        child = node.get(name)
        if not isinstance(child, dict):
            child = {}
            node[name] = child
        node = child
    node[path[-1]] = value


@final
class SparseDetailTree:
    """仅根汇总补齐网格；动态对象只存真实叶子桶，预算在插入之前检查。"""

    def __init__(self, window: tuple[float, float], count: int, budget: StateBudget) -> None:
        self.start, self.end = window
        self.count = count
        self.timestamps = bucket_timestamps(*window, count)
        self.budget = budget
        self.leaves: dict[Path, Leaf] = {}
        self.statics: dict[Path, Cell] = {}
        self.dirty_statics: set[Path] = set()
        self.paths: set[str] = set()
        self.dirty_paths: set[str] = set()
        self.streaming = False
        self.watermark = count

    def advance(self, index: int) -> None:
        if not self.streaming or index >= self.watermark:
            return
        self.watermark = index
        expired: list[Path] = []
        for path, leaf in self.leaves.items():
            if not sparse_path(path):
                continue
            dirty = leaf.dirty or []
            retained: list[Cell] = []
            removed: list[Cell] = []
            for cell in leaf.cells:
                if cell.index <= index or cell.index in dirty:
                    retained.append(cell)
                else:
                    removed.append(cell)
            if not removed:
                continue
            self.budget.reserve(0, -len(removed), -sum(cell.size for cell in removed))
            leaf.cells = retained
            if not retained:
                expired.append(path)
        for path in expired:
            del self.leaves[path]
            self.budget.reserve(-1, 0, -(sum(len(part.encode()) for part in path) + 192))

    def add(self, epoch: float, node: dict[str, JsonValue]) -> None:
        index = bucket_index(epoch, self.start, self.end, self.count)
        self.advance(index)
        for path, value in self._walk(node):
            name = next(reversed(path))
            size = estimate_leaf_bytes(value) + 96
            if name == "paths" and isinstance(value, list):
                for item in value:
                    if isinstance(item, str) and item not in self.paths:
                        self.budget.reserve(1, 0, len(item.encode()) + 96)
                        self.paths.add(item)
                        self.dirty_paths.add(item)
                continue
            temporal = isinstance(value, list) and leaf_kind(name, value) != "static"
            if temporal and isinstance(value, list):
                leaf = self.leaves.get(path)
                if leaf is None:
                    dense_bytes = 0 if sparse_path(path) else self.count * 16
                    self.budget.reserve(1, 0, sum(len(part.encode()) for part in path) + 192 + dense_bytes)
                    leaf = Leaf(histogram=leaf_kind(name, value) == "histogram")
                    self.leaves[path] = leaf
                previous = leaf.get(index)
                if previous is not None and epoch < previous.epoch:
                    continue
                if not sparse_path(path) and leaf.histogram:
                    expanded = size * self.count
                    if expanded > leaf.dense_reserve:
                        self.budget.reserve(0, 0, expanded - leaf.dense_reserve)
                        leaf.dense_reserve = expanded
                actual: JsonValue = value[0] if len(value) == 1 else value
                self.budget.reserve(0, int(previous is None), size - (previous.size if previous else 0))
                leaf.put(Cell(epoch, actual, size, index))
                if previous is None or previous.value != actual:
                    if leaf.dirty is None:
                        leaf.dirty = []
                    if index not in leaf.dirty:
                        leaf.dirty.append(index)
            else:
                previous = self.statics.get(path)
                if previous is not None and epoch < previous.epoch:
                    continue
                self.budget.reserve(int(previous is None), 0, size - (previous.size if previous else 0))
                self.statics[path] = Cell(epoch, value, size)
                if previous is None or previous.value != value:
                    self.dirty_statics.add(path)

    def _walk(self, node: dict[str, JsonValue], path: Path = ()) -> Iterator[tuple[Path, JsonValue]]:
        for name, value in node.items():
            if name == "timestamp":
                continue
            if isinstance(value, dict):
                yield from self._walk(value, (*path, name))
            else:
                yield (*path, name), value

    def _rows(self, leaf: Leaf, indices: list[int]) -> list[JsonValue]:
        if not leaf.histogram:
            return [cell.value if (cell := leaf.get(index)) else None for index in indices]
        first = leaf.cells[0].value
        last: JsonValue = [0.0 for _ in first] if isinstance(first, list) else []
        rows: list[JsonValue] = []
        for index in indices:
            cell = leaf.get(index)
            if cell is not None:
                last = cell.value
            rows.append(last)
        return rows

    def patches(self, *, snapshot: bool = False, final: bool = False) -> Iterator[dict[str, JsonValue]]:
        root: dict[str, JsonValue] = {"timestamp": list(self.timestamps)}
        groups: dict[Path, list[tuple[Path, Leaf]]] = {}
        for path, leaf in self.leaves.items():
            if not sparse_path(path):
                if leaf.histogram and not (snapshot or final):
                    continue
                if snapshot or leaf.dirty or (final and leaf.histogram):
                    assign(root, path, self._rows(leaf, list(range(self.count))))
                    assign(root, (*path[:-1], "timestamp"), list(self.timestamps))
                if not snapshot:
                    leaf.dirty = None
            elif snapshot or leaf.dirty:
                groups.setdefault(path[:-1], []).append((path, leaf))
        if len(root) > 1:
            yield root
        for parent, leaves in groups.items():
            # 按相同脏索引分组，缺字段不能被伪造的 null 覆盖。
            axes: dict[tuple[int, ...], list[tuple[Path, Leaf]]] = {}
            for path, leaf in leaves:
                indices = tuple(sorted((cell.index for cell in leaf.cells) if snapshot else (leaf.dirty or [])))
                axes.setdefault(indices, []).append((path, leaf))
            for indices, members in axes.items():
                axis: list[JsonValue] = [self.timestamps[index] for index in indices]
                patch: dict[str, JsonValue] = {"timestamp": []}
                assign(patch, (*parent, "timestamp"), axis)
                for path, leaf in members:
                    assign(patch, path, [cell.value for index in indices if (cell := leaf.get(index)) is not None])
                    if not snapshot:
                        leaf.dirty = None
                yield patch
        static_paths = self.statics.keys() if snapshot else self.dirty_statics
        for path in sorted(static_paths):
            cell = self.statics[path]
            metadata_axis: list[JsonValue] = (
                [datetime.fromtimestamp(cell.epoch, timezone.utc).isoformat()]
                if sparse_path(path) or "fileMeta" in path else list(self.timestamps)
            )
            patch = {"timestamp": []}
            assign(patch, (*path[:-1], "timestamp"), metadata_axis)
            assign(patch, path, cell.value)
            yield patch
        paths = self.paths if snapshot else self.dirty_paths
        if paths:
            path_values: list[JsonValue] = list(sorted(paths))
            yield {"timestamp": [], "value": {"paths": path_values}}
        if not snapshot:
            self.dirty_statics.clear()
            self.dirty_paths.clear()

    def build(self) -> dict[str, JsonValue]:
        root: dict[str, JsonValue] = {"timestamp": list(self.timestamps)}
        for patch in self.patches(snapshot=True):
            self._merge(root, {key: value for key, value in patch.items() if key != "timestamp"})
        return root

    def _merge(self, target: dict[str, JsonValue], source: dict[str, JsonValue]) -> None:
        for key, value in source.items():
            previous = target.get(key)
            if isinstance(value, dict) and isinstance(previous, dict):
                self._merge(previous, value)
            else:
                target[key] = value
