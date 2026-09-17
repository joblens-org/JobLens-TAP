"""
net 采集器后端全链路验收测试。

测试范围（聚焦整合与边界，单元断言见 test_adapt_registry.py）：
- A. 全链路串联：触发串含 net_collector → raw adapt 出 job_net →
     timeseries adapt 出 network section → /collectors 元数据含 net
- B. adapt_timeseries_to_sectioned_data 在 network section 无数据时的边界处理
     （router.py:732 据此返回 404，故本测试是 router 404 行为的前提验证）
- C. raw 路径多时间点多连接汇总与排序
- D. /collectors 元数据端点 net 字段完整性

样例数据模拟 TAP 响应；真实联调为 F3 手工 QA 项。
"""

import os
import sys

# 添加项目根目录到路径（与 test_adapt_registry.py 一致）
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from backend.collectors import COLLECTOR_REGISTRY
from backend.api.collectors import collector_router
from backend.tap.transforms import (
    adapt_raw_to_monitor_data,
    adapt_timeseries_to_sectioned_data,
    _build_section_from_timeseries,
)


# =============================================================================
# 工具：构造样例数据
# =============================================================================

def _net_raw_record(time: str, connections: list[dict]) -> dict:
    """构造单条 net collector 的 TAP raw 记录。"""
    return {
        "collector": "net",
        "time": time,
        "data": {"summary": {"connections": connections}},
    }


def _net_timeseries_record(timestamp: str, value, label: str = "node01") -> dict:
    """构造单条 metric=="net" 的 TAP timeseries 记录。"""
    return {
        "metric": "net",
        "label": label,
        "timestamp": timestamp,
        "value": value,
    }


def _create_collectors_test_client() -> TestClient:
    """创建只挂载 collector_router 的测试用 TestClient（避开 main.py lifespan 依赖）。"""
    app = FastAPI()
    app.include_router(collector_router, prefix="/api/v2/joblens")
    return TestClient(app)


# =============================================================================
# A. 全链路串联：触发串 → raw → timeseries → 元数据
# =============================================================================

class TestNetFullChain:
    """net 采集器从触发串到元数据端点的全链路串联验收。"""

    def test_trigger_string_contains_net_collector(self):
        """注册表生成的 collectors 串应包含 net_collector（router.py:417 触发串起点）。"""
        collectors = ",".join(cd["trigger"] for cd in COLLECTOR_REGISTRY.values())
        assert "net_collector" in collectors

    def test_full_chain_raw_to_timeseries_to_metadata(self):
        """全链路：raw adapt 出 job_net → timeseries adapt 出 network section → /collectors 含 net。"""
        # 1. raw 路径：connections 汇总 → job_net 含 send_rate/recv_rate
        raw_resp = {
            "data": {
                "records": [
                    _net_raw_record("2024-01-15T10:00:00Z", [
                        {"send_rate": 100, "recv_rate": 200},
                        {"send_rate": 50, "recv_rate": 150},
                    ]),
                ]
            }
        }
        raw_monitor = adapt_raw_to_monitor_data(raw_resp)
        assert "job_net" in raw_monitor
        # send_rate = sum of connections[].send_rate = 100 + 50 = 150
        assert raw_monitor["job_net"]["value"]["send_rate"] == [150]
        assert raw_monitor["job_net"]["value"]["recv_rate"] == [350]

        # 2. timeseries 路径：metric=="net" dict value → network section 非空
        ts_resp = {
            "data": {
                "records": [
                    _net_timeseries_record(
                        "2024-01-15T10:00:00Z",
                        {"send_rate": 1000, "recv_rate": 2000},
                    ),
                ]
            }
        }
        sectioned = adapt_timeseries_to_sectioned_data(ts_resp, ["network"])
        assert sectioned, "network section 有数据时 sectioned_data 不应为空"
        assert "sections" in sectioned
        assert "network" in sectioned["sections"]
        assert sectioned["sections"]["network"]["job_net"]["value"]["send_rate"] == [1000]
        assert sectioned["sections"]["network"]["job_net"]["value"]["recv_rate"] == [2000]

        # 3. 元数据端点：/collectors 含 id=="net" 的 collector
        client = _create_collectors_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        assert resp.status_code == 200
        collectors = resp.json()["data"]["collectors"]
        net_defs = [c for c in collectors if c["id"] == "net"]
        assert len(net_defs) == 1
        assert net_defs[0]["trigger"] == "net_collector"
        assert net_defs[0]["metric"] == "net"
        assert net_defs[0]["section"] == "network"


# =============================================================================
# B. adapt_timeseries_to_sectioned_data 边界处理（router 404 前提）
# =============================================================================

class TestTimeseriesSectionedBoundary:
    """network section 无数据时 adapt_timeseries_to_sectioned_data 的边界行为。

    router.py:732 检查 `if not monitor_data or not monitor_data.get("sections")`
    会据此返回 404，故以下测试是 router 404 行为的前提验证，确保 None 不会
    导致调用链异常。
    """

    def test_network_section_none_returns_empty_dict(self):
        """network section 返回 None → sectioned_data 返回空字典 {}（不抛异常）。

        records 中无 metric=="net" 的记录时，_build_section_from_timeseries 返回 None，
        adapt_timeseries_to_sectioned_data 据此返回 {}，router 据此返回 404。
        """
        ts_resp = {
            "data": {
                "records": [
                    {"metric": "cpu", "label": "node01", "timestamp": "t1", "value": 50.0},
                ]
            }
        }
        result = adapt_timeseries_to_sectioned_data(ts_resp, ["network"])
        # 空字典 {} 是 falsy，router 据此返回 404
        assert result == {}
        assert not result.get("sections")

    def test_network_section_none_with_other_section_present(self):
        """network 无数据但 resources 有数据 → sectioned 含 resources 但不含 network。

        验证 None section 被跳过不影响其他 section，且顶层兼容字段不混入 job_net。
        """
        ts_resp = {
            "data": {
                "records": [
                    {"metric": "cpu", "label": "node01", "timestamp": "t1", "value": 50.0},
                    {"metric": "mem", "label": "node01", "timestamp": "t1", "value": 1024},
                ]
            }
        }
        result = adapt_timeseries_to_sectioned_data(ts_resp, ["network", "resources"])
        assert result, "resources 有数据时 sectioned_data 不应为空"
        assert "resources" in result["sections"]
        assert "network" not in result["sections"]
        # 顶层兼容字段应含 job_cpu/job_mem（来自 resources）但不含 job_net
        assert "job_cpu" in result
        assert "job_mem" in result
        assert "job_net" not in result

    def test_build_section_from_timeseries_empty_records_returns_none(self):
        """空 records 列表 → _build_section_from_timeseries('network') 返回 None。"""
        result = _build_section_from_timeseries([], "network")
        assert result is None


# =============================================================================
# C. raw 路径多时间点多连接汇总
# =============================================================================

class TestNetRawMultiTimestamp:
    """net raw 路径多时间点的 connections 汇总与排序。"""

    def test_multi_timestamps_aggregate_and_reverse_to_ascending(self):
        """多时间点 connections → 每个时间点汇总 send/recv，timestamp 反转为升序。

        TAP 返回降序（最新在前），adapt 后应反转为升序（与 cpumem 一致）。
        """
        raw_resp = {
            "data": {
                "records": [
                    # 最新（11:00）在前
                    _net_raw_record("2024-01-15T11:00:00Z", [
                        {"send_rate": 300, "recv_rate": 400},
                    ]),
                    # 较旧（10:00）在后
                    _net_raw_record("2024-01-15T10:00:00Z", [
                        {"send_rate": 100, "recv_rate": 200},
                        {"send_rate": 50, "recv_rate": 150},
                    ]),
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw_resp)
        assert result["job_net"]["timestamp"] == [
            "2024-01-15T10:00:00Z",
            "2024-01-15T11:00:00Z",
        ]
        # 10:00 → 100+50=150, 11:00 → 300
        assert result["job_net"]["value"]["send_rate"] == [150, 300]
        assert result["job_net"]["value"]["recv_rate"] == [350, 400]

    def test_empty_connections_returns_zero_rates_no_exception(self):
        """空 connections 列表 → send_rate/recv_rate 为 [0]，不抛异常。"""
        raw_resp = {
            "data": {
                "records": [
                    _net_raw_record("2024-01-15T10:00:00Z", []),
                ]
            }
        }
        result = adapt_raw_to_monitor_data(raw_resp)
        assert result["job_net"]["value"]["send_rate"] == [0]
        assert result["job_net"]["value"]["recv_rate"] == [0]


# =============================================================================
# D. /collectors 元数据端点 net 字段完整性
# =============================================================================

class TestCollectorsMetadataNet:
    """/collectors 端点返回的 net collector 元数据字段完整性。"""

    def test_net_collector_in_metadata_has_correct_fields(self):
        """/collectors 返回的 net collector 应有正确 trigger/metric/section/outputs。"""
        client = _create_collectors_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        collectors = resp.json()["data"]["collectors"]
        net_def = next(c for c in collectors if c["id"] == "net")
        assert net_def["trigger"] == "net_collector"
        assert net_def["metric"] == "net"
        assert net_def["section"] == "network"
        # outputs 应含 job_net，且不含 transform/source（内部实现细节）
        assert len(net_def["outputs"]) == 1
        out = net_def["outputs"][0]
        assert out["key"] == "job_net"
        assert out["name"] == "Network Speed"
        assert out["unit"] == "bytes_per_sec"
        assert out["chart"] == "line"
        assert "transform" not in out
        assert "source" not in out
