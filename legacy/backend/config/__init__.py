"""
JobLens 配置模块（独立版，基于环境变量，无 FastINK 依赖）。

替代 legacy 中所有 get_config() / get_cluster_mappings() / get_package_dir() 调用。
"""
import json
import logging
import os
import shlex
from collections.abc import Mapping
from typing import cast

import yaml


logger = logging.getLogger(__name__)


VALID_AUTH_MODES = {"disabled", "dev", "external_ticket", "legacy_compat", "oidc", "passwd"}
VALID_AUTH_USER_GROUPS_SOURCES = {"http", "linux"}


def get_auth_mode() -> str:
    mode = os.environ.get("JOBLENS_AUTH_MODE", "disabled").strip().lower()
    if mode not in VALID_AUTH_MODES:
        logger.error("JOBLENS_AUTH_MODE validation failed: mode=%s", mode)
        raise RuntimeError(
            "JOBLENS_AUTH_MODE 必须是 disabled、dev、external_ticket、legacy_compat、oidc 或 passwd"
        )
    logger.debug("get_auth_mode resolved: mode=%s", mode)
    return mode


def is_auth_disabled() -> bool:
    return get_auth_mode() in {"disabled", "dev"}


def get_auth_public_base_url() -> str:
    return os.environ.get("JOBLENS_AUTH_PUBLIC_BASE_URL", "http://localhost:8000").rstrip("/")


def get_frontend_public_base_url() -> str:
    return os.environ.get("JOBLENS_FRONTEND_PUBLIC_BASE_URL", "").rstrip("/")


def get_auth_launch_url_template() -> str:
    return os.environ.get("JOBLENS_AUTH_LAUNCH_URL_TEMPLATE", "").strip()


def get_auth_exchange_url() -> str:
    return os.environ.get("JOBLENS_AUTH_EXCHANGE_URL", "").strip()


def get_auth_user_groups_url() -> str:
    return os.environ.get("JOBLENS_AUTH_USER_GROUPS_URL", "").strip()


def get_auth_user_groups_source() -> str:
    source = os.environ.get("JOBLENS_AUTH_USER_GROUPS_SOURCE", "http").strip().lower()
    if source not in VALID_AUTH_USER_GROUPS_SOURCES:
        logger.error("JOBLENS_AUTH_USER_GROUPS_SOURCE validation failed: source=%s", source)
        raise RuntimeError("JOBLENS_AUTH_USER_GROUPS_SOURCE 必须是 http 或 linux")
    logger.debug("get_auth_user_groups_source resolved: source=%s", source)
    return source


def get_auth_user_groups_command() -> list[str]:
    raw_command = os.environ.get("JOBLENS_AUTH_USER_GROUPS_COMMAND", "id -Gn -- {username}").strip()
    if not raw_command:
        logger.error("JOBLENS_AUTH_USER_GROUPS_COMMAND is empty")
        raise RuntimeError("JOBLENS_AUTH_USER_GROUPS_COMMAND 不能为空")
    logger.debug("get_auth_user_groups_command resolved: command_template=%s", raw_command)
    return shlex.split(raw_command)


def get_auth_service_name() -> str:
    return os.environ.get("JOBLENS_AUTH_SERVICE_NAME", "joblens").strip()


def get_auth_service_secret() -> str:
    return os.environ.get("JOBLENS_AUTH_SERVICE_SECRET", "").strip()


def get_auth_redirect_param_name() -> str:
    return os.environ.get("JOBLENS_AUTH_REDIRECT_PARAM_NAME", "redirect").strip() or "redirect"


def get_auth_cookie_secure() -> bool:
    # 默认 true：session cookie 使用 __Host- 前缀，要求 Secure；
    # 本地 HTTP 开发需显式设为 false（并相应移除 __Host- 前缀，见 auth_state 模块）。
    return os.environ.get("JOBLENS_AUTH_COOKIE_SECURE", "true").strip().lower() in {"1", "true", "yes"}


def get_auth_session_ttl_seconds() -> int:
    return int(os.environ.get("JOBLENS_AUTH_SESSION_TTL_SECONDS", "28800"))


def get_auth_oidc_settings() -> dict[str, object]:
    """OIDC client 配置（oidc 模式：issuer/client_id/redirect_uri 必填，其余有默认值）。

    public client + PKCE，不管理 client_secret；admin 权限由 groups claim
    与 JOBLENS_AUTH_OIDC_ADMIN_GROUPS 求交集决定。
    """
    admin_groups_raw = os.environ.get("JOBLENS_AUTH_OIDC_ADMIN_GROUPS", "[]").strip()
    try:
        admin_groups = json.loads(admin_groups_raw)
        if not isinstance(admin_groups, list):
            raise ValueError("not a list")
    except (json.JSONDecodeError, ValueError):
        logger.error("JOBLENS_AUTH_OIDC_ADMIN_GROUPS 不是合法 JSON 数组: %s", admin_groups_raw)
        raise RuntimeError("JOBLENS_AUTH_OIDC_ADMIN_GROUPS 必须是 JSON 数组字符串")
    return {
        "issuer": os.environ.get("JOBLENS_AUTH_OIDC_ISSUER", "").strip().rstrip("/"),
        "client_id": os.environ.get("JOBLENS_AUTH_OIDC_CLIENT_ID", "").strip(),
        "redirect_uri": os.environ.get("JOBLENS_AUTH_OIDC_REDIRECT_URI", "").strip(),
        "scopes": os.environ.get("JOBLENS_AUTH_OIDC_SCOPES", "openid profile").strip(),
        "admin_groups": [str(g) for g in admin_groups],
        "timeout": int(os.environ.get("JOBLENS_AUTH_OIDC_TIMEOUT", "10")),
        "tls_verify": os.environ.get("JOBLENS_AUTH_OIDC_TLS_VERIFY", "true").strip().lower()
        in {"1", "true", "yes"},
    }


def get_admin_password() -> str:
    """passwd 模式初始管理员密码（仅首次建号使用；之后以库内哈希为准）。"""
    return os.environ.get("JOBLENS_ADMIN_PASSWORD", "").strip()


def get_tap_base_url() -> str:
    """获取 TAP 服务 base_url。"""
    return os.environ.get("TAP_BASE_URL", "http://192.168.82.46:8080").rstrip("/")


def get_tap_timeout() -> int:
    """获取 TAP 请求超时时间（秒）。"""
    return int(os.environ.get("TAP_TIMEOUT", "10"))


def _get_positive_int_env(env_name: str, default_value: str) -> int:
    raw_value = os.environ.get(env_name, default_value).strip()
    try:
        parsed_value = int(raw_value)
    except ValueError as exc:
        logger.error("%s validation failed: value=%s", env_name, raw_value)
        raise RuntimeError(f"{env_name} 必须是正整数") from exc
    if parsed_value <= 0:
        logger.error("%s validation failed: value=%s", env_name, raw_value)
        raise RuntimeError(f"{env_name} 必须是正整数")
    return parsed_value


def get_share_ttl_hours() -> int:
    return _get_positive_int_env("JOBLENS_SHARE_TTL_HOURS", "168")


def get_agent_token_ttl_hours() -> int:
    return _get_positive_int_env("JOBLENS_AGENT_TOKEN_TTL_HOURS", "720")


def get_public_base_url() -> str:
    public_base_url = os.environ.get(
        "JOBLENS_PUBLIC_BASE_URL",
        os.environ.get("JOBLENS_FRONTEND_PUBLIC_BASE_URL", ""),
    )
    return public_base_url.rstrip("/")


def get_registry_host() -> str:
    """获取 Registry 服务主机地址。"""
    return os.environ.get("REGISTRY_HOST", "http://192.168.82.47")


def get_registry_port() -> str:
    """获取 Registry 服务端口。"""
    return os.environ.get("REGISTRY_PORT", "8080")


def get_registry_services_url() -> str:
    """获取 registry 服务列表完整 URL（可选覆盖）。

    未配置时由 REGISTRY_HOST/REGISTRY_PORT 拼接 /services（直连 registry 形态）。
    经 nginx 等反代入口访问时路径带前缀（如 http://<host>/registry/services），需配置本项。
    """
    return os.environ.get("REGISTRY_SERVICES_URL", "").strip().rstrip("/")


def get_joblens_service_host() -> str:
    """获取 JobLens 服务主机地址。"""
    return os.environ.get("JOBLENS_SERVICE_HOST", "http://192.168.82.47")


def get_joblens_service_port() -> str:
    """获取 JobLens 服务端口。"""
    return os.environ.get("JOBLENS_SERVICE_PORT", "8000")


def get_db_path() -> str:
    """获取 SQLite 数据库文件路径。"""
    return os.environ.get("DB_PATH", "/var/lib/fastink/joblens.db")


def get_cluster_mappings() -> dict[str, object]:
    path = os.environ.get("CLUSTER_MAPPINGS_FILE", "").strip()
    if path:
        logger.debug("Loading cluster mappings from file: path=%s", path)
        with open(path, encoding="utf-8") as file:
            parsed = cast(object, yaml.safe_load(file) or {})
        if not isinstance(parsed, dict):
            logger.error("CLUSTER_MAPPINGS_FILE content is not a YAML mapping: path=%s", path)
            raise RuntimeError("CLUSTER_MAPPINGS_FILE 内容必须是 YAML mapping")
        mapping = cast(Mapping[object, object], parsed)
        result = {str(key): value for key, value in mapping.items()}
        logger.info("Loaded cluster mappings from file: path=%s, count=%s", path, len(result))
        return result

    raw = os.environ.get("CLUSTER_MAPPINGS", "{}")
    logger.debug("Loading cluster mappings from env var: CLUSTER_MAPPINGS length=%s", len(raw))
    try:
        parsed = cast(object, json.loads(raw))
        if not isinstance(parsed, dict):
            logger.warning("CLUSTER_MAPPINGS is not a dict, returning empty")
            return {}
        mapping = cast(dict[object, object], parsed)
        result: dict[str, object] = {}
        for key, value in mapping.items():
            result[str(key)] = value
        logger.info("Loaded cluster mappings from env var: count=%s", len(result))
        return result
    except json.JSONDecodeError as exc:
        logger.error("CLUSTER_MAPPINGS JSON parse failed: error=%s", exc)
        raise RuntimeError(f"CLUSTER_MAPPINGS 必须是合法 JSON: {exc}") from exc


def get_hidden_clusters() -> set[str]:
    """获取对前台隐藏的集群名（JOBLENS_HIDDEN_CLUSTERS，逗号分隔）。

    用于屏蔽不应在可视化层出现的集群（如测试集群）。
    名单同时匹配 cluster_name 与 alias，集群列表查询与单集群查询均生效。
    """
    raw = os.environ.get("JOBLENS_HIDDEN_CLUSTERS", "")
    return {item.strip() for item in raw.split(",") if item.strip()}


def get_package_dir() -> str:
    """获取包根目录（用于相对路径解析）。"""
    return os.environ.get("PACKAGE_DIR", os.getcwd())


def get_condor_backend() -> str:
    """获取 Condor 后端类型（restd 默认，或 command），无效值降级为 command。"""
    val = os.environ.get("JOBLENS_CONDOR_BACKEND", "restd").strip().lower()
    if val not in {"command", "restd"}:
        logger.warning("JOBLENS_CONDOR_BACKEND 无效值 '%s'，降级使用 command", val)
        return "command"
    logger.debug("get_condor_backend resolved: backend=%s", val)
    return val


def get_htcondor_restd_base_url() -> str:
    """获取 htcondor-restd 服务 base URL。"""
    return os.environ.get("HTCONDOR_RESTD_BASE_URL", "http://htcondor-restd:9680").rstrip("/")


def get_slurm_backend() -> str:
    """获取 Slurm 后端类型（restd 默认，或 command），无效值降级为 command。"""
    val = os.environ.get("JOBLENS_SLURM_BACKEND", "restd").strip().lower()
    if val not in {"command", "restd"}:
        logger.warning("JOBLENS_SLURM_BACKEND 无效值 '%s'，降级使用 command", val)
        return "command"
    logger.debug("get_slurm_backend resolved: backend=%s", val)
    return val


def get_slurm_restd_base_url() -> str:
    """获取 slurmrestd (或只读网关) 服务 base URL。"""
    return os.environ.get("SLURM_RESTD_BASE_URL", "http://slurm-restd:8080").rstrip("/")


def get_job_query_cache_ttl() -> int:
    """JobList 服务端查询缓存 TTL（秒）。默认 20，<=0 表示禁用缓存。"""
    try:
        return int(os.environ.get("JOBLENS_JOB_QUERY_CACHE_TTL", "20"))
    except ValueError:
        logger.warning("JOBLENS_JOB_QUERY_CACHE_TTL 非法，回退默认 20")
        return 20


def get_visibility_cache_ttl() -> int:
    """作业可见性正结果缓存 TTL（秒）。默认 30，<=0 表示禁用缓存。

    仅缓存「调度器中存在」的正结果（负结果另有独立的短 TTL，见
    ``services.job_query.VisibilityCache``），用于避免同一作业的详情流
    反复同步等待 RESTD 往返（实测 ~640 ms/请求）。
    """
    try:
        return int(os.environ.get("JOBLENS_VISIBILITY_CACHE_TTL", "30"))
    except ValueError:
        logger.warning("JOBLENS_VISIBILITY_CACHE_TTL 非法，回退默认 30")
        return 30


def validate_auth_config() -> None:
    """启动时校验认证配置，防止生产环境误用不安全模式。

    校验规则：
    - disabled 模式绑定非 localhost → 拒绝启动（无任何认证，生产裸奔防护）
    - dev 模式 → 允许绑定到任意地址（内网测试环境），但打印醒目警告
    - external_ticket / legacy_compat 模式 → 强制 SERVICE_SECRET / EXCHANGE_URL /
      LAUNCH_URL_TEMPLATE 非空，且 COOKIE_SECURE=true（__Host- 前缀要求）
    - oidc 模式 → 强制 ISSUER / CLIENT_ID / REDIRECT_URI 非空，COOKIE_SECURE=true
    - passwd 模式 → COOKIE_SECURE=true；ADMIN_PASSWORD 未配置时告警（首次启动随机生成）
    """
    mode = get_auth_mode()
    if mode == "disabled":
        # disabled 模式无任何认证且 is_admin=False，严禁暴露到非 localhost
        host = os.environ.get("HOST", "0.0.0.0").strip()
        if host not in {"127.0.0.1", "localhost", ""}:
            raise RuntimeError(
                f"JOBLENS_AUTH_MODE=disabled 禁止绑定到 {host}（非 localhost）；"
                "disabled 模式无任何认证，生产环境必须使用 external_ticket 模式并配置 SERVICE_SECRET/EXCHANGE_URL"
            )
        return

    if mode == "dev":
        # dev 模式以管理员身份放行所有请求，允许绑定到非 localhost（内网测试环境）
        host = os.environ.get("HOST", "0.0.0.0").strip()
        logger.warning(
            "JOBLENS_AUTH_MODE=dev 以管理员身份放行所有请求，"
            "绑定地址=%s — 仅限受控内网测试环境，切勿暴露到公网！",
            host or "0.0.0.0",
        )
        return

    if mode == "oidc":
        settings = get_auth_oidc_settings()
        missing = [k for k in ("issuer", "client_id", "redirect_uri") if not settings[k]]
        if missing:
            raise RuntimeError(
                f"oidc 模式缺少必填配置: {','.join('JOBLENS_AUTH_OIDC_' + k.upper() for k in missing)}"
            )
        if not get_auth_cookie_secure():
            raise RuntimeError(
                "oidc 模式要求 JOBLENS_AUTH_COOKIE_SECURE=true（session cookie 使用 __Host- 前缀，要求 Secure）"
            )
        return

    if mode == "passwd":
        if not get_auth_cookie_secure():
            raise RuntimeError(
                "passwd 模式要求 JOBLENS_AUTH_COOKIE_SECURE=true（session cookie 使用 __Host- 前缀，要求 Secure）"
            )
        if not get_admin_password():
            logger.warning(
                "JOBLENS_ADMIN_PASSWORD 未配置：首次启动将生成随机管理员密码并打印到日志（仅一次）"
            )
        return

    # external_ticket / legacy_compat 模式：强制完整配置
    if not get_auth_service_secret():
        raise RuntimeError("JOBLENS_AUTH_SERVICE_SECRET 不能为空（external_ticket/legacy_compat 模式必填）")
    if not get_auth_exchange_url():
        raise RuntimeError("JOBLENS_AUTH_EXCHANGE_URL 不能为空（external_ticket/legacy_compat 模式必填）")
    if not get_auth_launch_url_template():
        raise RuntimeError("JOBLENS_AUTH_LAUNCH_URL_TEMPLATE 不能为空（external_ticket/legacy_compat 模式必填）")
    if not get_auth_cookie_secure():
        raise RuntimeError(
            "JOBLENS_AUTH_COOKIE_SECURE 必须为 true（session cookie 使用 __Host- 前缀，要求 Secure）"
        )
    logger.info("Auth config validated: mode=%s", mode)
