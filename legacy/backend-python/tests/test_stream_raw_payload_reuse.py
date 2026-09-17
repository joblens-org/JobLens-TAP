"""raw 包络发射回归：payload 复用（每叶每次发射恰好一次）+ 字节等价金标。

背景（.omo/evidence/p0b-hotspot.md / p0c-realparams.md）：
``ChartPipeline._emit_raw`` 曾在**逐桶下标的推导式里**对每个下标调用
``GaugeSeries.payload()``，而 ``payload()`` 每次重建整条 count 长数组 →
``final=True``（``indices = range(count)``）时退化为 ``O(count²)``。

本模块锁两件事：
1. ``payload()`` 每次 ``_emit_raw`` 对每个 gauge 叶只调用一次（失败于旧实现）。
2. 发射的 NDJSON 字节与修复前完全一致（修复前捕获的合成用例金标）。
"""
import base64
from datetime import datetime, timezone
from typing import Any

import pytest

from backend.services.detail_downsample import GaugeSeries
from backend.services.detail_models import ChartRequest, RawPoint, instant
from backend.services.stream_detail import ChartPipeline

BASE = instant("2026-01-01T00:00:00Z")
# mode=raw、outputs=job_cpu(1 叶) + job_io(2 叶)，共 3 个 gauge 叶
LEAF_COUNT = 3
# 修复前（HEAD 4582224）捕获的完整 NDJSON 输出（drain 批 + finish 收尾）。
# 修复只允许改变 CPU 用量，不允许改变这里的任何一个字节。
GOLDEN_B64 = (
    "eyJ0eXBlIjoic2VjdGlvbiIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2NwdSIsInNlY3Rpb24iOiJyZXNvdXJjZXMiLCJtb2Rl"
    "IjoicmVwbGFjZSIsImVudGl0eSI6eyJjb2xsZWN0b3IiOiJjcHVtZW0iLCJjbHVzdGVyIjoiIiwiaG9zdCI6ImgifSwiYWdn"
    "cmVnYXRpb24iOiJtaW4iLCJjaGFydF9pZCI6ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJyYXciLCJwYXlsb2FkIjp7InRp"
    "bWVzdGFtcCI6WyIyMDI2LTAxLTAxVDAwOjAwOjAwKzAwOjAwIl0sInZhbHVlIjpbMzAuMF19fX0KeyJ0eXBlIjoic2VjdGlv"
    "biIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2NwdSIsInNlY3Rpb24iOiJyZXNvdXJjZXMiLCJtb2RlIjoicmVwbGFjZSIsImVu"
    "dGl0eSI6eyJjb2xsZWN0b3IiOiJjcHVtZW0iLCJjbHVzdGVyIjoiIiwiaG9zdCI6ImgifSwiYWdncmVnYXRpb24iOiJtYXgi"
    "LCJjaGFydF9pZCI6ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJyYXciLCJwYXlsb2FkIjp7InRpbWVzdGFtcCI6WyIyMDI2"
    "LTAxLTAxVDAwOjAwOjAwKzAwOjAwIl0sInZhbHVlIjpbMzUuMF19fX0KeyJ0eXBlIjoic2VjdGlvbiIsImRhdGEiOnsib3V0"
    "cHV0Ijoiam9iX2lvIiwic2VjdGlvbiI6ImZpbGVpbyIsIm1vZGUiOiJyZXBsYWNlIiwiZW50aXR5Ijp7ImNvbGxlY3RvciI6"
    "Im5ld19pb191c2FnZSIsImNsdXN0ZXIiOiIiLCJob3N0IjoiaCJ9LCJhZ2dyZWdhdGlvbiI6Im1pbiIsImNoYXJ0X2lkIjoi"
    "Y2hhcnQiLCJyZXByZXNlbnRhdGlvbiI6InJhdyIsInBheWxvYWQiOnsidGltZXN0YW1wIjpbIjIwMjYtMDEtMDFUMDA6MDA6"
    "MDArMDA6MDAiXSwidmFsdWUiOnsicmVhZF9zcGVlZCI6WzEyMC4wXSwid3JpdGVfc3BlZWQiOls3MC4wXX19fX0KeyJ0eXBl"
    "Ijoic2VjdGlvbiIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2lvIiwic2VjdGlvbiI6ImZpbGVpbyIsIm1vZGUiOiJyZXBsYWNl"
    "IiwiZW50aXR5Ijp7ImNvbGxlY3RvciI6Im5ld19pb191c2FnZSIsImNsdXN0ZXIiOiIiLCJob3N0IjoiaCJ9LCJhZ2dyZWdh"
    "dGlvbiI6Im1heCIsImNoYXJ0X2lkIjoiY2hhcnQiLCJyZXByZXNlbnRhdGlvbiI6InJhdyIsInBheWxvYWQiOnsidGltZXN0"
    "YW1wIjpbIjIwMjYtMDEtMDFUMDA6MDA6MDArMDA6MDAiXSwidmFsdWUiOnsicmVhZF9zcGVlZCI6WzEyNS4wXSwid3JpdGVf"
    "c3BlZWQiOls3NS4wXX19fX0KeyJ0eXBlIjoic2VjdGlvbiIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2lvIiwic2VjdGlvbiI6"
    "ImZpbGVpbyIsIm1vZGUiOiJtZXJnZSIsImVudGl0eSI6eyJjb2xsZWN0b3IiOiJuZXdfaW9fdXNhZ2UiLCJjbHVzdGVyIjoi"
    "IiwiaG9zdCI6ImgifSwiYWdncmVnYXRpb24iOiJyYXciLCJjaGFydF9pZCI6ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJy"
    "YXciLCJwYXlsb2FkIjp7InZhbHVlIjp7InJlYWRfYnl0ZXNfdG90YWwiOlswLG51bGwsbnVsbCxudWxsXSwidGltZXN0YW1w"
    "IjpbIjIwMjYtMDEtMDFUMDA6MDA6MDArMDA6MDAiLCIyMDI2LTAxLTAxVDAwOjE1OjAwKzAwOjAwIiwiMjAyNi0wMS0wMVQw"
    "MDozMDowMCswMDowMCIsIjIwMjYtMDEtMDFUMDA6NDU6MDArMDA6MDAiXSwid3JpdGVfYnl0ZXNfdG90YWwiOlswLG51bGws"
    "bnVsbCxudWxsXX0sInRpbWVzdGFtcCI6WyIyMDI2LTAxLTAxVDAwOjAwOjAwKzAwOjAwIiwiMjAyNi0wMS0wMVQwMDoxNTow"
    "MCswMDowMCIsIjIwMjYtMDEtMDFUMDA6MzA6MDArMDA6MDAiLCIyMDI2LTAxLTAxVDAwOjQ1OjAwKzAwOjAwIl19fX0KeyJ0"
    "eXBlIjoic2VjdGlvbiIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2NwdSIsInNlY3Rpb24iOiJyZXNvdXJjZXMiLCJtb2RlIjoi"
    "bWVyZ2UiLCJlbnRpdHkiOnsiY29sbGVjdG9yIjoiY3B1bWVtIiwiY2x1c3RlciI6IiIsImhvc3QiOiJoIn0sImFnZ3JlZ2F0"
    "aW9uIjoibWluIiwiY2hhcnRfaWQiOiJjaGFydCIsInJlcHJlc2VudGF0aW9uIjoicmF3IiwicGF5bG9hZCI6eyJ0aW1lc3Rh"
    "bXAiOlsiMjAyNi0wMS0wMVQwMDowMDowMCswMDowMCJdLCJ2YWx1ZSI6WzIwLjBdfX19CnsidHlwZSI6InNlY3Rpb24iLCJk"
    "YXRhIjp7Im91dHB1dCI6ImpvYl9jcHUiLCJzZWN0aW9uIjoicmVzb3VyY2VzIiwibW9kZSI6Im1lcmdlIiwiZW50aXR5Ijp7"
    "ImNvbGxlY3RvciI6ImNwdW1lbSIsImNsdXN0ZXIiOiIiLCJob3N0IjoiaCJ9LCJhZ2dyZWdhdGlvbiI6Im1heCIsImNoYXJ0"
    "X2lkIjoiY2hhcnQiLCJyZXByZXNlbnRhdGlvbiI6InJhdyIsInBheWxvYWQiOnsidGltZXN0YW1wIjpbIjIwMjYtMDEtMDFU"
    "MDA6MDA6MDArMDA6MDAiXSwidmFsdWUiOlszNS4wXX19fQp7InR5cGUiOiJzZWN0aW9uIiwiZGF0YSI6eyJvdXRwdXQiOiJq"
    "b2JfaW8iLCJzZWN0aW9uIjoiZmlsZWlvIiwibW9kZSI6Im1lcmdlIiwiZW50aXR5Ijp7ImNvbGxlY3RvciI6Im5ld19pb191"
    "c2FnZSIsImNsdXN0ZXIiOiIiLCJob3N0IjoiaCJ9LCJhZ2dyZWdhdGlvbiI6Im1pbiIsImNoYXJ0X2lkIjoiY2hhcnQiLCJy"
    "ZXByZXNlbnRhdGlvbiI6InJhdyIsInBheWxvYWQiOnsidGltZXN0YW1wIjpbIjIwMjYtMDEtMDFUMDA6MDA6MDArMDA6MDAi"
    "XSwidmFsdWUiOnsicmVhZF9zcGVlZCI6WzExMC4wXSwid3JpdGVfc3BlZWQiOls2MC4wXX19fX0KeyJ0eXBlIjoic2VjdGlv"
    "biIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2lvIiwic2VjdGlvbiI6ImZpbGVpbyIsIm1vZGUiOiJtZXJnZSIsImVudGl0eSI6"
    "eyJjb2xsZWN0b3IiOiJuZXdfaW9fdXNhZ2UiLCJjbHVzdGVyIjoiIiwiaG9zdCI6ImgifSwiYWdncmVnYXRpb24iOiJtYXgi"
    "LCJjaGFydF9pZCI6ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJyYXciLCJwYXlsb2FkIjp7InRpbWVzdGFtcCI6WyIyMDI2"
    "LTAxLTAxVDAwOjAwOjAwKzAwOjAwIl0sInZhbHVlIjp7InJlYWRfc3BlZWQiOlsxMjUuMF0sIndyaXRlX3NwZWVkIjpbNzUu"
    "MF19fX19CnsidHlwZSI6InNlY3Rpb24iLCJkYXRhIjp7Im91dHB1dCI6ImpvYl9jcHUiLCJzZWN0aW9uIjoicmVzb3VyY2Vz"
    "IiwibW9kZSI6Im1lcmdlIiwiZW50aXR5Ijp7ImNvbGxlY3RvciI6ImNwdW1lbSIsImNsdXN0ZXIiOiIiLCJob3N0IjoiaCJ9"
    "LCJhZ2dyZWdhdGlvbiI6Im1pbiIsImNoYXJ0X2lkIjoiY2hhcnQiLCJyZXByZXNlbnRhdGlvbiI6InJhdyIsInBheWxvYWQi"
    "OnsidGltZXN0YW1wIjpbIjIwMjYtMDEtMDFUMDA6MDA6MDArMDA6MDAiXSwidmFsdWUiOlsxMC4wXX19fQp7InR5cGUiOiJz"
    "ZWN0aW9uIiwiZGF0YSI6eyJvdXRwdXQiOiJqb2JfY3B1Iiwic2VjdGlvbiI6InJlc291cmNlcyIsIm1vZGUiOiJtZXJnZSIs"
    "ImVudGl0eSI6eyJjb2xsZWN0b3IiOiJjcHVtZW0iLCJjbHVzdGVyIjoiIiwiaG9zdCI6ImgifSwiYWdncmVnYXRpb24iOiJt"
    "YXgiLCJjaGFydF9pZCI6ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJyYXciLCJwYXlsb2FkIjp7InRpbWVzdGFtcCI6WyIy"
    "MDI2LTAxLTAxVDAwOjAwOjAwKzAwOjAwIl0sInZhbHVlIjpbMzUuMF19fX0KeyJ0eXBlIjoic2VjdGlvbiIsImRhdGEiOnsi"
    "b3V0cHV0Ijoiam9iX2lvIiwic2VjdGlvbiI6ImZpbGVpbyIsIm1vZGUiOiJtZXJnZSIsImVudGl0eSI6eyJjb2xsZWN0b3Ii"
    "OiJuZXdfaW9fdXNhZ2UiLCJjbHVzdGVyIjoiIiwiaG9zdCI6ImgifSwiYWdncmVnYXRpb24iOiJtaW4iLCJjaGFydF9pZCI6"
    "ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJyYXciLCJwYXlsb2FkIjp7InRpbWVzdGFtcCI6WyIyMDI2LTAxLTAxVDAwOjAw"
    "OjAwKzAwOjAwIl0sInZhbHVlIjp7InJlYWRfc3BlZWQiOlsxMDAuMF0sIndyaXRlX3NwZWVkIjpbNTAuMF19fX19CnsidHlw"
    "ZSI6InNlY3Rpb24iLCJkYXRhIjp7Im91dHB1dCI6ImpvYl9pbyIsInNlY3Rpb24iOiJmaWxlaW8iLCJtb2RlIjoibWVyZ2Ui"
    "LCJlbnRpdHkiOnsiY29sbGVjdG9yIjoibmV3X2lvX3VzYWdlIiwiY2x1c3RlciI6IiIsImhvc3QiOiJoIn0sImFnZ3JlZ2F0"
    "aW9uIjoibWF4IiwiY2hhcnRfaWQiOiJjaGFydCIsInJlcHJlc2VudGF0aW9uIjoicmF3IiwicGF5bG9hZCI6eyJ0aW1lc3Rh"
    "bXAiOlsiMjAyNi0wMS0wMVQwMDowMDowMCswMDowMCJdLCJ2YWx1ZSI6eyJyZWFkX3NwZWVkIjpbMTI1LjBdLCJ3cml0ZV9z"
    "cGVlZCI6Wzc1LjBdfX19fQp7InR5cGUiOiJzZWN0aW9uIiwiZGF0YSI6eyJvdXRwdXQiOiJqb2JfY3B1Iiwic2VjdGlvbiI6"
    "InJlc291cmNlcyIsIm1vZGUiOiJtZXJnZSIsImVudGl0eSI6eyJjb2xsZWN0b3IiOiJjcHVtZW0iLCJjbHVzdGVyIjoiIiwi"
    "aG9zdCI6ImgifSwiYWdncmVnYXRpb24iOiJtaW4iLCJjaGFydF9pZCI6ImNoYXJ0IiwicmVwcmVzZW50YXRpb24iOiJyYXci"
    "LCJwYXlsb2FkIjp7InRpbWVzdGFtcCI6WyIyMDI2LTAxLTAxVDAwOjAwOjAwKzAwOjAwIiwiMjAyNi0wMS0wMVQwMDoxNTow"
    "MCswMDowMCIsIjIwMjYtMDEtMDFUMDA6MzA6MDArMDA6MDAiLCIyMDI2LTAxLTAxVDAwOjQ1OjAwKzAwOjAwIl0sInZhbHVl"
    "IjpbMTAuMCxudWxsLG51bGwsbnVsbF19fX0KeyJ0eXBlIjoic2VjdGlvbiIsImRhdGEiOnsib3V0cHV0Ijoiam9iX2NwdSIs"
    "InNlY3Rpb24iOiJyZXNvdXJjZXMiLCJtb2RlIjoibWVyZ2UiLCJlbnRpdHkiOnsiY29sbGVjdG9yIjoiY3B1bWVtIiwiY2x1"
    "c3RlciI6IiIsImhvc3QiOiJoIn0sImFnZ3JlZ2F0aW9uIjoibWF4IiwiY2hhcnRfaWQiOiJjaGFydCIsInJlcHJlc2VudGF0"
    "aW9uIjoicmF3IiwicGF5bG9hZCI6eyJ0aW1lc3RhbXAiOlsiMjAyNi0wMS0wMVQwMDowMDowMCswMDowMCIsIjIwMjYtMDEt"
    "MDFUMDA6MTU6MDArMDA6MDAiLCIyMDI2LTAxLTAxVDAwOjMwOjAwKzAwOjAwIiwiMjAyNi0wMS0wMVQwMDo0NTowMCswMDow"
    "MCJdLCJ2YWx1ZSI6WzM1LjAsbnVsbCxudWxsLG51bGxdfX19CnsidHlwZSI6InNlY3Rpb24iLCJkYXRhIjp7Im91dHB1dCI6"
    "ImpvYl9pbyIsInNlY3Rpb24iOiJmaWxlaW8iLCJtb2RlIjoibWVyZ2UiLCJlbnRpdHkiOnsiY29sbGVjdG9yIjoibmV3X2lv"
    "X3VzYWdlIiwiY2x1c3RlciI6IiIsImhvc3QiOiJoIn0sImFnZ3JlZ2F0aW9uIjoibWluIiwiY2hhcnRfaWQiOiJjaGFydCIs"
    "InJlcHJlc2VudGF0aW9uIjoicmF3IiwicGF5bG9hZCI6eyJ0aW1lc3RhbXAiOlsiMjAyNi0wMS0wMVQwMDowMDowMCswMDow"
    "MCIsIjIwMjYtMDEtMDFUMDA6MTU6MDArMDA6MDAiLCIyMDI2LTAxLTAxVDAwOjMwOjAwKzAwOjAwIiwiMjAyNi0wMS0wMVQw"
    "MDo0NTowMCswMDowMCJdLCJ2YWx1ZSI6eyJyZWFkX3NwZWVkIjpbMTAwLjAsbnVsbCxudWxsLG51bGxdLCJ3cml0ZV9zcGVl"
    "ZCI6WzUwLjAsbnVsbCxudWxsLG51bGxdfX19fQp7InR5cGUiOiJzZWN0aW9uIiwiZGF0YSI6eyJvdXRwdXQiOiJqb2JfaW8i"
    "LCJzZWN0aW9uIjoiZmlsZWlvIiwibW9kZSI6Im1lcmdlIiwiZW50aXR5Ijp7ImNvbGxlY3RvciI6Im5ld19pb191c2FnZSIs"
    "ImNsdXN0ZXIiOiIiLCJob3N0IjoiaCJ9LCJhZ2dyZWdhdGlvbiI6Im1heCIsImNoYXJ0X2lkIjoiY2hhcnQiLCJyZXByZXNl"
    "bnRhdGlvbiI6InJhdyIsInBheWxvYWQiOnsidGltZXN0YW1wIjpbIjIwMjYtMDEtMDFUMDA6MDA6MDArMDA6MDAiLCIyMDI2"
    "LTAxLTAxVDAwOjE1OjAwKzAwOjAwIiwiMjAyNi0wMS0wMVQwMDozMDowMCswMDowMCIsIjIwMjYtMDEtMDFUMDA6NDU6MDAr"
    "MDA6MDAiXSwidmFsdWUiOnsicmVhZF9zcGVlZCI6WzEyNS4wLG51bGwsbnVsbCxudWxsXSwid3JpdGVfc3BlZWQiOls3NS4w"
    "LG51bGwsbnVsbCxudWxsXX19fX0K"
)


def _ts(second: float) -> str:
    return datetime.fromtimestamp(BASE + second, timezone.utc).isoformat()


def _chart() -> ChartRequest:
    return ChartRequest.model_validate({
        "chart_id": "chart",
        "outputs": {"job_cpu": "resources", "job_io": "fileio"},
        "from": "2026-01-01T00:00:00Z",
        "to": "2026-01-01T01:00:00Z",
        "bucket_width_ms": 60_000,
        "target_points": 8,
        "mode": "raw",
    })


def _cpu_point(second: float, value: float) -> RawPoint:
    return RawPoint(collector="cpumem", time=_ts(second), host="h",
                    data={"summary": {"cpuPercent": value}})


def _io_point(second: float, rchar: float, wchar: float) -> RawPoint:
    return RawPoint(collector="new_io_usage", time=_ts(second), host="h",
                    data={"job_total": {"rchar_speed": rchar, "wchar_speed": wchar}})


def _build_points() -> list[RawPoint]:
    points: list[RawPoint] = []
    for second in range(25, -1, -5):  # 降序（TAP 真实顺序）
        points.append(_cpu_point(second, 10.0 + second))
        points.append(_io_point(second, 100.0 + second, 50.0 + second))
    return points


def _run_batches(pipeline: ChartPipeline) -> list[bytes]:
    points = _build_points()
    chunks: list[bytes] = []
    for start in range(0, len(points), 4):
        for point in points[start:start + 4]:
            pipeline.push(point)
        chunks.extend(pipeline.drain())
    chunks.extend(pipeline.finish())
    return chunks


def test_payload_called_once_per_leaf_per_emit(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[int] = []
    original_payload = GaugeSeries.payload

    def counting_payload(self: GaugeSeries) -> dict[str, list[float | None]]:
        calls.append(1)
        return original_payload(self)

    original_emit = ChartPipeline._emit_raw
    per_emit: list[tuple[bool, int]] = []

    def emitting_payload(self: ChartPipeline, *, final: bool) -> list[bytes]:
        before = len(calls)
        chunks = original_emit(self, final=final)
        per_emit.append((final, len(calls) - before))
        return chunks

    monkeypatch.setattr(GaugeSeries, "payload", counting_payload)
    monkeypatch.setattr(ChartPipeline, "_emit_raw", emitting_payload)

    pipeline = ChartPipeline(_chart(), max_points=None, since=None, cluster="c")
    _run_batches(pipeline)

    assert per_emit, "至少发生一次 _emit_raw"
    # 不变量：每次发射每个 gauge 叶最多调一次 payload（旧实现是每个桶下标一次）
    assert all(count <= LEAF_COUNT for _, count in per_emit), per_emit
    # final 覆盖整张桶网格（indices=range(count)）：旧实现这里是 count×2×叶数
    assert per_emit[-1] == (True, LEAF_COUNT), per_emit


def test_emitted_ndjson_is_byte_identical_to_captured_golden() -> None:
    pipeline = ChartPipeline(_chart(), max_points=None, since=None, cluster="c")
    chunks = _run_batches(pipeline)
    expected = base64.b64decode(GOLDEN_B64)
    actual = b"".join(chunks)
    assert actual == expected, (len(actual), len(expected))
