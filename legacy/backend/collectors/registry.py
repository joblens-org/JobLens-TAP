"""采集器插件注册表。

插件通过 @register 自注册；registry 自动发现本包内所有插件模块（无需手动 import）。
注册表派生出：
- COLLECTOR_REGISTRY：与旧 collector_registry 结构完全一致的 dict（兼容现有引用）
- 各派生视图函数：取代 tap_client 中 _VALID_SECTIONS/_SECTION_METRIC_MAP 等硬编码
- transform 实例查找：output_key -> Transform

顺序：核心插件按 _PLUGIN_ORDER 固定，其余新插件按模块名字母序追加。
"""
from __future__ import annotations

from .base import CollectorDef, OutputDef, Transform

_plugins: dict[str, "CollectorPlugin"] = {}


class CollectorPlugin:
    """单个采集器插件：元数据 + 每个 output 的 Transform 实例。

    子类通过类属性声明 id/trigger/metric/section/outputs/transforms。
    """
    id: str = ""
    trigger: str = ""
    metric: str = ""
    section: str = ""
    triggerable: bool = True
    outputs: list[OutputDef] = []
    transforms: dict[str, Transform] = {}

    def as_collector_def(self) -> CollectorDef:
        return {
            "trigger": self.trigger,
            "metric": self.metric,
            "section": self.section,
            "outputs": self.outputs,
        }


def register(cls: type[CollectorPlugin]) -> type[CollectorPlugin]:
    instance = cls()
    _plugins[instance.id] = instance
    return cls


def all_plugins() -> list[CollectorPlugin]:
    return list(_plugins.values())


def by_id(cid: str) -> CollectorPlugin | None:
    return _plugins.get(cid)


def by_section(section: str) -> CollectorDef | None:
    for p in reversed(_plugins.values()):
        if p.section == section:
            return p.as_collector_def()
    return None


def valid_sections() -> set[str]:
    return {p.section for p in _plugins.values()}


def trigger_string() -> str:
    """TAP /collect 的 collectors 参数串（仅含 triggerable 采集器，逗号分隔）。

    新 IO 采集使用 new_io_usage（节点侧实例名 new_io_usage_collector，
    与 JobLens-TAP collector-registry.json 的 agent_name 一致）。
    """
    return ",".join(p.trigger for p in _plugins.values() if p.triggerable and p.trigger)


def section_metric_map() -> dict[str, str]:
    return {p.section: p.metric for p in _plugins.values()}


def section_output_keys(section: str) -> list[str]:
    keys: list[str] = []
    for p in _plugins.values():
        if p.section == section:
            keys.extend(o["key"] for o in p.outputs)
    return keys


def transform_for(output_key: str) -> Transform | None:
    for p in _plugins.values():
        if output_key in p.transforms:
            return p.transforms[output_key]
    return None


def _build_registry() -> dict[str, CollectorDef]:
    return {pid: p.as_collector_def() for pid, p in _plugins.items()}


# 核心采集器后追加新 eBPF IO 与元数据采集器，保证前端展示顺序稳定。
_PLUGIN_ORDER = ("cpumem", "net", "gpu", "new_io_usage", "fs_metadata")


def _discover_plugins() -> None:
    """自动导入本包内所有插件模块，触发 @register 自注册。

    加新采集器只需在本目录放一个含 @register 的模块，无需改动本文件。
    """
    import importlib
    import os
    import pkgutil

    _skip = {"base", "registry", "__init__"}
    package = __name__.rsplit(".", 1)[0]
    pkg_dir = os.path.dirname(__file__)
    module_names = sorted(
        m.name for m in pkgutil.iter_modules([pkg_dir])
        if m.name not in _skip
    )
    for name in module_names:
        importlib.import_module(f"{package}.{name}")


def _reorder_plugins() -> None:
    """按 _PLUGIN_ORDER 排定核心插件顺序，其余按注册（字母）序追加。"""
    ordered: dict[str, CollectorPlugin] = {}
    for pid in _PLUGIN_ORDER:
        if pid in _plugins:
            ordered[pid] = _plugins[pid]
    for pid, plugin in _plugins.items():
        if pid not in ordered:
            ordered[pid] = plugin
    _plugins.clear()
    _plugins.update(ordered)


_discover_plugins()
_reorder_plugins()

COLLECTOR_REGISTRY: dict[str, CollectorDef] = _build_registry()
