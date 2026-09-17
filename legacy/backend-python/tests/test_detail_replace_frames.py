import pytest
from pydantic import JsonValue

from backend.services.detail_aggregation import Envelope
from backend.services.detail_frames import FRAME_BYTES, line, section_frames


@pytest.mark.parametrize("mode", ["replace", "merge"])
def test_split_snapshot_reassembly_preserves_replacement_semantics(mode: str) -> None:
    # 给定：旧实体含旧字段、旧时间点和将被覆盖的值；新快照触发字段及时间行多层切分。
    axis: list[JsonValue] = [f"t{index}" for index in range(8)]
    left: list[JsonValue] = [f"左{index}" + "中" * 20_000 for index in range(8)]
    right: list[JsonValue] = [f"右{index}" + "文" * 20_000 for index in range(8)]
    data: dict[str, JsonValue] = {"mode": mode, "aggregation": "max", "payload": {"timestamp": axis, "value": {"timestamp": axis, "left": left, "right": right}}}
    old: dict[str, dict[str, JsonValue]] = {"obsolete": {"old-time": 1}, "left": {"t0": "old", "old-time": 2}}
    state = {key: dict(values) for key, values in old.items()}
    times = {"old-time", "t0"}
    # 当：按消费者语义，replace清空实体，merge逐字段按时间键合并。
    frames = list(section_frames(data))
    modes: list[JsonValue] = []
    for frame in frames:
        assert len(frame) <= FRAME_BYTES
        event = Envelope.model_validate_json(frame).data
        modes.append(event["mode"])
        if event["mode"] == "replace":
            state.clear()
            times.clear()
        payload = event["payload"]
        assert isinstance(payload, dict)
        stamps = payload["timestamp"]
        assert isinstance(stamps, list)
        times.update(stamp for stamp in stamps if isinstance(stamp, str))
        value = payload["value"]
        assert isinstance(value, dict)
        local = value["timestamp"]
        assert isinstance(local, list)
        for key, rows in value.items():
            if key == "timestamp":
                continue
            assert isinstance(rows, list)
            assert len(rows) == len(local)
            state.setdefault(key, {}).update({stamp: row for stamp, row in zip(local, rows, strict=True) if isinstance(stamp, str)})
    # 则：完整恢复新快照，replace不能留下旧字段或轴，也不能在递归子树间重复清空。
    assert len(frames) >= 4
    assert modes == [mode, *(["merge"] * (len(frames) - 1))]
    expected = {} if mode == "replace" else {key: dict(values) for key, values in old.items()}
    for key, rows in (("left", left), ("right", right)):
        expected.setdefault(key, {}).update({f"t{index}": row for index, row in enumerate(rows)})
    assert state == expected
    assert times == ({f"t{index}" for index in range(8)} | ({"old-time"} if mode == "merge" else set()))


def test_unsplit_replace_preserves_original_envelope() -> None:
    # 给定：无需切帧的替换快照。
    data: dict[str, JsonValue] = {"mode": "replace", "payload": {"timestamp": ["t1"], "value": [7]}}
    # 当、则：模式与完整包络不变。
    assert list(section_frames(data)) == [line("section", data)]
