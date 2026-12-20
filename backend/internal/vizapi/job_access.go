package vizapi

import (
	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/usergroups"
)

func (h *jobHandler) authorizeBody(c *gin.Context, body map[string]any, live bool) (*jobs.AuthorizedJobScope, error) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return nil, jobs.ErrJobNotVisible
	}
	isAdmin := user != nil && user.IsAdmin
	target := stringOrEmpty(body["target_username"])
	groups, err := usergroups.EffectiveUserGroups(h.vizConfig(), usergroups.SessionGroups(user), username, isAdmin, optionalString(target), stringListOrNil(body["user_groups"]))
	if err != nil {
		return nil, err
	}
	if isAdmin && target != "" {
		username = target
	}
	return h.service.AuthorizeJob(c.Request.Context(), jobs.JobAccessRequest{ClusterName: stringOrEmpty(body["cluster_name"]), Username: username, JobID: jsonScalarString(body["jobId"]), Groups: groups, LiveOnly: live, IsAdmin: isAdmin})
}
