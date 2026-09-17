"""
JobLens 仪表盘配置持久化 API 路由。

提供仪表盘配置的 CRUD 操作，写操作需要 admin 权限。
"""
from __future__ import annotations

import json
import logging

from fastapi import APIRouter, Request
from pydantic import BaseModel

from ..auth.state import get_is_admin_from_request, get_username_from_request
from ..db import get_db

logger = logging.getLogger(__name__)
dashboard_router = APIRouter()


class DashboardPayload(BaseModel):
    title: str
    config: str


@dashboard_router.get("/dashboards/{uid}")
async def get_dashboard(uid: str, request: Request):
    db = get_db()
    row = db.get_dashboard(uid)
    if not row:
        return {"status": "404", "msg": "not found", "data": None}
    return {"status": "200", "msg": "ok", "data": row}


@dashboard_router.put("/dashboards/{uid}")
async def put_dashboard(uid: str, payload: DashboardPayload, request: Request):
    if not get_is_admin_from_request(request):
        return {"status": "403", "msg": "forbidden", "data": None}
    try:
        config_obj = json.loads(payload.config)
    except (json.JSONDecodeError, TypeError):
        return {"status": "400", "msg": "config is not valid JSON", "data": None}
    # config 必须是 dict，且至少含 tabs 或 panels 中的一个数组；
    # 兼容旧结构（顶层 panels）与新多标签结构（顶层 tabs，其内部各含 panels）
    if not isinstance(config_obj, dict) or not (
        isinstance(config_obj.get("tabs"), list)
        or isinstance(config_obj.get("panels"), list)
    ):
        return {"status": "400", "msg": "config must contain tabs or panels array", "data": None}
    owner = get_username_from_request(request)
    db = get_db()
    row = db.upsert_dashboard(uid, payload.title, payload.config, owner)
    return {"status": "200", "msg": "ok", "data": row}


@dashboard_router.delete("/dashboards/{uid}")
async def delete_dashboard(uid: str, request: Request):
    if not get_is_admin_from_request(request):
        return {"status": "403", "msg": "forbidden", "data": None}
    db = get_db()
    deleted = db.delete_dashboard(uid)
    if not deleted:
        return {"status": "404", "msg": "not found", "data": None}
    return {"status": "200", "msg": "deleted", "data": None}


@dashboard_router.get("/dashboards")
async def list_dashboards(request: Request):
    if not get_is_admin_from_request(request):
        return {"status": "403", "msg": "forbidden", "data": None}
    db = get_db()
    rows = db.list_dashboards()
    return {"status": "200", "msg": "ok", "data": rows}
