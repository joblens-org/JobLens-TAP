"""分享 token 服务层 — 校验、创建与 URL 构建。

cookie 端点（api/share.py）与 Agent 免认证端点（api/agent.py）共用本模块，
避免 token 有效性判断与 URL 生成逻辑重复。
"""
from __future__ import annotations

import logging
from datetime import datetime, timezone
from typing import Any, Dict, Optional

from fastapi import Request

from ..config import get_public_base_url, get_share_ttl_hours
from ..db.engine import get_db
from ..services.detail_protocol import PROTOCOL_VERSION

logger = logging.getLogger(__name__)

# Job 数据中转端点的对外路径前缀（api/relay.py 中挂载于 /api/v2 之下）
SHARE_PATH_PREFIX = "/api/v2/share/"
# 公开静态介绍文档路径
INTRO_PATH = "/api/v2/docs/data-intro"


def _utc_now_iso() -> str:
    """当前 UTC 时间（ISO8601 字符串），与 DB 层存储格式一致。"""
    return datetime.now(timezone.utc).isoformat()


def is_token_valid(row: Optional[Dict[str, Any]]) -> bool:
    """token 记录有效 = 存在 + 未撤销 + 未过期。

    时间比较沿用 DB 层写入的 UTC ISO8601 字符串（同格式可字典序比较）。
    """
    if not row:
        return False
    if row.get("revoked"):
        return False
    expires_at = row.get("expires_at")
    if not expires_at:
        return False
    return str(expires_at) > _utc_now_iso()


def _first_header_value(request: Request, name: str) -> str:
    """取转发头第一段（多级反代会产生逗号串联值）。"""
    return request.headers.get(name, "").split(",")[0].strip()


def build_public_url(request: Request, path: str) -> str:
    """构建对外绝对 URL。

    优先 env 显式配置（JOBLENS_PUBLIC_BASE_URL / JOBLENS_FRONTEND_PUBLIC_BASE_URL）；
    未配置时组合标准转发头恢复公网形态：X-Forwarded-Proto / X-Forwarded-Host /
    X-Forwarded-Prefix。本服务经前端 nginx 剥掉 /joblens 前缀反代（rewrite break），
    被剥掉的前缀对后端不可见，只能由 nginx 通过 X-Forwarded-Prefix 传回；
    uvicorn 未启用 --proxy-headers，故此处手动组合而非依赖 request.base_url。
    无任何转发头时回退请求自身的 scheme/host（本地 dev / 测试）。
    """
    configured = get_public_base_url()
    if configured:
        return f"{configured}{path}"
    scheme = _first_header_value(request, "x-forwarded-proto") or request.url.scheme
    host = (
        _first_header_value(request, "x-forwarded-host")
        or request.headers.get("host")
        or request.url.netloc
    )
    prefix = _first_header_value(request, "x-forwarded-prefix").rstrip("/")
    return f"{scheme}://{host}{prefix}{path}"


def build_share_url(request: Request, token: str) -> str:
    """Job 数据分享链接的对外绝对 URL。"""
    return build_public_url(request, f"{SHARE_PATH_PREFIX}{token}")


def build_intro_url(request: Request) -> str:
    """公开介绍文档的对外绝对 URL。"""
    return build_public_url(request, INTRO_PATH)


def create_job_share(
    request: Request,
    cluster_name: str,
    job_id: str,
    user_groups: list[str],
    created_by: str,
) -> dict[str, Any]:
    """幂等创建 Job 数据分享 token，返回带 `url` 字段的记录。

    幂等由 DB 层保证：同 (cluster_name, job_id, canonical user_groups, created_by)
    且未过期未撤销时复用现有 token。
    """
    row = get_db().create_share_token(
        cluster_name=cluster_name,
        job_id=job_id,
        user_groups=user_groups,
        created_by=created_by,
        ttl_hours=get_share_ttl_hours(),
    )
    result: dict[str, Any] = dict(row)
    result["url"] = build_share_url(request, str(row["token"]))
    result["stream_url"] = build_share_url(request, str(row["token"])) + "/stream"
    result["protocol_version"] = PROTOCOL_VERSION
    result["availability_url"] = result["url"] + "/availability"
    return result
