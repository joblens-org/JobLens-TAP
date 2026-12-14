package vizapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/usergroups"
)

// 单实例试点：重启只会收回授权，不会把旧授权迁移到新执行。
// 只保留随机 Bearer 的摘要。每份授权拥有独立的附件和操作表。
type profileGrant struct {
	id, owner, cluster, jobID string
	groups                    []string
	ref                       service.ProfileJobRef
	expires                   time.Time
	ctx                       context.Context
	cancel                    context.CancelFunc

	mu         sync.Mutex
	attachment string
	runs       map[string]*profileRun
}

type profileAgent struct {
	*profileStreamHandler
	mu     sync.Mutex
	grants map[[32]byte]*profileGrant
}

type attemptAuthorizerAPI interface {
	AuthorizeProfileAttempt(context.Context, jobs.JobAccessRequest) (string, scheduler.CondorAttempt, error)
}

func (a *profileAgent) resolve(ctx context.Context, g *profileGrant) (service.ProfileJobRef, error) {
	var zero service.ProfileJobRef
	authz, ok := a.deps.Jobs.(attemptAuthorizerAPI)
	if !ok || a.deps.Config == nil || a.deps.Config.Viz.ProfileCaptureCluster == "" || g.cluster != a.deps.Config.Viz.ProfileCaptureCluster || a.triggerToken(g.cluster) == "" {
		return zero, errors.New("dependency_unavailable")
	}
	tag, attempt, err := authz.AuthorizeProfileAttempt(ctx, jobs.JobAccessRequest{Username: g.owner, ClusterName: g.cluster, JobID: g.jobID, Groups: g.groups, LiveOnly: true})
	if errors.Is(err, jobs.ErrJobNotVisible) {
		return zero, errors.New("forbidden")
	}
	if errors.Is(err, scheduler.ErrAmbiguousJob) {
		return zero, errors.New("ambiguous_target")
	}
	if err != nil {
		return zero, errors.New("dependency_unavailable")
	}
	if tag == "" || !strings.HasPrefix(attempt.GlobalID, tag+"#"+g.jobID+"#") {
		return zero, errors.New("execution_unverified")
	}
	ref, err := a.relay.ResolveAgentJob(ctx, a.deps.Config.Viz.ProfileAgentURL, a.triggerToken(g.cluster), g.jobID)
	if err != nil {
		return zero, errors.New(asRelayError(err).Code)
	}
	if ref.Cluster != g.cluster || ref.Schedd != tag || ref.Owner != g.owner || ref.Attempt != attempt || (g.ref.ExecutionID != "" && ref != g.ref) {
		return zero, errors.New("execution_unverified")
	}
	return ref, nil
}

func (a *profileAgent) grantResource(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user := AuthUser(c)
	if user == nil || !containsString(user.Permissions, "joblens:user") {
		c.AbortWithStatusJSON(403, gin.H{"code": "forbidden"})
		return
	}
	if c.Request.Method != http.MethodGet && !validateSessionCSRF(c, AuthDeps{Auth: a.deps.Auth}) {
		return
	}
	if c.Request.Method == http.MethodPost {
		var req struct {
			Cluster string `json:"cluster"`
			JobID   string `json:"job_id"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		if c.ShouldBindJSON(&req) != nil || req.Cluster == "" || !captureNativeID.MatchString(req.JobID) {
			c.JSON(400, gin.H{"code": "invalid_request"})
			return
		}
		g := &profileGrant{id: rand.Text(), owner: user.Username, cluster: req.Cluster, jobID: req.JobID, groups: usergroups.SessionGroups(user), runs: make(map[string]*profileRun)}
		ref, err := a.resolve(c.Request.Context(), g)
		if err != nil {
			status := http.StatusConflict
			switch err.Error() {
			case "forbidden":
				status = 403
			case "dependency_unavailable", "upstream_unavailable", "upstream_timeout":
				status = 503
			}
			c.JSON(status, gin.H{"code": err.Error()})
			return
		}
		g.ref = ref
		token := rand.Text() + rand.Text()
		digest := sha256.Sum256([]byte(token))
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.grants) >= 128 {
			c.JSON(429, gin.H{"code": "rate_limited"})
			return
		}
		g.expires = time.Now().UTC().Add(10 * time.Minute)
		g.ctx, g.cancel = context.WithDeadline(context.Background(), g.expires)
		a.grants[digest] = g
		context.AfterFunc(g.ctx, func() { a.mu.Lock(); delete(a.grants, digest); a.mu.Unlock() })
		c.JSON(200, gin.H{"id": g.id, "token": token, "expires_at": g.expires})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	items := []gin.H{}
	for digest, g := range a.grants {
		if g.owner != user.Username || g.ctx.Err() != nil {
			continue
		}
		if c.Request.Method == http.MethodDelete && g.id == c.Param("id") {
			delete(a.grants, digest)
			g.cancel()
			c.JSON(200, gin.H{"revoked": true})
			return
		}
		items = append(items, gin.H{"id": g.id, "cluster": g.cluster, "job_id": g.jobID, "expires_at": g.expires})
	}
	if c.Request.Method == http.MethodDelete {
		c.JSON(404, gin.H{"code": "not_found"})
		return
	}
	c.JSON(200, gin.H{"grants": items})
}

type grantContextKey struct{}

func (a *profileAgent) bearer(handler http.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		auth := c.Request.Header.Values("Authorization")
		var g *profileGrant
		if len(auth) == 1 && strings.HasPrefix(auth[0], "Bearer ") {
			a.mu.Lock()
			g = a.grants[sha256.Sum256([]byte(strings.TrimPrefix(auth[0], "Bearer ")))]
			a.mu.Unlock()
		}
		if g == nil || g.ctx.Err() != nil {
			c.Header("WWW-Authenticate", "Bearer")
			c.AbortWithStatus(401)
			return
		}
		// 长观测独立于普通请求的 30 秒写截止，且不超过本次委托寿命。
		deadline := minTimeForProfile(time.Now().Add(100*time.Second), g.expires)
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(deadline)
		ctx, cancel := context.WithDeadline(c.Request.Context(), deadline)
		defer cancel()
		unwatch := context.AfterFunc(g.ctx, cancel)
		defer unwatch()
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		handler.ServeHTTP(c.Writer, c.Request.WithContext(context.WithValue(ctx, grantContextKey{}, g)))
	}
}

func minTimeForProfile(one, two time.Time) time.Time {
	if one.Before(two) {
		return one
	}
	return two
}
