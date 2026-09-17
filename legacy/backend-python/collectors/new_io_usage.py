"""新文件 IO 采集器插件。"""
from .base import IoLatencyTransform, NewIoTransform
from .registry import CollectorPlugin, register


@register
class NewIoUsageCollector(CollectorPlugin):
    id = "new_io_usage"
    trigger = "new_io_usage_collector"
    metric = "io_read_speed,io_write_speed"
    section = "fileio"
    outputs = [
        {"key": "job_io", "name": "File IO", "unit": "bytes_per_sec", "chart": "line",
         "transform": "new_io_stats", "source": "job_total,files,processes"},
        {"key": "job_io_latency", "name": "IO Latency Distribution", "unit": "count", "chart": "line",
         "transform": "io_latency", "source": "job_latency"},
    ]
    transforms = {"job_io": NewIoTransform(), "job_io_latency": IoLatencyTransform()}
