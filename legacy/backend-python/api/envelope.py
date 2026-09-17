"""D6 响应构造 helper。

- ok(data, meta): HTTP 200 成功，{data, meta}
- biz(data, code, meta): HTTP 200 业务分支，{data, meta:{code, ...}}
- err(code, message): 错误体 {error:{code, message}}（配合 HTTP 4xx/5xx 状态码）

业务分支（NO_MONITOR_DATA/STOP_BUT_RECORDED/NO_RECORD_FOR_JOB 等）用 biz() 保持
HTTP 200，前端 adapter 据 meta.code 映射回旧业务分支语义。
"""
from __future__ import annotations

from typing import Any


def ok(data: Any = None, meta: dict[str, Any] | None = None) -> dict[str, Any]:
    return {"data": data, "meta": meta or {}}


def biz(data: Any, code: str, meta: dict[str, Any] | None = None) -> dict[str, Any]:
    m = dict(meta or {})
    m["code"] = code
    return {"data": data, "meta": m}


def err(code: str, message: str) -> dict[str, Any]:
    return {"error": {"code": code, "message": message}}
