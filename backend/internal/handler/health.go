package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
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

// Health 统一健康检查（双入口：TAP /health 与 viz /api/v2/joblens/health）。
// 响应不含 ES 状态与版本信息，避免公网信息暴露。
func (h *HealthHandler) Health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "healthy"})
}
