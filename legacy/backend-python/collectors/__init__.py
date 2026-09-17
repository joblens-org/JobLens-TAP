"""JobLens 采集器插件体系。

导入 registry 触发所有插件自动发现与注册，导出兼容视图。
新增采集器：在本目录新建 <name>.py，用 @register 装饰插件类即可——
registry 会自动发现并注册，无需改动任何其他文件。
"""
from .registry import (
    COLLECTOR_REGISTRY,
    all_plugins,
    by_id,
    by_section,
    section_metric_map,
    section_output_keys,
    transform_for,
    trigger_string,
    valid_sections,
)
from .base import CollectorDef, OutputDef

__all__ = [
    "COLLECTOR_REGISTRY", "CollectorDef", "OutputDef",
    "all_plugins", "by_id", "by_section", "section_metric_map",
    "section_output_keys", "transform_for", "trigger_string", "valid_sections",
]
