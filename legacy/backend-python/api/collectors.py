"""
采集器元数据 API 路由。

提供 GET /collectors 端点，返回所有已注册采集器的元数据，
供前端动态渲染监控图表配置。
"""
from __future__ import annotations

from fastapi import APIRouter

from ..collectors import COLLECTOR_REGISTRY

# 采集器元数据路由器，挂载到 prefix="/api/v2/joblens"
collector_router = APIRouter()


@collector_router.get("/collectors")
async def list_collectors() -> dict[str, object]:
    """返回所有已注册采集器的元数据列表。

    响应 envelope 格式：
        {"status": "200", "msg": "success", "data": {"collectors": [...]}}
    每个 collector 包含 id、trigger、metric、section、outputs 字段；
    outputs 仅暴露 key/name/unit/chart（不含 transform/source 内部实现细节）。
    """
    collectors: list[dict[str, object]] = []
    for collector_id, definition in COLLECTOR_REGISTRY.items():
        # 输出指标只暴露前端需要的字段，隐藏 transform/source 实现细节
        outputs = [
            {"key": out["key"], "name": out["name"], "unit": out["unit"], "chart": out["chart"]}
            for out in definition["outputs"]
        ]
        collectors.append({
            "id": collector_id,
            "trigger": definition["trigger"],
            "metric": definition["metric"],
            "section": definition["section"],
            "outputs": outputs,
        })

    return {
        "status": "200",
        "msg": "success",
        "data": {"collectors": collectors},
    }
