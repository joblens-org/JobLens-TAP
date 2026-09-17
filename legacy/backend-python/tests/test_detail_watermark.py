from backend.services.detail_frames import StateBudget, DetailLimits
from backend.services.detail_sparse import SparseDetailTree
from pydantic import JsonValue


def test_streaming_watermark_releases_published_nested_cells() -> None:
    # 给定：预算只容纳单桶，流按降序且每点消费。
    budget = StateBudget(DetailLimits(state_bytes=100_000))
    tree = SparseDetailTree((0, 100), 100, budget)
    tree.streaming = True
    # 当：相同PID连续观察100桶。
    for index in range(99, -1, -1):
        tree.add(index, {"value": {"processes": {str(pid): {"rchar": [index]} for pid in range(100)}}})
        patches = list(tree.patches())
        assert patches
    # 则：历史已交付，不保留全窗口副本。
    assert budget.cells == 100


def test_root_histogram_budget_is_linear_in_observed_rows() -> None:
    # 给定：949桶、48列累积直方图。
    budget = StateBudget(DetailLimits(state_bytes=1_000_000))
    tree = SparseDetailTree((0, 100), 949, budget)
    # 当：观察100行。
    for index in range(100):
        row: list[JsonValue] = [index] * 48
        tree.add(index, {"value": {"read_hist": [row]}})
    # 则：不能按每行再乘总桶数重复记账。
    assert budget.cells == 100
    assert budget.bytes < 1_000_000


def test_watermark_keeps_same_bucket_latest_and_accepts_discovered_fields() -> None:
    # 给定：同桶最新叶子已发布，降序继续到达。
    tree = SparseDetailTree((0, 100), 2, StateBudget())
    tree.streaming = True
    tree.add(90, {"value": {"processes": {"1": {"rchar": [9]}}}})
    _ = list(tree.patches())
    # 当：同桶旧值携带新字段，然后进入较老桶。
    tree.add(80, {"value": {"processes": {"1": {"rchar": [8], "wchar": [8]}}}})
    patches = list(tree.patches())
    from backend.tests.test_detail_sparse import objects
    assert [node["wchar"] for patch in patches for node in objects(patch) if "wchar" in node] == [[8]]
    assert all("rchar" not in node for patch in patches for node in objects(patch))
    tree.add(20, {"value": {"processes": {"1": {"rchar": [2]}}}})
    # 则：旧桶可以重新发现路径，不丢观察。
    patches = list(tree.patches())
    assert [node["rchar"] for patch in patches for node in objects(patch) if "rchar" in node] == [[2]]
