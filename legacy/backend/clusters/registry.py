"""
Registry 客户端（独立版，无 FastINK 依赖）。

从 Registry 服务查询集群 tag 列表和物理集群信息。
"""
import logging
import time
from typing import Dict, List, Optional

import requests

from . import resolver as cluster_resolver
from ..config import get_registry_host, get_registry_port

logger = logging.getLogger(__name__)

_REGISTRY_CACHE: Optional[List[Dict[str, str]]] = None
_REGISTRY_CACHE_TIME: float = 0.0
_REGISTRY_CACHE_TTL: int = 30  # 秒

_TAGS_CACHE: Optional[List[str]] = None
_TAGS_CACHE_TIME: float = 0.0
_TAGS_CACHE_TTL: int = 30  # 秒


def _get_registry_url() -> str:
    """构建 Registry 服务地址。"""
    host = get_registry_host()
    port = get_registry_port()
    return f"{host}:{port}/service/clusters"


def _parse_tags(response_data) -> List[str]:
    """
    兼容解析 Registry 返回数据。
    支持格式：
      - {"tags": [...]}
      - {"clusters": [...]}
      - [...]  (纯列表)
    """
    if isinstance(response_data, list):
        return response_data
    if isinstance(response_data, dict):
        if "tags" in response_data:
            return response_data["tags"]
        if "clusters" in response_data:
            return response_data["clusters"]
    logger.warning(f"Unexpected registry response format: {type(response_data)}")
    return []


def query_cluster_tags(
    use_cache: bool = True,
    timeout: int = 5,
) -> List[str]:
    """
    从 Registry 查询原始集群 tag 列表（纯字符串，无类型推断）。

    每个 tag 对应一个计算节点 agent 上报的集群标记。
    返回示例：["scheduler@schedd06.ihep.ac.cn", "ihep_slurm_prod", ...]

    支持缓存（默认 30 秒）。
    """
    global _TAGS_CACHE, _TAGS_CACHE_TIME

    if use_cache and _TAGS_CACHE is not None:
        if time.time() - _TAGS_CACHE_TIME < _TAGS_CACHE_TTL:
            logger.debug("Registry tags cache hit: age=%.2fs", time.time() - _TAGS_CACHE_TIME)
            return _TAGS_CACHE

    url = _get_registry_url()
    logger.info("Querying registry for cluster tags: url=%s", url)

    try:
        resp = requests.get(url, timeout=timeout)
        resp.raise_for_status()
        data = resp.json()
        tags = _parse_tags(data)
        tags = [t for t in tags if isinstance(t, str)]

        _TAGS_CACHE = tags
        _TAGS_CACHE_TIME = time.time()
        logger.info("Registry returned cluster tags: count=%s", len(tags))
        return tags

    except requests.exceptions.Timeout:
        logger.error("Registry query timeout: timeout=%ss url=%s", timeout, url)
    except requests.exceptions.RequestException as e:
        logger.error("Registry query failed: error=%s", e)
    except Exception as e:
        logger.error("Unexpected error querying registry: error=%s", e)

    if _TAGS_CACHE is not None:
        logger.warning("Returning stale registry tags cache due to query failure")
        return _TAGS_CACHE

    return []


def query_physical_clusters(
    use_cache: bool = True,
    timeout: int = 5,
) -> List[Dict[str, str]]:
    """
    从 Registry 查询物理集群列表。

    返回格式：
        [
            {"cluster_name": "scheduler@schedd06.ihep.ac.cn", "type": "htcondor"},
            {"cluster_name": "ihep_slurm_prod", "type": "slurm"},
        ]

    支持缓存（默认 30 秒）。
    """
    global _REGISTRY_CACHE, _REGISTRY_CACHE_TIME

    if use_cache and _REGISTRY_CACHE is not None:
        if time.time() - _REGISTRY_CACHE_TIME < _REGISTRY_CACHE_TTL:
            logger.debug("Registry physical clusters cache hit: age=%.2fs", time.time() - _REGISTRY_CACHE_TIME)
            return _REGISTRY_CACHE

    url = _get_registry_url()
    logger.info("Querying registry for physical clusters: url=%s", url)

    try:
        resp = requests.get(url, timeout=timeout)
        resp.raise_for_status()
        data = resp.json()
        tags = _parse_tags(data)

        clusters = []
        for tag in tags:
            if not isinstance(tag, str):
                continue
            ctype = cluster_resolver.infer_cluster_type(tag)
            clusters.append({
                "cluster_name": tag,
                "type": ctype,
            })

        _REGISTRY_CACHE = clusters
        _REGISTRY_CACHE_TIME = time.time()
        logger.info("Registry returned physical clusters: count=%s", len(clusters))
        return clusters

    except requests.exceptions.Timeout:
        logger.error("Registry query timeout: timeout=%ss url=%s", timeout, url)
    except requests.exceptions.RequestException as e:
        logger.error("Registry query failed: error=%s", e)
    except Exception as e:
        logger.error("Unexpected error querying registry: error=%s", e)

    # 降级：返回缓存（即使过期）
    if _REGISTRY_CACHE is not None:
        logger.warning("Returning stale registry cache due to query failure")
        return _REGISTRY_CACHE

    return []


def invalidate_cache() -> None:
    """强制清除 Registry 缓存（物理集群 + 原始 tags）。"""
    global _REGISTRY_CACHE, _REGISTRY_CACHE_TIME
    global _TAGS_CACHE, _TAGS_CACHE_TIME
    _REGISTRY_CACHE = None
    _REGISTRY_CACHE_TIME = 0.0
    _TAGS_CACHE = None
    _TAGS_CACHE_TIME = 0.0