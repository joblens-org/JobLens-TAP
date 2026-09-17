"""免认证的数据中转端点 `GET /api/v2/share/{token}`。

token 即凭证；响应采用标准 HTTP 语义（非内部 {status,msg,data} envelope）：
- 200 成功：{job, introduction_url, generated_at, data:{records, pagination}}
- 404 token 不存在 / 410 token 过期或撤销 / 400 from/to 未成对 / 502 上游 TAP 失败
token 值绝不写入响应或日志。

端点使用普通 def（非 async），FastAPI 会在线程池执行，避免阻塞事件循环。
"""
from __future__ import annotations

import json
import logging
from datetime import datetime, timezone
from typing import Optional

from fastapi import APIRouter, Query, Request
from fastapi.responses import JSONResponse

from ..db.engine import get_db
from ..share.relay import aggregate_job_data, get_relay_cache
from ..share.service import build_intro_url, is_token_valid

logger = logging.getLogger(__name__)

router = APIRouter()


def _parse_user_groups(raw: object) -> list[str]:
    """从 token 记录反序列化 user_groups（canonical JSON 数组）。"""
    if isinstance(raw, str):
        try:
            parsed = json.loads(raw)
        except (TypeError, ValueError):
            return []
    elif isinstance(raw, list):
        parsed = raw
    else:
        return []
    if not isinstance(parsed, list):
        return []
    return [str(item) for item in parsed]


@router.get("/share/{token}")
def get_shared_job_data(
    token: str,
    request: Request,
    from_time: Optional[str] = Query(default=None, alias="from"),
    to_time: Optional[str] = Query(default=None, alias="to"),
) -> JSONResponse:
    """按 token 拉取该 Job 的原始监控数据（支持 ?from=&to= 增量查询）。"""
    row = get_db().get_share_token_by_token(token)
    if row is None:
        return JSONResponse(content={"error": "share token not found"}, status_code=404)
    if not is_token_valid(row):
        # 先验 token 再查缓存，保证撤销/过期即时生效
        return JSONResponse(content={"error": "share token expired or revoked"}, status_code=410)
    if bool(from_time) != bool(to_time):
        return JSONResponse(
            content={"error": "from and to must be provided together"},
            status_code=400,
        )

    cluster_name = str(row.get("cluster_name") or "")
    job_id = str(row.get("job_id") or "")
    user_groups = _parse_user_groups(row.get("user_groups"))
    has_range = bool(from_time and to_time)

    try:
        if has_range:
            aggregated = aggregate_job_data(
                cluster_name, job_id, user_groups, from_time, to_time
            )
        else:
            cache = get_relay_cache()
            cached = cache.get(token)
            if cached is not None:
                aggregated = cached
            else:
                aggregated = aggregate_job_data(cluster_name, job_id, user_groups)
                cache.set(token, aggregated)
    except Exception as exc:  # noqa: BLE001 - 统一转 502，token 不入日志
        logger.error(
            "relay query failed: cluster=%s job=%s error_type=%s",
            cluster_name,
            job_id,
            type(exc).__name__,
        )
        return JSONResponse(
            content={"error": "upstream TAP query failed", "tap_message": str(exc)},
            status_code=502,
        )

    get_db().touch_share_token(token)

    return JSONResponse(
        content={
            "job": {"cluster_name": cluster_name, "job_id": job_id},
            "introduction_url": build_intro_url(request),
            "generated_at": datetime.now(timezone.utc).isoformat(),
            "data": aggregated,
        }
    )
