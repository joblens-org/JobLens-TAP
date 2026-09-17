import importlib
from contextlib import ExitStack

import pytest

from backend.tap.stream_budget import Admission, AdmissionError, QueryIdentity


def test_agent_when_subject_busy_leaves_detail_slot() -> None:
    gate = Admission(total=4, agent=3, subject=2, cluster=4)
    with gate.enter(QueryIdentity("same", "c", "agent")):
        with pytest.raises(AdmissionError):
            with gate.enter(QueryIdentity("same", "c", "agent")):
                pytest.fail("必须保留主体交互槽位")
        with gate.enter(QueryIdentity("same", "c", "detail")):
            assert gate.active == 2


def test_agent_when_cluster_busy_leaves_detail_slot() -> None:
    gate = Admission(total=8, agent=7, subject=2, cluster=3)
    with ExitStack() as stack:
        for user in ("a", "b"):
            stack.enter_context(gate.enter(QueryIdentity(user, "c", "agent")))
        with pytest.raises(AdmissionError):
            with gate.enter(QueryIdentity("d", "c", "agent")):
                pytest.fail("必须保留集群交互槽位")


def test_cursor_when_query_or_owner_changes_rejects() -> None:
    module = importlib.import_module("backend.tap.stream_cursor")
    codec = module.CursorCodec(b"a" * 32)
    token = codec.seal("tap-private", "scope-a")
    assert codec.open(token, "scope-a") == "tap-private"
    with pytest.raises(module.CursorError):
        codec.open(token, "scope-b")


def test_sampler_when_budget_small_preserves_extrema_and_exact_stats() -> None:
    module = importlib.import_module("backend.services.stream_sampling")
    sampler = module.ScalarSampler(4, (0.0, 10.0))
    for stamp, value in enumerate([5, 100, -5, 4, 3, 8, 200, -10, 9, 6]):
        sampler.add(float(stamp), str(stamp), value)
    payload = sampler.payload()
    assert len(payload["timestamp"]) <= 4
    assert max(payload["value"]) == 200
    assert min(payload["value"]) == -10
    assert payload["stats"]["count"] == 10
    assert payload["stats"]["sum"] == 320
