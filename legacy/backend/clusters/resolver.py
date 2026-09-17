"""
集群配置解析器（独立版，无 FastINK 依赖）。

从外部 API 获取集群 scheme 列表，与本地 CLUSTER_MAPPINGS 配置合并构建 ClusterConfig。
"""
from __future__ import annotations

import os
import time
import logging
from collections.abc import Mapping
from dataclasses import dataclass, field
from typing import ClassVar, cast

import requests
from pydantic import BaseModel, ConfigDict, Field

from ..config import (
    get_cluster_mappings,
    get_hidden_clusters,
    get_joblens_service_host,
    get_joblens_service_port,
    get_package_dir,
)

logger = logging.getLogger(__name__)

_schemes_cache: list[ClusterScheme] | None = None
_schemes_cache_time: float = 0.0
_schemes_cache_ttl: int = 30


class ClusterNotFoundError(ValueError):
    """请求的集群不存在、被隐藏或已禁用（对调用方不可查）。"""


@dataclass
class ClusterConfig:
    """集群配置数据类。"""
    name: str
    display_name: str
    type: str
    tags: list[str]
    group_schedd_map: dict[str, str] = field(default_factory=dict)
    pool: str | None = None
    slurm_conf: str | None = None
    fallback_schedd: str | None = None


class ClusterScheme(BaseModel):
    """外部可视化查询用的集群 scheme（精简版）。"""
    cluster_name: str
    cluster_type: str
    tags: list[str] = Field(default_factory=list)
    alias: str = ""
    enabled: bool = True
    extra: dict[str, object] = Field(default_factory=dict)
    missing_fields: list[str] = Field(default_factory=list)

    model_config: ClassVar[ConfigDict] = ConfigDict(
        json_schema_extra={
            "example": {
                "cluster_name": "my-condor-cluster",
                "cluster_type": "condor",
                "tags": ["tag-schedd-1"],
                "alias": "生产集群",
                "enabled": True,
                "extra": {},
            }
        }
    )


class ClusterSchemeResponse(BaseModel):
    """集群 scheme 列表响应。"""
    clusters: list[ClusterScheme]
    total: int = Field(..., description="集群总数")


def _fetch_cluster_schemes(use_cache: bool = True) -> list[ClusterScheme]:
    """从外部 API 获取集群 scheme 列表，支持 TTL 缓存（默认 30 秒）。

    Args:
        use_cache: 是否使用缓存，默认 True。设为 False 时强制重新请求 API。

    Returns:
        ClusterScheme 对象列表。

    Raises:
        requests.RequestException: API 请求失败时抛出。
    """
    global _schemes_cache, _schemes_cache_time

    if use_cache and _schemes_cache is not None:
        if time.time() - _schemes_cache_time < _schemes_cache_ttl:
            logger.debug("Cluster schemes cache hit: age=%.2fs", time.time() - _schemes_cache_time)
            return _schemes_cache

    service_host = get_joblens_service_host()
    service_port = get_joblens_service_port()
    url = f"{service_host}:{service_port}/api/clusters/scheme"
    logger.info("Fetching cluster schemes from API: url=%s", url)
    resp = requests.get(url, timeout=10)
    resp.raise_for_status()
    data = cast(dict[str, object], cast(object, resp.json()))
    raw_clusters = data.get("clusters", [])
    clusters = cast(list[object], raw_clusters) if isinstance(raw_clusters, list) else []
    schemes = [ClusterScheme.model_validate(item) for item in clusters if isinstance(item, dict)]

    # 隐藏集群（JOBLENS_HIDDEN_CLUSTERS）在缓存前统一过滤：
    # 列表查询（list_logical_clusters）与单集群查询（get_cluster_config）共用本入口，
    # 过滤后单集群查询会自然走 "Cluster not found" 分支。
    hidden = get_hidden_clusters()
    if hidden:
        schemes = [s for s in schemes if s.cluster_name not in hidden and s.alias not in hidden]
        logger.info("Hidden clusters filtered: hidden=%s remaining=%s", sorted(hidden), len(schemes))

    _schemes_cache = schemes
    _schemes_cache_time = time.time()
    logger.info("Cluster schemes fetched from API: count=%s", len(schemes))

    return schemes


def invalidate_schemes_cache() -> None:
    """强制清除集群 scheme 缓存，下次调用 _fetch_cluster_schemes 将重新请求 API。"""
    global _schemes_cache, _schemes_cache_time
    _schemes_cache = None
    _schemes_cache_time = 0.0


def get_cluster_config(name: str) -> ClusterConfig:
    """从外部 API + config 合并构建 ClusterConfig。

    API 提供核心数据（type/tags/display_name），CLUSTER_MAPPINGS 提供补充配置（pool/schedd_map/slurm_conf）。
    支持按 cluster_name 或 alias 传入。
    """
    logger.debug("Resolving cluster config: name=%s", name)
    # 阶段1: 从 API 获取集群核心数据（同时匹配 cluster_name 和 alias）
    schemes = _fetch_cluster_schemes()
    scheme = next(
        (s for s in schemes if s.cluster_name == name or (s.alias and s.alias == name)),
        None
    )
    if not scheme:
        available = [
            f"{s.cluster_name}" + (f" (alias: {s.alias})" if s.alias else "")
            for s in schemes
        ]
        logger.error("Cluster not found in API: name=%s available_count=%s", name, len(available))
        raise ClusterNotFoundError(
            f"Cluster '{name}' not found in API. Available: {available}"
        )

    # 始终用 cluster_name 查找 CLUSTER_MAPPINGS 补充配置
    cluster_name = scheme.cluster_name

    if not scheme.enabled:
        logger.error("Cluster is disabled in API: name=%s", cluster_name)
        raise ClusterNotFoundError(f"Cluster '{cluster_name}' is disabled in API")

    # 阶段2: 从 CLUSTER_MAPPINGS 获取补充配置
    mappings = get_cluster_mappings()
    extra_cfg_value = mappings.get(cluster_name)
    extra_cfg: Mapping[str, object] | None = (
        cast(Mapping[str, object], extra_cfg_value) if isinstance(extra_cfg_value, dict) else None
    )
    if not extra_cfg:
        logger.warning(
            "集群 '%s' 在 CLUSTER_MAPPINGS 中无对应条目，将使用部分配置（缺失 pool/group_schedd_map/slurm_conf）",
            cluster_name,
        )
        extra_cfg = cast(Mapping[str, object], {})

    # 阶段3: 合并与校验
    cluster_type = scheme.cluster_type
    pool_value = extra_cfg.get("pool")
    pool = pool_value if isinstance(pool_value, str) else None
    group_schedd_map_value = extra_cfg.get("group_schedd_map", {})
    group_schedd_map = (
        {str(key): str(value) for key, value in cast(Mapping[object, object], group_schedd_map_value).items()}
        if isinstance(group_schedd_map_value, dict)
        else {}
    )
    slurm_conf_value = extra_cfg.get("slurm_conf")
    slurm_conf = slurm_conf_value if isinstance(slurm_conf_value, str) else None
    # 相对路径 → 基于包根目录的绝对路径
    if slurm_conf and not os.path.isabs(slurm_conf):
        slurm_conf = os.path.join(get_package_dir(), slurm_conf)
    fallback_schedd_value = extra_cfg.get("fallback_schedd")
    fallback_schedd = fallback_schedd_value if isinstance(fallback_schedd_value, str) else None

    if cluster_type == "condor":
        if not pool:
            logger.warning(f"condor 集群 '{cluster_name}' 缺少 'pool' 配置（CLUSTER_MAPPINGS）")
        if not group_schedd_map:
            logger.warning(f"condor 集群 '{cluster_name}' 缺少 'group_schedd_map' 配置（CLUSTER_MAPPINGS）")
    elif cluster_type == "slurm":
        if not slurm_conf:
            logger.warning(f"slurm 集群 '{cluster_name}' 缺少 'slurm_conf' 配置（CLUSTER_MAPPINGS）")
    else:
        raise ValueError(f"集群 '{cluster_name}' 的 API cluster_type '{cluster_type}' 无效，期望 condor 或 slurm")

    logger.info("Cluster config resolved: name=%s type=%s tags=%s", cluster_name, cluster_type, len(scheme.tags))
    return ClusterConfig(
        name=cluster_name,
        display_name=scheme.alias or scheme.cluster_name,
        type=cluster_type,
        tags=list(scheme.tags),
        group_schedd_map=group_schedd_map,
        pool=pool,
        slurm_conf=slurm_conf,
        fallback_schedd=fallback_schedd,
    )


def validate_cluster_mappings() -> None:
    logger.info("Validating cluster mappings")
    schemes = _fetch_cluster_schemes(use_cache=False)
    mappings = get_cluster_mappings()
    errors: list[str] = []

    if not mappings:
        errors.append("CLUSTER_MAPPINGS 为空，请配置 CLUSTER_MAPPINGS_FILE 或 CLUSTER_MAPPINGS")
        logger.error("CLUSTER_MAPPINGS is empty")

    for scheme in schemes:
        if not scheme.enabled:
            continue

        cluster_name = scheme.cluster_name
        extra_cfg_value = mappings.get(cluster_name)
        if not isinstance(extra_cfg_value, dict):
            errors.append(f"集群 '{cluster_name}' 在 CLUSTER_MAPPINGS 中无对应条目")
            continue
        extra_cfg = cast(Mapping[object, object], extra_cfg_value)

        cluster_type = scheme.cluster_type
        if cluster_type == "condor":
            pool = extra_cfg.get("pool")
            group_schedd_map = extra_cfg.get("group_schedd_map")
            fallback_schedd = extra_cfg.get("fallback_schedd")
            if not isinstance(pool, str) or not pool.strip():
                errors.append(f"condor 集群 '{cluster_name}' 缺少 'pool' 配置")
            has_group_schedd_map = isinstance(group_schedd_map, dict) and bool(cast(Mapping[object, object], group_schedd_map))
            has_fallback_schedd = isinstance(fallback_schedd, str) and bool(fallback_schedd.strip())
            if not has_group_schedd_map and not has_fallback_schedd:
                errors.append(f"condor 集群 '{cluster_name}' 缺少 'group_schedd_map' 或 'fallback_schedd' 配置")
        elif cluster_type == "slurm":
            slurm_conf = extra_cfg.get("slurm_conf")
            if not isinstance(slurm_conf, str) or not slurm_conf.strip():
                errors.append(f"slurm 集群 '{cluster_name}' 缺少 'slurm_conf' 配置")
        else:
            errors.append(f"集群 '{cluster_name}' 的 API cluster_type '{cluster_type}' 无效，期望 condor 或 slurm")

    if errors:
        details = "; ".join(errors)
        logger.error("Cluster mappings validation failed: errors=%s", len(errors))
        raise RuntimeError(f"集群映射配置校验失败: {details}")

    enabled_count = len([s for s in schemes if s.enabled])
    logger.info("Cluster mappings validation passed: enabled_clusters=%s", enabled_count)


def resolve_tags(config: ClusterConfig, user_groups: list[str] | None = None) -> list[str]:
    """根据集群配置和用户组解析实际使用的 tag 列表。

    对于 condor 集群，按用户组匹配 group_schedd_map 获取对应的 schedd；
    对于 slurm 集群，直接返回所有 tags。
    """
    if config.type == "slurm":
        return list(config.tags)

    # condor 集群：无用户组或无组映射时，优先用 fallback_schedd
    if not user_groups or not config.group_schedd_map:
        if config.fallback_schedd:
            return [config.fallback_schedd]
        return list(config.tags)

    matched: set[str] = set()
    for group in user_groups:
        schedd = config.group_schedd_map.get(group)
        if schedd:
            matched.add(schedd)

    if matched:
        return list(matched)

    # 用户组全不匹配，回退到 fallback_schedd 或全部 tags
    if config.fallback_schedd:
        logger.warning(
            "用户组 %s 未匹配到任何 schedd，回退使用 fallback_schedd: %s",
            user_groups,
            config.fallback_schedd,
        )
        return [config.fallback_schedd]
    return list(config.tags)


def prepare_slurm_env(config: ClusterConfig) -> dict[str, str]:
    """构建 Slurm 命令执行环境变量（注入 SLURM_CONF）。"""
    env = os.environ.copy()
    if config.slurm_conf:
        env["SLURM_CONF"] = config.slurm_conf
    return env


def infer_cluster_type(tag: str) -> str:
    """推断物理集群 tag 的类型（保留给 registry_client 使用）。"""
    if "@" in tag or "schedd" in tag.lower():
        return "htcondor"
    return "slurm"


def list_logical_clusters() -> list[dict[str, object]]:
    schemes = _fetch_cluster_schemes()
    return [
        {
            "name": s.cluster_name,
            "display_name": s.alias or s.cluster_name,
            "type": s.cluster_type,
            "tags": s.tags,
        }
        for s in schemes
        if s.enabled
    ]
