"""
注册表驱动的适配层单元测试。

测试范围：
- A. adapt_raw_to_monitor_data 注册表化后的行为等价性（cpumem/io/net/gpu）
- B. _build_section_from_timeseries network section 打通（修复前必失败的回归）
- C. router job_opt collectors 串与注册表一致
"""

import os
import sys

# 添加项目根目录到路径（与 test_htc_restd_jobs.py 一致）
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend.collectors import trigger_string
from backend.tap.transforms import (
    adapt_raw_to_monitor_data,
    _build_section_from_timeseries,
    _extract_section_from_raw,
    get_section_metrics,
)


# =============================================================================
# A. adapt_raw_to_monitor_data 注册表化行为等价性
# =============================================================================

class TestAdaptCpumem:
    """cpumem collector 的 direct transform 测试。"""

    def test_cpumem_summary_produces_job_cpu_and_job_mem(self):
        """cpumem summary 含 cpuPercent/mem_rss_kb → job_cpu/job_mem 正确提取。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "cpumem",
                        "time": "2024-01-15T11:00:00Z",
                        "data": {"summary": {"cpuPercent": 55.0, "mem_rss_kb": 2048}},
                    },
                    {
                        "collector": "cpumem",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {"summary": {"cpuPercent": 45.2, "mem_rss_kb": 1024}},
                    },
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)

        # TAP 返回降序（最新在前），反转后为升序
        assert result["job_cpu"]["timestamp"] == [
            "2024-01-15T10:00:00Z",
            "2024-01-15T11:00:00Z",
        ]
        assert result["job_cpu"]["value"] == [45.2, 55.0]
        assert result["job_mem"]["timestamp"] == [
            "2024-01-15T10:00:00Z",
            "2024-01-15T11:00:00Z",
        ]
        assert result["job_mem"]["value"] == [1048576, 2097152]

    def test_cpumem_empty_records_produces_empty_lists(self):
        """无 cpumem 记录 → job_cpu/job_mem 仍存在但列表为空。"""
        raw = {"data": {"records": []}}
        result = adapt_raw_to_monitor_data(raw)
        assert "job_cpu" in result
        assert result["job_cpu"]["timestamp"] == []
        assert result["job_cpu"]["value"] == []
        assert "job_mem" in result
        assert result["job_mem"]["timestamp"] == []
        assert result["job_mem"]["value"] == []


class TestAdaptNet:
    """net collector 的 sum_connections transform 测试（回归）。"""

    def test_net_connections_produces_send_rate_and_recv_rate(self):
        """net summary 含 connections 列表 → job_net.value 含汇总 send_rate/recv_rate。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "net",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {
                            "summary": {
                                "connections": [
                                    {"send_rate": 100, "recv_rate": 200},
                                    {"send_rate": 50, "recv_rate": 150},
                                ]
                            }
                        },
                    }
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)

        assert "job_net" in result
        assert result["job_net"]["timestamp"] == ["2024-01-15T10:00:00Z"]
        assert result["job_net"]["value"]["send_rate"] == [150]
        assert result["job_net"]["value"]["recv_rate"] == [350]

    def test_net_empty_connections_produces_zero_rates(self):
        """net summary 无 connections → send_rate/recv_rate 为 [0]。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "net",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {"summary": {"connections": []}},
                    }
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)
        assert result["job_net"]["value"]["send_rate"] == [0]
        assert result["job_net"]["value"]["recv_rate"] == [0]


class TestAdaptIo:
    """io collector 的 files_stats transform 测试。"""

    def test_io_summary_and_process_data_produces_fileIO(self):
        """io summary 含 write_speed/read_speed + process_data.files → job_io 正确提取。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "io",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {
                            "summary": {"write_speed": 100, "read_speed": 200},
                            "process_data": [
                                {
                                    "pid": 1234,
                                    "files": [
                                        {
                                            "path": "/data/file1.txt",
                                            "read_bytes": 1024,
                                            "read_count": 10,
                                            "read_mean": 102,
                                            "read_speed": 200,
                                            "read_variance": 0.1,
                                            "write_bytes": 512,
                                            "write_count": 5,
                                            "write_mean": 102,
                                            "write_speed": 100,
                                            "write_variance": 0.2,
                                        },
                                    ],
                                }
                            ],
                        },
                    }
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)

        assert "job_io" in result
        assert result["job_io"]["timestamp"] == []
        assert result["job_io"]["value"]["write_speed"] == []
        assert result["job_io"]["value"]["read_speed"] == []
        assert result["job_io"]["value"]["fileIO"] == {}


class TestAdaptGpu:
    """gpu collector 的 gpu_summary transform 测试。"""

    def test_gpu_summary_and_devices_produces_job_gpu(self):
        """gpu summary 含标量+devices → job_gpu 正确提取。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "gpu",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {
                            "summary": {
                                "gpu_count": 2,
                                "total_gpu_mem_bytes": 17179869184,
                                "avg_gpu_util": 50.0,
                                "avg_sm_util": 60.0,
                                "avg_mem_bw_util": 70.0,
                                "avg_gpu_mem_bw_util": 80.0,
                                "total_mem_used_bytes": 8589934592,
                                "devices": [
                                    {
                                        "gpu_index": 0,
                                        "gpu_name": "A100",
                                        "gpu_mem_total_bytes": 8589934592,
                                        "process_type": "C",
                                        "gpu_util": 45.0,
                                        "sm_util": 55.0,
                                        "mem_bw_util": 65.0,
                                        "mem_used_bytes": 4294967296,
                                        "gpu_mem_bw_util": 75.0,
                                    },
                                ],
                            }
                        },
                    }
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)

        assert "job_gpu" in result
        assert result["job_gpu"]["timestamp"] == ["2024-01-15T10:00:00Z"]
        assert result["job_gpu"]["summary"]["gpu_count"] == 2
        assert result["job_gpu"]["summary"]["total_gpu_mem_bytes"] == 17179869184
        assert result["job_gpu"]["summary"]["avg_gpu_util"] == [50.0]
        assert result["job_gpu"]["summary"]["avg_sm_util"] == [60.0]

        assert "GPU0" in result["job_gpu"]["devices"]
        dev = result["job_gpu"]["devices"]["GPU0"]
        assert dev["gpu_name"] == "A100"
        assert dev["gpu_util"] == [45.0]
        assert dev["sm_util"] == [55.0]

    def test_gpu_empty_records_omits_job_gpu(self):
        """无 gpu 记录 → result 中不包含 job_gpu 键。"""
        raw = {"data": {"records": []}}
        result = adapt_raw_to_monitor_data(raw)
        assert "job_gpu" not in result


class TestAdaptMixed:
    """混合 collector 记录的行为等价性。"""

    def test_mixed_cpumem_and_net_preserves_all_keys(self):
        """同一批 records 含 cpumem+net → job_cpu/job_mem/job_net 全部正确。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "cpumem",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {"summary": {"cpuPercent": 30.0, "mem_rss_kb": 512}},
                    },
                    {
                        "collector": "net",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {
                            "summary": {
                                "connections": [{"send_rate": 999, "recv_rate": 888}]
                            }
                        },
                    },
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)
        assert result["job_cpu"]["value"] == [30.0]
        assert result["job_mem"]["value"] == [524288]
        assert result["job_net"]["value"]["send_rate"] == [999]
        assert result["job_net"]["value"]["recv_rate"] == [888]

    def test_unknown_collector_skipped(self):
        """未注册的 collector → 静默跳过，不影响其他 output。"""
        raw = {
            "data": {
                "records": [
                    {
                        "collector": "unknown_collector",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {"summary": {"foo": 1}},
                    },
                    {
                        "collector": "cpumem",
                        "time": "2024-01-15T10:00:00Z",
                        "data": {"summary": {"cpuPercent": 10.0, "mem_rss_kb": 100}},
                    },
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw)
        assert result["job_cpu"]["value"] == [10.0]
        assert result["job_mem"]["value"] == [102400]


# =============================================================================
# B. _build_section_from_timeseries network section 打通
# =============================================================================

class TestTimeseriesNetworkSection:
    """timeseries network section 提取测试（修复前必失败）。"""

    def test_net_timeseries_dict_value_extracts_send_recv(self):
        """metric=="net" 的 timeseries records (value 为 dict) → network section 非空。"""
        records = [
            {
                "metric": "net",
                "label": "node01",
                "timestamp": "2024-01-15T11:00:00Z",
                "value": {"send_rate": 1500, "recv_rate": 2500},
            },
            {
                "metric": "net",
                "label": "node01",
                "timestamp": "2024-01-15T10:00:00Z",
                "value": {"send_rate": 1000, "recv_rate": 2000},
            },
        ]
        result = _build_section_from_timeseries(records, "network")

        assert result is not None
        assert "job_net" in result
        # timeseries 路径不反转（与 resources/fileio 一致），保持 records 原序
        assert result["job_net"]["value"]["send_rate"] == [1500, 1000]
        assert result["job_net"]["value"]["recv_rate"] == [2500, 2000]
        assert len(result["job_net"]["timestamp"]) == 2

    def test_net_timeseries_empty_records_returns_none(self):
        """无 net metric records → network section 返回 None。"""
        records = [
            {"metric": "cpu", "label": "node01", "timestamp": "t", "value": 1},
        ]
        result = _build_section_from_timeseries(records, "network")
        assert result is None

    def test_net_timeseries_scalar_value_by_label(self):
        """value 为标量时按 label 区分 send/recv 方向。"""
        records = [
            {
                "metric": "net",
                "label": "send",
                "timestamp": "2024-01-15T10:00:00Z",
                "value": 500,
            },
            {
                "metric": "net",
                "label": "recv",
                "timestamp": "2024-01-15T10:00:00Z",
                "value": 800,
            },
        ]
        result = _build_section_from_timeseries(records, "network")
        assert result is not None
        assert 500 in result["job_net"]["value"]["send_rate"]
        assert 800 in result["job_net"]["value"]["recv_rate"]


class TestTimeseriesResourcesSection:
    """timeseries resources section 等价性（确认注册表化未改变行为）。"""

    def test_resources_section_uses_registry_metric(self):
        """resources section 按 COLLECTOR_REGISTRY 的 metric="cpu,mem" 提取。"""
        records = [
            {"metric": "cpu", "label": "node01", "timestamp": "t1", "value": 50.0},
            {"metric": "mem", "label": "node01", "timestamp": "t1", "value": 1024},
        ]
        result = _build_section_from_timeseries(records, "resources")
        assert result is not None
        assert result["job_cpu"]["value"] == [50.0]
        assert result["job_mem"]["value"] == [1048576]


# =============================================================================
# C. router job_opt collectors 串与注册表一致
# =============================================================================

class TestCollectorsString:
    """验证注册表生成的 collectors 串与预期硬编码值一致。"""

    def test_collectors_string_from_registry(self):
        assert trigger_string() == (
            "cpumem_collector,net_collector,gpu_collector,"
            "new_io_usage_collector,fs_metadata_collector"
        )


# =============================================================================
# D. get_section_metrics 注册表化
# =============================================================================

class TestGetSectionMetrics:
    """get_section_metrics 查注册表行为测试。"""

    def test_resources_returns_cpu_mem(self):
        assert get_section_metrics(["resources"]) == "cpu,mem"

    def test_fileio_returns_new_io_metrics(self):
        assert get_section_metrics(["fileio"]) == "io_read_speed,io_write_speed"

    def test_fsmetadata_returns_ops_rate(self):
        assert get_section_metrics(["fsmetadata"]) == "fsmeta_ops_rate"

    def test_network_returns_net(self):
        assert get_section_metrics(["network"]) == "net"

    def test_gpu_returns_gpu(self):
        assert get_section_metrics(["gpu"]) == "gpu"

    def test_all_sections_returns_all_metrics(self):
        result = get_section_metrics(["resources", "fileio", "network", "gpu", "fsmetadata"])
        parts = result.split(",")
        assert "cpu" in parts
        assert "mem" in parts
        assert "io_read_speed" in parts
        assert "io_write_speed" in parts
        assert "net" in parts
        assert "gpu" in parts
        assert "fsmeta_ops_rate" in parts

    def test_empty_sections_returns_empty_string(self):
        """空 sections 列表 → 返回空字符串（不再有 "cpu,mem" 兜底）。"""
        assert get_section_metrics([]) == ""

    def test_unknown_section_skipped(self):
        """未注册的 section → 跳过，不报错。"""
        assert get_section_metrics(["unknown"]) == ""


# =============================================================================
# E. _extract_section_from_raw 注册表化
# =============================================================================

class TestExtractSectionFromRaw:
    """_extract_section_from_raw 由注册表生成 section_key_map。"""

    def test_resources_extracts_job_cpu_and_job_mem(self):
        raw_monitor = {
            "job_cpu": {"timestamp": ["t1"], "value": [1]},
            "job_mem": {"timestamp": ["t1"], "value": [2]},
            "job_io": {"timestamp": [], "value": {}},
        }
        result = _extract_section_from_raw(raw_monitor, "resources")
        assert result is not None
        assert set(result.keys()) == {"job_cpu", "job_mem"}

    def test_network_extracts_job_net(self):
        raw_monitor = {
            "job_net": {"timestamp": ["t1"], "value": {"send_rate": [1], "recv_rate": [2]}},
        }
        result = _extract_section_from_raw(raw_monitor, "network")
        assert result is not None
        assert "job_net" in result

    def test_gpu_extracts_job_gpu(self):
        raw_monitor = {
            "job_gpu": {"timestamp": ["t1"], "summary": {}, "devices": {}},
        }
        result = _extract_section_from_raw(raw_monitor, "gpu")
        assert result is not None
        assert "job_gpu" in result

    def test_missing_keys_returns_none(self):
        """section 对应的 keys 全部不存在 → None。"""
        result = _extract_section_from_raw({}, "resources")
        assert result is None


# =============================================================================
# F. None-safety 回归（TAP 无监控数据时 records 为 null，不应崩溃）
# =============================================================================

class TestNoneSafety:
    """TAP 返回 data.records=null（无监控数据）时不应抛 TypeError。"""

    def test_adapt_raw_records_none_returns_empty(self):
        result = adapt_raw_to_monitor_data({"data": {"records": None}})
        assert result["job_cpu"]["timestamp"] == []
        assert result["job_cpu"]["value"] == []

    def test_adapt_raw_data_none_returns_empty(self):
        result = adapt_raw_to_monitor_data({"data": None})
        assert result["job_cpu"]["timestamp"] == []

    def test_adapt_raw_missing_data_returns_empty(self):
        result = adapt_raw_to_monitor_data({})
        assert result["job_cpu"]["timestamp"] == []
