package vizapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/share"
)

// requireJobVisible 在缓存和数据读取前验证令牌用户的作业权限；不信任查询参数中的身份。
func (h *agentHandler) requireJobVisible(c *gin.Context) {
	row := agentTokenFromContext(c)
	if row == nil || row.Username == "" || h.jobs == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if err := h.checkAgentJobID(c.Param("cluster"), c.Param("job")); err != nil {
		if errors.Is(err, errBareCondorJobID) {
			abortDetail(c, http.StatusBadRequest, err.Error())
		} else {
			abortDetail(c, http.StatusInternalServerError, "internal error")
		}
		return
	}
	groups := share.ParseUserGroups(row.UserGroups)
	scope, err := h.jobs.AuthorizeJob(c.Request.Context(), jobs.JobAccessRequest{ClusterName: c.Param("cluster"), Username: row.Username, JobID: c.Param("job"), Groups: groups, IsAdmin: row.IsAdmin})
	if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
		abortDetail(c, http.StatusForbidden, "job is not visible")
		return
	}
	if err != nil {
		slog.Error("agent job authorization failed",
			"cluster", c.Param("cluster"), "job_id", c.Param("job"),
			"username", row.Username, "error", err)
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), authorizedScopeKey{}, scope))
	c.Next()
}

type authorizedScopeKey struct{}

func requestJobScope(ctx context.Context) *jobs.AuthorizedJobScope {
	scope, _ := ctx.Value(authorizedScopeKey{}).(*jobs.AuthorizedJobScope)
	return scope
}
