"""
采集器注册表与 /collectors 端点单元测试。

测试范围：
- A. COLLECTOR_REGISTRY 注册表结构校验（6 个 collector、字段完整性、outputs 有效）
- B. GET /api/v2/joblens/collectors 端点响应校验（envelope 格式、collectors 列表）

测试使用独立 FastAPI app 挂载 collector_router，避免 main.py lifespan
对外部服务（TAP / cluster_resolver）的依赖，聚焦端点行为本身。
"""

import os
import sys

# 添加项目根目录到路径（与 test_htc_restd_jobs.py 一致）
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from backend.collectors import COLLECTOR_REGISTRY, CollectorDef, trigger_string
from backend.api.collectors import collector_router


# 有效枚举值集合
VALID_UNITS = {"percent", "bytes", "bytes_per_sec", "count"}
VALID_TRANSFORMS = {
    "direct", "sum_connections", "files_stats", "gpu_summary",
    "new_io_stats", "io_latency", "fsmeta_stats",
}
VALID_CHARTS = {"line"}

# 期望的 collector id 集合
EXPECTED_COLLECTOR_IDS = {"cpumem", "net", "gpu", "new_io_usage", "fs_metadata"}


# =============================================================================
# 构建测试用 app — 只挂载 collector_router，避开 main.py lifespan 依赖
# =============================================================================

def _create_test_client() -> TestClient:
    """创建挂载了 collector_router 的测试用 TestClient。"""
    app = FastAPI()
    app.include_router(collector_router, prefix="/api/v2/joblens")
    return TestClient(app)


# =============================================================================
# A. COLLECTOR_REGISTRY 注册表结构校验
# =============================================================================

class TestCollectorRegistry:
    """采集器注册表结构校验。"""

    def test_registry_has_6_collectors(self):
        assert len(COLLECTOR_REGISTRY) == 5
        assert set(COLLECTOR_REGISTRY.keys()) == EXPECTED_COLLECTOR_IDS

    @pytest.mark.parametrize("collector_id", list(EXPECTED_COLLECTOR_IDS))
    def test_each_collector_has_required_fields(self, collector_id: str):
        """每个 collector 应包含 trigger/metric/section/outputs 字段。"""
        collector: CollectorDef = COLLECTOR_REGISTRY[collector_id]
        assert "trigger" in collector
        assert "metric" in collector
        assert "section" in collector
        assert "outputs" in collector
        assert isinstance(collector["trigger"], str) and collector["trigger"]
        assert isinstance(collector["metric"], str) and collector["metric"]
        assert isinstance(collector["section"], str) and collector["section"]
        assert isinstance(collector["outputs"], list)

    @pytest.mark.parametrize("collector_id", list(EXPECTED_COLLECTOR_IDS))
    def test_each_collector_outputs_non_empty(self, collector_id: str):
        """每个 collector 的 outputs 应非空。"""
        outputs = COLLECTOR_REGISTRY[collector_id]["outputs"]
        assert len(outputs) > 0

    def test_trigger_string_excludes_legacy_io(self):
        s = trigger_string()
        assert "io_collector" not in s
        assert "new_io_usage_collector" in s
        assert s == "cpumem_collector,net_collector,gpu_collector,new_io_usage_collector,fs_metadata_collector"

    @pytest.mark.parametrize("collector_id", list(EXPECTED_COLLECTOR_IDS))
    def test_each_output_has_valid_unit_and_chart(self, collector_id: str):
        """每个 output 的 unit/chart/transform 应是有效枚举值。"""
        for out in COLLECTOR_REGISTRY[collector_id]["outputs"]:
            assert out["unit"] in VALID_UNITS, (
                f"collector '{collector_id}' output '{out['key']}' 有无效 unit: {out['unit']}"
            )
            assert out["chart"] in VALID_CHARTS
            assert out["transform"] in VALID_TRANSFORMS
            assert isinstance(out["key"], str) and out["key"]
            assert isinstance(out["name"], str) and out["name"]
            assert isinstance(out["source"], str) and out["source"]


# =============================================================================
# B. GET /api/v2/joblens/collectors 端点响应校验
# =============================================================================

class TestCollectorsEndpoint:
    """/collectors 端点响应校验。"""

    def test_endpoint_returns_200_and_envelope(self):
        """端点应返回 200，envelope status=="200"，msg=="success"。"""
        client = _create_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        assert resp.status_code == 200
        body = resp.json()
        assert body["status"] == "200"
        assert body["msg"] == "success"
        assert "data" in body
        assert "collectors" in body["data"]

    def test_endpoint_returns_6_collectors(self):
        client = _create_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        collectors = resp.json()["data"]["collectors"]
        assert len(collectors) == 5

    def test_each_collector_has_id_and_metadata(self):
        """每个返回的 collector 应包含 id/trigger/metric/section/outputs 字段。"""
        client = _create_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        collectors = resp.json()["data"]["collectors"]
        returned_ids = {c["id"] for c in collectors}
        assert returned_ids == EXPECTED_COLLECTOR_IDS
        for collector in collectors:
            assert "trigger" in collector
            assert "metric" in collector
            assert "section" in collector
            assert "outputs" in collector

    def test_each_collector_outputs_exclude_transform_and_source(self):
        """返回的 outputs 不应包含 transform/source 字段（内部实现细节）。"""
        client = _create_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        for collector in resp.json()["data"]["collectors"]:
            for out in collector["outputs"]:
                assert "transform" not in out
                assert "source" not in out
                assert set(out.keys()) == {"key", "name", "unit", "chart"}

    def test_each_collector_outputs_have_valid_unit(self):
        """返回的每个 output 的 unit 应是有效枚举值。"""
        client = _create_test_client()
        resp = client.get("/api/v2/joblens/collectors")
        for collector in resp.json()["data"]["collectors"]:
            for out in collector["outputs"]:
                assert out["unit"] in VALID_UNITS
