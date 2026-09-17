"""网络采集器插件。"""
from .base import SumConnectionsTransform
from .registry import CollectorPlugin, register


@register
class NetCollector(CollectorPlugin):
    id = "net"
    trigger = "net_collector"
    metric = "net"
    section = "network"
    outputs = [
        {"key": "job_net", "name": "Network Speed", "unit": "bytes_per_sec", "chart": "line",
         "transform": "sum_connections", "source": "summary.connections[].send_rate/recv_rate"},
    ]
    transforms = {"job_net": SumConnectionsTransform(["send_rate", "recv_rate"])}
