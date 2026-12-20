// agent_auth.go 访问令牌面统一认证中间件（公网发布收敛）。
//
// 统一令牌模型（设计文档 §3）：share 与 agent 共用一枚用户级访问令牌，
// 路径 :token 自证；不存在 404、过期/撤销 410；通过后更新 last_used_at。
package vizapi

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/share"
)

const agentTokenContextKey = "viz.agentTokenRow"

// AgentTokenAuth 校验路径 :token 的访问令牌并把令牌行注入 gin.Context
// （handler 通过 agentTokenFromContext 读取用户组快照与用户名）。
func AgentTokenAuth(st *store.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		if st == nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		row, err := st.GetAgentTokenByToken(c.Request.Context(), c.Param("token"))
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		if row == nil {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "agent token not found"})
			return
		}
		if !share.AgentTokenValid(row) {
			c.AbortWithStatusJSON(http.StatusGone, gin.H{"error": "agent token expired or revoked"})
			return
		}
		if err := st.TouchAgentToken(c.Request.Context(), c.Param("token")); err != nil {
			slog.Warn("agent token touch failed", "error", err)
		}
		c.Set(agentTokenContextKey, row)
		c.Next()
	}
}

// agentTokenFromContext 读取中间件注入的访问令牌行（缺失返回 nil）。
func agentTokenFromContext(c *gin.Context) *store.AgentToken {
	if value, ok := c.Get(agentTokenContextKey); ok {
		if row, ok := value.(*store.AgentToken); ok {
			return row
		}
	}
	return nil
}
