"""GPU 采集器插件。"""
from .base import GpuSummaryTransform
from .registry import CollectorPlugin, register


@register
class GpuCollector(CollectorPlugin):
    id = "gpu"
    trigger = "gpu_collector"
    metric = "gpu"
    section = "gpu"
    outputs = [
        {"key": "job_gpu", "name": "GPU Monitoring", "unit": "percent", "chart": "line",
         "transform": "gpu_summary", "source": "summary.avg_gpu_util+devices[]"},
    ]
    transforms = {"job_gpu": GpuSummaryTransform()}
