// collectors.go 采集器元数据路由（Phase 3 Task 7）。
//
// 移植权威：legacy/backend/api/collectors.py。路由 GET /collectors 由
// RegisterDashboardRoutes 一并注册（调用方挂到 /api/v2/joblens）。
//
// 响应：{status:"200",msg:"success",data:{collectors:[...]}}；每个 collector 仅含
// id/trigger/metric/section/outputs，outputs 仅含 key/name/unit/chart（隐藏
// transform/source 等内部实现细节，对照 collectors.py L28-32）。
package vizapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/collectors"
)

// collectorOutputResponse 是 /collectors 暴露的单个 output 元数据。
type collectorOutputResponse struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Unit  string `json:"unit"`
	Chart string `json:"chart"`
}

// collectorResponse 是 /collectors 暴露的单个采集器元数据。
type collectorResponse struct {
	ID      string                    `json:"id"`
	Trigger string                    `json:"trigger"`
	Metric  string                    `json:"metric"`
	Section string                    `json:"section"`
	Outputs []collectorOutputResponse `json:"outputs"`
}

// listCollectors 对齐 collectors.py list_collectors（L17-45）：按注册顺序
// （PluginOrder，等价 Python COLLECTOR_REGISTRY 的顺序）遍历注册表。
func (h *dashboardHandler) listCollectors(c *gin.Context) {
	items := make([]collectorResponse, 0, len(collectors.PluginOrder))
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		outputs := make([]collectorOutputResponse, 0, len(def.Outputs))
		for _, out := range def.Outputs {
			outputs = append(outputs, collectorOutputResponse{
				Key: out.Key, Name: out.Name, Unit: out.Unit, Chart: out.Chart,
			})
		}
		items = append(items, collectorResponse{
			ID: def.ID, Trigger: def.Trigger, Metric: def.Metric,
			Section: def.Section, Outputs: outputs,
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"status": "200",
		"msg":    "success",
		"data":   gin.H{"collectors": items},
	})
}
