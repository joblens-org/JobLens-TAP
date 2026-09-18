package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
)

// HealthHandler 健康检查处理器
type HealthHandler struct {
	esManager *repository.ClientManager
	version   string
	gitCommit string
	buildTime string
}

// NewHealthHandler 创建健康检查处理器
func NewHealthHandler(esManager *repository.ClientManager, version, gitCommit, buildTime string) *HealthHandler {
	return &HealthHandler{
		esManager: esManager,
		version:   version,
		gitCommit: gitCommit,
		buildTime: buildTime,
	}
}

// Health 服务健康检查
// GET /health
func (h *HealthHandler) Health(c *gin.Context) {
	c.JSON(http.StatusOK, model.Response{
		Code:    0,
		Message: "ok",
		Data: gin.H{
			"status": "healthy",
			"time":   time.Now().UTC().Format(time.RFC3339),
		},
	})
}

// Ready 就绪探针 - 检查 ES 连接
// GET /ready
func (h *HealthHandler) Ready(c *gin.Context) {
	data, status := h.ReadyData(c.Request.Context())
	if status != http.StatusOK {
		c.JSON(status, model.Response{
			Code:    1,
			Message: "some clusters are unavailable",
			Data:    data,
		})
		return
	}
	c.JSON(http.StatusOK, model.Response{
		Code:    0,
		Message: "ready",
		Data:    data,
	})
}

// ReadyData 探测全部 ES 客户端并构造 /ready 数据体，返回 (data, statusCode)。
// 供 TAP /ready 与 viz es_health 共用，保证全进程只有一套健康探测实现。
// data 形状：{clusters, version, commit, build}（对齐 /ready 响应 data）。
func (h *HealthHandler) ReadyData(ctx context.Context) (map[string]any, int) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	allHealthy := true
	clusterStatus := make(map[string]string)
	for clusterID, client := range h.esManager.GetAllClients() {
		if err := client.Ping(ctx); err != nil {
			allHealthy = false
			clusterStatus[clusterID] = "unhealthy: " + err.Error()
		} else {
			clusterStatus[clusterID] = "healthy"
		}
	}

	data := map[string]any{
		"clusters": clusterStatus,
		"version":  h.version,
		"commit":   h.gitCommit,
		"build":    h.buildTime,
	}
	if !allHealthy {
		return data, http.StatusServiceUnavailable
	}
	return data, http.StatusOK
}
