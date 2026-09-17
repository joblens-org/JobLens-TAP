"""D6 响应构造 helper 测试。"""
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.api.envelope import ok, biz, err


def test_ok_wraps_data_meta():
    resp = ok([1, 2])
    assert resp == {"data": [1, 2], "meta": {}}


def test_ok_with_meta():
    resp = ok({"x": 1}, meta={"pagination": {"total": 5}})
    assert resp["data"] == {"x": 1}
    assert resp["meta"]["pagination"]["total"] == 5


def test_biz_success_with_domain_code():
    resp = biz(None, code="NO_MONITOR_DATA")
    assert resp == {"data": None, "meta": {"code": "NO_MONITOR_DATA"}}


def test_err_shape():
    resp = err("JOB_NOT_EXIST", "job gone")
    assert resp == {"error": {"code": "JOB_NOT_EXIST", "message": "job gone"}}
