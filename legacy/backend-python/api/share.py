"""分享与 Agent Token 的 cookie 认证端点 + 公开静态介绍文档。

挂载于 `backend/app/main.py` 的 `prefix="/api/v2"`：
- GET  /docs/data-intro             公开静态双语文档（免认证，支持 ETag 304）
- GET  /docs/data-intro/version     字段释义文档版本探针（内容哈希，免认证）
- POST /joblens/share               为指定 Job 幂等创建数据分享链接
- GET  /joblens/agent-token         查询当前用户的 Agent Token 状态
- POST /joblens/agent-token         创建或轮换 Agent Token（单行模型）
- DELETE /joblens/agent-token       撤销当前用户的 Agent Token
"""
from __future__ import annotations

import logging

from fastapi import APIRouter, Depends, Request, Response
from fastapi.responses import JSONResponse

from ..auth.state import get_user_from_request
from ..config import get_agent_token_ttl_hours
from ..db.engine import get_db
from ..share.intro import DATA_INTRO, DATA_INTRO_VERSION, DataIntro
from ..share.service import create_job_share
from .envelope import err, ok
from .joblens import get_username

logger = logging.getLogger(__name__)

router = APIRouter()


# ========== 公开静态介绍文档（免认证） ==========


def _etag_response(request: Request, content: DataIntro | dict[str, str], *, cache_control: str) -> Response:
    """带 ETag 的 JSON 响应；If-None-Match 命中时返回 304 以省流量。"""
    etag = f'"{DATA_INTRO_VERSION}"'
    headers = {"Cache-Control": cache_control, "ETag": etag}
    if request.headers.get("if-none-match") == etag:
        return Response(status_code=304, headers=headers)
    return JSONResponse(content=content, headers=headers)


@router.get("/docs/data-intro")
def get_data_intro(request: Request) -> Response:
    """返回中英双语的数据含义 / 采集方法 / API 用法介绍（纯静态，无敏感信息）。"""
    return _etag_response(request, DATA_INTRO, cache_control="public, max-age=3600")


@router.get("/docs/data-intro/version")
def get_data_intro_version(request: Request) -> Response:
    """字段释义文档版本探针：Agent 每次使用前比对，一致则沿用缓存的文档。

    版本是 DATA_INTRO 内容的 SHA-256 前缀，只随内容变化，与重启/时间无关；
    响应极小且 no-cache，配合 If-None-Match 可零正文比对。
    """
    return _etag_response(
        request,
        {"document": "data-intro", "version": DATA_INTRO_VERSION},
        cache_control="no-cache",
    )


# ========== Job 数据分享链接 ==========


@router.post("/joblens/share")
async def create_job_share_endpoint(
    request: Request,
    username: str = Depends(get_username),
):
    """为指定 Job 幂等创建数据分享链接。"""
    try:
        body = await request.json()
    except Exception:
        return JSONResponse(
            content=err("INVALID_REQUEST", "request body must be valid JSON"),
            status_code=400,
        )

    cluster_name = body.get("cluster_name")
    job_id = body.get("job_id")
    if not cluster_name or not job_id:
        return JSONResponse(
            content=err("INVALID_REQUEST", "cluster_name and job_id are required"),
            status_code=400,
        )

    user_groups = body.get("user_groups") or []
    if not isinstance(user_groups, list):
        return JSONResponse(
            content=err("INVALID_REQUEST", "user_groups must be a list"),
            status_code=400,
        )

    try:
        result = create_job_share(
            request=request,
            cluster_name=str(cluster_name),
            job_id=str(job_id),
            user_groups=[str(g) for g in user_groups],
            created_by=username,
        )
    except Exception as exc:  # noqa: BLE001 - 兜底转业务错误，token 值不入日志
        logger.error("create job share failed: %s", type(exc).__name__)
        return JSONResponse(
            content=err("INTERNAL_ERROR", "failed to create share link"),
            status_code=500,
        )

    logger.info("job share created: job=%s by=%s", job_id, username)
    return ok(result)


# ========== Agent Token 管理（用户级，单行模型） ==========


@router.get("/joblens/agent-token")
async def get_agent_token_endpoint(
    username: str = Depends(get_username),
):
    """查询当前用户的 Agent Token；不存在时 data 为 null。"""
    row = get_db().get_agent_token(username)
    return JSONResponse(
        content=ok(row),
        headers={"Cache-Control": "no-store"},
    )


@router.post("/joblens/agent-token")
async def upsert_agent_token_endpoint(
    request: Request,
    username: str = Depends(get_username),
):
    """创建或轮换 Agent Token（旧 token 立即失效）。

    user_groups 一律取服务端 session 用户快照，忽略请求体，避免客户端越权。
    """
    user = get_user_from_request(request)
    session_groups = list(user.groups) if user else []
    row = get_db().upsert_agent_token(
        username=username,
        user_groups=session_groups,
        ttl_hours=get_agent_token_ttl_hours(),
    )
    logger.info("agent token upserted for user=%s", username)
    return JSONResponse(
        content=ok(row),
        headers={"Cache-Control": "no-store"},
    )


@router.delete("/joblens/agent-token")
async def revoke_agent_token_endpoint(
    username: str = Depends(get_username),
):
    """撤销当前用户的 Agent Token。"""
    get_db().revoke_agent_token(username)
    logger.info("agent token revoked for user=%s", username)
    return ok(None)
