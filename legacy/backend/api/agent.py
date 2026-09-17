"""免认证的 Agent 端点：使用指南 + 触发采集 + 生成 Job 数据链接。

token 即凭证（用户级 Agent Token），采用标准 HTTP 语义：
- 404 token 不存在 / 410 token 过期或撤销 / 400 参数错误 / 502 上游采集失败
除 `GET /agent/{token}/guide` 有意回显内嵌 token 的指南正文外，token 值绝不写入
响应或日志。

端点使用普通 def（非 async），FastAPI 在线程池执行，避免同步 TAP/SQLite 调用阻塞事件循环。
user_groups 一律取 token 快照，忽略请求体，避免客户端越权扩大采集范围。
"""
from __future__ import annotations

import json
import logging
from datetime import datetime
from typing import Any, Dict, Optional, Tuple
from zoneinfo import ZoneInfo

from fastapi import APIRouter, Body, Request, Response
from fastapi.responses import JSONResponse, PlainTextResponse

from ..db.engine import get_db
from ..services import collect_service, record_service
from ..share.guide import build_agent_guide
from ..share.service import build_public_url, create_job_share, is_token_valid
from .status import PluginStatus

logger = logging.getLogger(__name__)

router = APIRouter()

# 格式契约：必须与前端 detail 页 toLocaleString('en-US', Asia/Shanghai) 输出一致，
# 历史列表按 monitorStartTime 排序，格式不一致会破坏排序。
_MONITOR_TIME_TZ = ZoneInfo("Asia/Shanghai")


def _monitor_start_time() -> str:
    return datetime.now(_MONITOR_TIME_TZ).strftime("%m-%d-%Y, %H:%M:%S")


def _ensure_monitor_record(row: Dict[str, Any], job: Dict[str, str], user_groups: list[str]) -> bool:
    """把 agent 触发的作业幂等写入 token 用户的监控历史（JobList 的 Monitored）。

    记录失败不影响已成功的采集结果（采集无法回滚），仅记日志并由返回值告知。
    """
    username = str(row.get("username") or "")
    try:
        # created=True/False 均表示记录已确保存在（幂等）
        _ = record_service.add_monitor_record(
            username=username,
            is_admin=False,
            job_info={
                "owner": username,
                "jobId": job["job_id"],
                # agent 无调度器信息，startTime/nodeIp 留空（nodeIp 由 service 兜底）
                "startTime": "",
                "monitorStartTime": _monitor_start_time(),
            },
            tgt_username="",
            cluster_name=job["cluster_name"],
            user_groups_list=user_groups,
        )
    except Exception as exc:  # noqa: BLE001 - 二级写入失败不回滚已成功的采集
        logger.error(
            "agent monitor record failed: cluster=%s job=%s error_type=%s",
            job["cluster_name"],
            job["job_id"],
            type(exc).__name__,
        )
        return False
    return True


def _load_agent_token(token: str) -> Tuple[Optional[Dict[str, Any]], Optional[JSONResponse]]:
    """校验 Agent Token：不存在 404、过期/撤销 410。"""
    row = get_db().get_agent_token_by_token(token)
    if row is None:
        return None, JSONResponse(content={"error": "agent token not found"}, status_code=404)
    if not is_token_valid(row):
        return None, JSONResponse(
            content={"error": "agent token expired or revoked"}, status_code=410
        )
    return row, None


def _parse_groups(raw: object) -> list[str]:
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


def _validate_job_body(body: Optional[Dict[str, Any]]) -> Tuple[Optional[Dict[str, str]], Optional[JSONResponse]]:
    """校验 {cluster_name, job_id} 请求体。"""
    if not isinstance(body, dict):
        return None, JSONResponse(
            content={"error": "request body must be a JSON object"}, status_code=400
        )
    cluster_name = body.get("cluster_name")
    job_id = body.get("job_id")
    if not cluster_name or not job_id:
        return None, JSONResponse(
            content={"error": "cluster_name and job_id are required"}, status_code=400
        )
    return {"cluster_name": str(cluster_name), "job_id": str(job_id)}, None


@router.post("/agent/{token}/collect")
def agent_trigger_collect(
    token: str,
    body: Optional[Dict[str, Any]] = Body(default=None),
) -> JSONResponse:
    """以 token 所属用户身份触发指定 Job 的采集（best-effort 幂等）。"""
    row, error = _load_agent_token(token)
    if error is not None:
        return error
    job, error = _validate_job_body(body)
    if error is not None:
        return error
    assert row is not None and job is not None

    user_groups = _parse_groups(row.get("user_groups"))
    from ..services.collect_gate import collect_gate
    from ..tap.stream_budget import AdmissionError
    try:
        with collect_gate.enter(job["cluster_name"], job["job_id"]):
            result = collect_service.trigger_collect(
                job["cluster_name"], job["job_id"], user_groups
            )
    except AdmissionError:
        return JSONResponse(content={"error": "collection busy"}, status_code=429, headers={"Retry-After": "2"})
    except Exception as exc:  # noqa: BLE001 - 统一转 502，token 不入日志
        logger.error(
            "agent collect failed: cluster=%s job=%s error_type=%s",
            job["cluster_name"],
            job["job_id"],
            type(exc).__name__,
        )
        return JSONResponse(content={"error": "collection trigger failed"}, status_code=502)

    if result.get("status") != PluginStatus.SUCCESS:
        logger.warning(
            "agent collect rejected: cluster=%s job=%s status=%s",
            job["cluster_name"],
            job["job_id"],
            result.get("status"),
        )
        return JSONResponse(
            content={"error": "collection failed", "message": str(result.get("msg", ""))},
            status_code=502,
        )

    get_db().touch_agent_token(token)
    recorded = _ensure_monitor_record(row, job, user_groups)
    logger.info("agent collect accepted: cluster=%s job=%s", job["cluster_name"], job["job_id"])
    return JSONResponse(
        content={
            "status": "accepted",
            "message": str(result.get("msg", "collection triggered")),
            "recorded": recorded,
            "note": "data may take seconds to appear; poll the share URL",
        }
    )


@router.post("/agent/{token}/share")
def agent_create_share(
    token: str,
    request: Request,
    body: Optional[Dict[str, Any]] = Body(default=None),
) -> JSONResponse:
    """以 token 所属用户身份为指定 Job 幂等生成数据分享链接。"""
    row, error = _load_agent_token(token)
    if error is not None:
        return error
    job, error = _validate_job_body(body)
    if error is not None:
        return error
    assert row is not None and job is not None

    user_groups = _parse_groups(row.get("user_groups"))
    username = str(row.get("username") or "")
    try:
        result = create_job_share(
            request=request,
            cluster_name=job["cluster_name"],
            job_id=job["job_id"],
            user_groups=user_groups,
            created_by=username,
        )
    except Exception as exc:  # noqa: BLE001 - 统一转 502，token 不入日志
        logger.error(
            "agent share failed: cluster=%s job=%s error_type=%s",
            job["cluster_name"],
            job["job_id"],
            type(exc).__name__,
        )
        return JSONResponse(content={"error": "share creation failed"}, status_code=502)

    get_db().touch_agent_token(token)
    logger.info("agent share created: cluster=%s job=%s", job["cluster_name"], job["job_id"])
    return JSONResponse(content={key: result[key] for key in ("url", "stream_url", "availability_url", "protocol_version", "expires_at")})


@router.get("/agent/{token}/guide")
def agent_guide(token: str, request: Request) -> Response:
    """返回内嵌 Agent Token 的使用指南（token 即访问凭证）。

    Agent 只需拿到一个 URL 即可获得全部方法与示例；正文有意回显 token，
    因此设置 `Cache-Control: no-store`，避免中间层缓存该敏感文档。
    """
    row, error = _load_agent_token(token)
    if error is not None:
        return error
    username = str(row.get("username")) if row else ""
    base_url = build_public_url(request, "")
    get_db().touch_agent_token(token)
    logger.info("agent guide served: username=%s", username)
    return PlainTextResponse(
        content=build_agent_guide(base_url, token),
        headers={"Cache-Control": "no-store"},
    )
