"""用户组解析服务。

从 session / 外部 HTTP / Linux 命令解析用户组，并按 admin 权限计算有效用户组
（防止非 admin 跨组路由越权 CWE-639）。被多个端点共享。
"""
from __future__ import annotations

import logging
import subprocess
from collections.abc import Sequence
from typing import cast

import requests
from fastapi import Request

from ..auth.state import get_user_from_request
from ..config import (
    get_auth_service_secret,
    get_auth_user_groups_command,
    get_auth_user_groups_source,
    get_auth_user_groups_url,
)

logger = logging.getLogger(__name__)


def _string_list(value: object) -> list[str]:
    if isinstance(value, str):
        return [value]
    if isinstance(value, Sequence):
        values: list[str] = []
        for item in value:
            if isinstance(item, str):
                values.append(item)
            elif isinstance(item, (int, float, bool)):
                values.append(str(item))
        return values
    return []


def _parse_group_param(value: str | None) -> list[str] | None:
    if not value:
        return None
    return [item.strip() for item in value.split(",") if item.strip()]


def _dedupe_groups(groups: list[str]) -> list[str]:
    seen: set[str] = set()
    result: list[str] = []
    for group in groups:
        group_name = group.strip()
        if group_name and group_name not in seen:
            seen.add(group_name)
            result.append(group_name)
    return result


def _groups_response(groups: list[str], cluster_name: str) -> list[dict[str, str]]:
    return [{"group": group, "cluster_name": cluster_name} for group in groups]


def _session_groups(request: Request) -> list[str]:
    user = get_user_from_request(request)
    return list(user.groups) if user else []


def _http_user_groups(username: str) -> list[str]:
    url = get_auth_user_groups_url()
    service_secret = get_auth_service_secret()
    if not url or not service_secret:
        raise RuntimeError("External user group query configuration is missing")
    response = requests.post(
        url,
        json={"username": username, "service_secret": service_secret},
        headers={"X-FastINK-Service-Secret": service_secret},
        timeout=10,
        verify=False,
    )
    response.raise_for_status()
    payload = cast(dict[str, object], response.json())
    if str(payload.get("status", "S00")) != "S00":
        raise RuntimeError(str(payload.get("msg", "User group query failed")))
    data_value = payload.get("data", {})
    data = cast(dict[str, object], data_value) if isinstance(data_value, dict) else {}
    return _dedupe_groups(_string_list(data.get("groups", [])))


def _linux_user_groups(username: str) -> list[str]:
    import time
    command = [part.format(username=username) for part in get_auth_user_groups_command()]
    start_time = time.perf_counter()
    result = subprocess.run(
        command,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=10,
        check=False,
    )
    duration_ms = round((time.perf_counter() - start_time) * 1000, 2)
    if result.returncode != 0:
        detail = result.stderr.strip() or result.stdout.strip() or "Linux user group query failed"
        logger.error("Linux user groups query failed: username=%s exit_code=%s duration_ms=%s stderr=%s",
                     username, result.returncode, duration_ms, detail[:200])
        raise RuntimeError(detail)
    groups = _dedupe_groups(result.stdout.split())
    logger.debug("Linux user groups query succeeded: username=%s groups=%s duration_ms=%s",
                 username, len(groups), duration_ms)
    return groups


def _remote_user_groups(username: str) -> list[str]:
    source = get_auth_user_groups_source()
    if source == "linux":
        return _linux_user_groups(username)
    return _http_user_groups(username)


def _effective_user_groups(
    request: Request,
    username: str,
    is_admin: bool,
    target_username: str | None,
    explicit_groups: list[str] | None,
) -> list[str]:
    # 只有 admin 可以用 explicit_groups 覆盖；非 admin 忽略以防止跨组路由越权（CWE-639）
    if is_admin and explicit_groups is not None:
        return explicit_groups
    if is_admin and target_username and target_username != username:
        return _remote_user_groups(target_username)
    return _session_groups(request)
