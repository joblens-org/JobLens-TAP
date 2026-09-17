"""文件系统元数据采集器插件。"""
from .base import FsMetaTransform
from .registry import CollectorPlugin, register


@register
class FSMetadataCollector(CollectorPlugin):
    id = "fs_metadata"
    trigger = "fs_metadata_collector"
    metric = "fsmeta_ops_rate"
    section = "fsmetadata"
    outputs = [
        {"key": "job_fsmeta", "name": "Filesystem Metadata Operations", "unit": "count", "chart": "line",
         "transform": "fsmeta_stats", "source": "job_ops,processes"},
    ]
    transforms = {"job_fsmeta": FsMetaTransform()}
