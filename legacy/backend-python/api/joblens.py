from __future__ import annotations

"""
JobLens API 路由（独立版，无 FastINK 依赖）。

包含全部 13 个 API 端点，挂载于 /api/v2/joblens/* 前缀。
"""
import json
import logging
from typing import Optional

import requests
from fastapi import APIRouter, Depends, HTTPException, Query, Request
from fastapi.responses import JSONResponse

from ..clusters import resolver as cluster_resolver
from ..tap.client import tap_health, tap_ready
from ..tap.router import tap_check_job_by_cluster
from .envelope import ok, err
from ..db import get_db
from ..services import job_service
from ..services import monitor_service
from ..services import collect_service
from ..services import record_service
from ..services.user_groups import (
    _effective_user_groups,
    _groups_response,
    _parse_group_param,
    _remote_user_groups,
    _session_groups,
    _string_list,
)
from ..auth.state import get_is_admin_from_request, get_user_from_request, get_username_from_request
from ..config import (
    get_auth_mode,
    get_registry_host,
    get_registry_port,
    get_registry_services_url,
)
from .status import PluginStatus

logger = logging.getLogger(__name__)

router = APIRouter()


# ========== 认证依赖 ==========


async def get_username(request: Request) -> str:
    """
    从请求中提取用户名（独立版实现，替代 FastINK 的 get_username）。

    优先级：
    1. 关闭认证时返回固定用户
    2. session Cookie（external_ticket 模式）
    3. 返回空字符串（未认证用户）
    """
    username = get_username_from_request(request)
    if not username and get_auth_mode() in {"external_ticket", "legacy_compat"}:
        raise HTTPException(status_code=401, detail="No valid session")
    return username


async def get_is_admin(request: Request) -> bool:
    return get_is_admin_from_request(request)


# ========== 端点 1: query_job ==========


@router.get("/joblens/query_job")
async def query_htc_job(
    request: Request,
    username: str = Depends(get_username),
    is_admin: bool = Depends(get_is_admin),
    cluster_name: str = Query(..., description="集群名称，如 ihep_condor 或 ihep_slurm"),
    page: int = Query(..., description="页码（1-based）"),
    limit: int = Query(..., description="每页数量"),
    target_username: Optional[str] = Query(None, description="查找用户名"),
    user_groups: Optional[str] = Query(None, description="用户组列表，逗号分隔，如 lhaaso,juno"),
    sort_by: str = Query("jobSubmitTime", description="排序字段"),
    sort_order: str = Query("desc", description="asc 或 desc"),
    status: Optional[str] = Query(None, description="按作业状态筛选：RUNNING/IDLE/HOLDING/OTHER"),
    service_node: Optional[str] = Query(None, description="按服务节点短主机名筛选"),
    job_id: Optional[str] = Query(None, description="按 JobID 子串模糊搜索"),
    work_node: Optional[str] = Query(None, description="按工作节点(WorkNode)子串模糊搜索"),
    submit_time_start: Optional[str] = Query(None, description="提交时间区间起点 YYYY-MM-DD HH:MM:SS"),
    submit_time_end: Optional[str] = Query(None, description="提交时间区间终点 YYYY-MM-DD HH:MM:SS"),
    start_time_start: Optional[str] = Query(None, description="开始时间区间起点 YYYY-MM-DD HH:MM:SS"),
    start_time_end: Optional[str] = Query(None, description="开始时间区间终点 YYYY-MM-DD HH:MM:SS"),
    force_refresh: bool = Query(False, description="跳过缓存强制刷新"),
):
    """查询用户作业列表（服务端筛选 + 排序 + 分页 + 短期缓存）。

    响应 data 字段：
        - joblist: 当前页作业切片
        - total:   筛选后作业总数
        - stats:   基于筛选后列表的状态统计
        - partial: （可选）多 schedd 部分失败标记

    缓存：以 (cluster, username, groups) 为 key 缓存「汇聚后的全量作业」，
    TTL 内的翻页/排序/筛选/自动刷新命中缓存，不再查询调度器；
    仅缓存过期或 force_refresh=true 时真正查询 condor/slurm restd。
    """
    try:
        logger.debug(f"query_job for user {username}, cluster: {cluster_name}")
        original_username = username
        if is_admin and target_username:
            username = target_username

        config = cluster_resolver.get_cluster_config(cluster_name)
        groups_list = _effective_user_groups(
            request,
            original_username,
            is_admin,
            target_username,
            _parse_group_param(user_groups),
        )

        response_data = await job_service.query_jobs(
            config=config,
            username=username,
            groups_list=groups_list,
            cluster_name=cluster_name,
            page=page,
            limit=limit,
            sort_by=sort_by,
            sort_order=sort_order,
            status=status,
            service_node=service_node,
            job_id=job_id,
            work_node=work_node,
            submit_time_start=submit_time_start,
            submit_time_end=submit_time_end,
            start_time_start=start_time_start,
            start_time_end=start_time_end,
            force_refresh=force_refresh,
        )

        return {
            "status": "200",
            "msg": f"Query user {username} jobs successfully.",
            "data": response_data,
        }
    except cluster_resolver.ClusterNotFoundError as e:
        # 集群不存在/被隐藏/已禁用：404 软状态（前端静默空态，不弹错误）
        logger.info(f"Cluster unavailable for job query: {e}")
        return {"status": "404", "msg": str(e), "data": ""}
    except Exception as e:
        logger.error(f"Get user jobs failed, username: {username}, details: {e}.")
        return {
            "status": "500",
            "msg": f"Get user {username} jobs failed: {e}.",
            "data": "",
        }


# ========== 端点 2: query_clusters ==========


@router.get("/joblens/query_clusters")
async def query_clusters():
    """
    从外部 API 获取集群列表。

    返回示例：
        {
            "status": "200",
            "msg": "success",
            "data": [
                {"name": "ihep_condor", "display_name": "IHEP HTCondor"},
                {"name": "ihep_slurm", "display_name": "IHEP Slurm"}
            ]
        }
    """
    try:
        clusters = cluster_resolver.list_logical_clusters()
        return ok(clusters)
    except Exception as e:
        logger.error(f"Failed to query clusters: {e}")
        return JSONResponse(content=err("INTERNAL_ERROR", str(e)), status_code=500)


# ========== 端点 3: user_groups ==========


@router.get("/joblens/user_groups")
async def get_user_groups(
    request: Request,
    username: str = Depends(get_username),
    is_admin: bool = Depends(get_is_admin),
    target_username: str = Query(None, description="target_username"),
    cluster_name: str = Query(..., description="逻辑集群名称，如 ihep_condor")
):
    try:
        query_user = username
        if is_admin and target_username:
            query_user = target_username
            groups = _remote_user_groups(query_user)
        else:
            groups = _session_groups(request)
        groups_info = _groups_response(groups, cluster_name)

        return {
            "status": PluginStatus.SUCCESS,
            "msg": f"Get user groups for {query_user} successfully.",
            "data": {
                # 格式: [{"group": "lhaaso", "cluster_name": "ihep_condor"}]
                "userGroups": groups_info
            }
        }
    except ValueError as ve:
        return {"status": "404", "msg": str(ve), "data": []}
    except Exception as e:
        logger.error(f"Query user groups failed.Detail: {str(e)}")
        return {"status": "500", "msg": f"Server error: {e}", "data": []}


# ========== 端点 4: query_services ==========


@router.get("/joblens/query_services")
async def query_joblens_services(
    username: str = Depends(get_username)
):
    try:
        # 提供可配置的 URL，提供配置服务
        service_host = get_registry_host()
        service_port = get_registry_port()
        logger.info(f"query joblens services from service_host {service_host} and service_port {service_port}")
        # 优先取完整 URL 覆盖（反代入口路径带前缀，如 /registry/services）；
        # 未配置时回退 REGISTRY_HOST/PORT 直连拼法。
        service_url = get_registry_services_url() or f"{service_host}:{service_port}/services"
        req = requests.get(service_url)
        ret = json.loads(req.content.decode())
        return {
            "status": "200",
            "msg": "success",
            "data": ret
        }
    except Exception as e:
        return {"status": "500", "msg": f"Err:{str(e)}", "data": None}


# ========== 端点 5: job_opt ==========


@router.post("/joblens/job_opt")
async def joblens_job_opt(
    req: Request
):
    """
    通过 TAP 微服务触发作业 Metrics 采集（幂等安全）。

    请求体：
        {
            "cluster_name": "ihep_condor",
            "jobid": "12345.0",
            "user_groups": ["lhaaso", "juno"]
        }

    幂等性保证：在触发采集前，先通过 tap_check_job_by_cluster 检查作业是否
    已处于监控状态。若已监控，直接返回 already-monitoring 响应，不重复触发
    采集器调用。同一作业的重复请求不会造成 TAP 重复开销。

    并发控制：按 tag 顺序迭代调用，每次只触发一个 tag 的采集，避免无界并发
    gather。collectors 参数在一次调用中覆盖所有采集器类型，无需 per-collector 循环。
    """
    try:
        data = await req.json()
        cluster_name = data["cluster_name"]
        jobid = data["jobId"]
        user_groups = data.get("user_groups", [])
        return collect_service.trigger_collect(cluster_name, jobid, user_groups)
    except Exception as e:
        return {"status": "500", "msg": f"Err:{str(e)}", "data": None}


# ========== 端点 6: monitor_record ==========


@router.post("/joblens/monitor_record")
async def add_joblens_monitor_record(
    req: Request,
    username: str = Depends(get_username),
    is_admin: bool = Depends(get_is_admin),
):
    job_id_for_log = ""
    try:
        data = await req.json()
        jobInfo = data["jobInfo"]
        job_id_for_log = str(jobInfo.get("jobId", ""))
        logger.info(f"The input info is {jobInfo}.")
        result = record_service.add_monitor_record(
            username=username,
            is_admin=is_admin,
            job_info=jobInfo,
            tgt_username=data["tgt_username"],
            cluster_name=data["cluster_name"],
            user_groups_list=data.get("user_groups", []),
        )
        if not result["created"]:
            return {
                "status": PluginStatus.SUCCESS,
                "msg": "Job has been record",
                "data": None
            }
        return {
            "status": PluginStatus.SUCCESS,
            "msg": f"Success!",
            "data": None
        }
    except Exception as e:
        logger.error(f"Failed to add record for {username}'s job:{job_id_for_log},detail:{str(e)}.")
        return {
            "status": "500",
            "msg": "Error: " + str(e),
            "data": None
        }


# ========== 端点 7: is_recorded ==========


@router.get("/joblens/is_recorded")
async def get_job_is_recorded(
    username: str = Depends(get_username),
    job_id: str = Query(..., description="job_id"),
    cluster_name: str = Query(..., description="cluster_name"),
    user_groups: str = Query(None, description="用户组列表，逗号分隔，如 lhaaso,juno")
):
    try:
        records = record_service.is_job_recorded(username, job_id, cluster_name, user_groups)
        if records:
            logger.info(f"Record for job {job_id} exist.")
            return {
                "status": PluginStatus.SUCCESS,
                "msg": f"Record for job {job_id} exist.",
                "data": None
            }
        logger.info(f"No record for job {job_id}.")
        return {
            "status": PluginStatus.NO_RECORD_FOR_JOB,
            "msg": f"No record for job {job_id}",
            "data": None
        }
    except Exception as e:
        logger.error(f"Query record for job {job_id} failed,detail: {str(e)}")
        return {
            "status": PluginStatus.INTERNAL_ERROR,
            "msg": f"ERROR: {str(e)}",
            "data": None
        }


# ========== 端点 8: user_records ==========


@router.get("/joblens/user_records")
async def get_user_monitor_records(
    username: str = Depends(get_username),
    is_admin: bool = Depends(get_is_admin),
    tgt_username: str = Query(None, description="查找用户名"),
    user_groups: str = Query(None, description="用户组列表，逗号分隔，如 lhaaso,juno")
):
    if not username:
        return {
            "status": "400",
            "msg": "Parameter verification failed",
            "data": None
        }
    try:
        records = record_service.get_user_records(
            username, is_admin=is_admin, tgt_username=tgt_username, user_groups=user_groups
        )
        return {
            "status": PluginStatus.SUCCESS,
            "msg": "Success!",
            "data": records
        }
    except Exception as e:
        logger.error(f"Failed to retrieve records for user {username}, detail:{str(e)}")
        return {
            "status": "500",
            "msg": "Internet Error: " + str(e),
            "data": None
        }


# ========== 端点 9: job_is_exist ==========


@router.post("/joblens/job_is_exist")
async def get_job_is_exist(
    req: Request,
    username: str = Depends(get_username),
    is_admin: bool = Depends(get_is_admin),
):
    try:
        json_data = await req.json()
        jobid = json_data["jobId"]
        tgt_username = json_data.get('target_username')
        cluster_name = json_data.get("cluster_name")
        raw_user_groups = json_data.get("user_groups")
        explicit_groups = _string_list(raw_user_groups) if raw_user_groups is not None else None
        user_groups_list = _effective_user_groups(req, username, is_admin, tgt_username, explicit_groups)
        user_groups_str = ",".join(user_groups_list) if user_groups_list else None
        if not cluster_name:
            return {
                "status": "400",
                "msg": "cluster_name is required",
                "data": None
            }
        if is_admin and tgt_username:
            username = tgt_username

        config = cluster_resolver.get_cluster_config(cluster_name)
        if config.type not in ("condor", "slurm"):
            return {
                "status": "500",
                "msg": f"Unsupported cluster type '{config.type}'",
                "data": None
            }
        job_exist = await job_service.job_exists(config, username, jobid, user_groups_list)
        if not job_exist:
            # 作业已停止但是被采集过(从 sqlite 中获取 也可从 es 中获取)
            joblens_db = get_db()
            record_exist = joblens_db.get_record_by_username_and_job_id(
                username, jobid, cluster_name=cluster_name, user_groups=user_groups_str
            )
            if record_exist:
                return {
                    "status": PluginStatus.STOP_BUT_RECORDED,
                    "msg": f"User {username}'s job {jobid} stop but has a record.",
                    "data": record_exist
                }
            return {
                "status": PluginStatus.JOB_NOT_EXIST,
                "msg": f"The user {username} does not have a job named {jobid}",
                "data": None
            }
        logger.debug(f"The user {username} has a job named {jobid}...")
        return {
            "status": "200",
            "msg": "job exist",
            "data": job_exist
        }
    except Exception as e:
        logger.error(f"Failed to get user job: {e}")
        return {
            "status": "500",
            "msg": f"Failed to get user job: {e}",
            "data": None
        }


# ========== 端点 10: job_monitor_data ==========


@router.post("/joblens/job_monitor_data")
async def get_job_monitor_data(
    req: Request,
    username: str = Depends(get_username),
    is_admin: bool = Depends(get_is_admin),
):
    try:
        json_data = await req.json()
        jobid = json_data["jobId"]
        tgt_username = json_data.get("target_username")
        start_time = json_data.get("start_time")
        end_time = json_data.get("end_time")
        cluster_name = json_data.get("cluster_name")
        raw_user_groups = json_data.get("user_groups")
        explicit_groups = _string_list(raw_user_groups) if raw_user_groups is not None else None
        user_groups_list = _effective_user_groups(req, username, is_admin, tgt_username, explicit_groups)
        user_groups_str = ",".join(user_groups_list) if user_groups_list else None
        if is_admin and tgt_username:
            username = tgt_username
        sections = json_data.get("sections")  # 可选：按 section 过滤
        interval = json_data.get("interval")  # 可选：时序聚合间隔
        since = json_data.get("since")        # Task 7：delta 增量起点
        cursor = json_data.get("cursor")      # Task 7：分页游标
        limit = json_data.get("limit")        # Task 7：单次数据上限

        if not start_time:
            return {
                "status": "400",
                "msg": "start_time is required",
                "data": None,
            }

        config = cluster_resolver.get_cluster_config(cluster_name)

        if not await job_service.job_visible_to_user(config, username, jobid, cluster_name, user_groups_list, user_groups_str):
            return {
                "status": "403",
                "msg": f"User {username} is not authorized to query job {jobid}",
                "data": None,
            }

        return await monitor_service.get_monitor_data(
            config=config,
            cluster_name=cluster_name,
            jobid=jobid,
            start_time=start_time,
            end_time=end_time,
            sections=sections,
            interval=interval,
            since=since,
            cursor=cursor,
            limit=limit,
            user_groups_list=user_groups_list,
        )

    except Exception as e:
        logger.error(str(e))
        return {
            "status": "500",
            "msg": f"Failed to get job monitor data: {e}",
            "data": None,
        }


# ========== 端点 11: job_is_monitoring ==========


@router.post("/joblens/job_is_monitoring")
async def job_is_monitoring(
    req: Request,
    username: str = Depends(get_username),
):
    try:
        json_data = await req.json()
        job_id = json_data["jobId"]
        cluster_name = json_data.get("cluster_name")
        user_groups = json_data.get("user_groups")

        config = cluster_resolver.get_cluster_config(cluster_name)
        tap_resp = tap_check_job_by_cluster(
            config=config,
            job=job_id,
            user_groups=user_groups,
            cluster_name=cluster_name
        )

        if tap_resp.get("code") != 0:
            return {
                "status": "200",
                "msg": "get job monitor",
                "data": {
                    "is_monitoring": False,
                    "time_diff": None,
                },
            }

        data = tap_resp.get("data", {})
        is_monitoring = data.get("exists", False)
        time_info = data.get("time", {})
        duration_sec = time_info.get("duration_sec", None)

        return {
            "status": "200",
            "msg": "get job monitor",
            "data": {
                "is_monitoring": is_monitoring,
                "time_diff": duration_sec,
            },
        }
    except Exception as e:
        logger.error(str(e))
        return {
            "status": "500",
            "msg": f"Failed to check job is monitoring: {e}",
            "data": None,
        }


# ========== 端点 12: health ==========


@router.get("/joblens/health")
async def check_health():
    """健康检查（转发到 TAP）。"""
    try:
        tap_resp = tap_health()
        return ok(tap_resp.get("data"))
    except Exception as e:
        return JSONResponse(
            content=err("INTERNAL_ERROR", f"health check failed: {e}"),
            status_code=500,
        )


# ========== 端点 13: es_health ==========


@router.get("/joblens/es_health")
async def es_health():
    """ES 连接状态检查（通过 TAP ready 探针）。"""
    try:
        tap_resp = tap_ready()
        if tap_resp.get("code") == 0:
            return ok(tap_resp.get("data"))
        return JSONResponse(
            content=err("UPSTREAM_ERROR", str(tap_resp.get("message", "not ready"))),
            status_code=502,
        )
    except Exception as e:
        return JSONResponse(content=err("INTERNAL_ERROR", str(e)), status_code=500)


# ========== 端点 14 (新增): ready ==========


@router.get("/joblens/ready")
async def ready():
    """就绪探针（用于 Kubernetes readiness probe）。"""
    return ok(None)
