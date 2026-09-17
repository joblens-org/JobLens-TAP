"""CPU/内存采集器插件。"""
from .base import DirectTransform
from .registry import CollectorPlugin, register


@register
class CpuMemCollector(CollectorPlugin):
    id = "cpumem"
    trigger = "cpumem_collector"
    metric = "cpu,mem"
    section = "resources"
    outputs = [
        {"key": "job_cpu", "name": "CPU Usage", "unit": "percent", "chart": "line",
         "transform": "direct", "source": "summary.cpuPercent"},
        {"key": "job_mem", "name": "Memory Usage", "unit": "bytes", "chart": "line",
         "transform": "direct", "source": "summary.mem_rss_kb"},
    ]
    transforms = {
        "job_cpu": DirectTransform("summary.cpuPercent"),
        # TAP 的 RSS 为 KiB，接口声明 bytes，因此在适配边界统一换算。
        "job_mem": DirectTransform("summary.mem_rss_kb", scale=1024),
    }
