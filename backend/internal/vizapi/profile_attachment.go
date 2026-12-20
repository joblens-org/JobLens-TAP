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
	"github.com/joblens/tap/internal/viz/share"
)

// 使用门户现有 Agent Token 的用户和组。只在内存中记录本次执行和操作回执，
// attach_id 不是凭据，令牌轮换或作业重排后不能沿用。
type profileIdentity struct {
	owner  string
	groups []string
	digest [sha256.Size]byte
}

type profileAttachment struct {
	profileIdentity
	cluster, jobID, attachment string
	ref                        service.ProfileJobRef
	expires                    time.Time
	ctx                        context.Context
	mu                         sync.Mutex
	runs                       map[string]*profileRun
}

type profileAgent struct {
	*profileStreamHandler
	registry *service.ServiceRegistryClient
	mu       sync.Mutex
	bindings map[string]*profileAttachment
}

type attemptAuthorizerAPI interface {
	AuthorizeProfileAttempt(context.Context, jobs.JobAccessRequest) (string, scheduler.CondorAttempt, error)
}

func (a *profileAgent) resolve(ctx context.Context, g *profileAttachment) (service.ProfileJobRef, error) {
	var zero service.ProfileJobRef
	authz, ok := a.deps.Jobs.(attemptAuthorizerAPI)
	if !ok || a.deps.Config == nil || a.triggerToken(g.cluster) == "" {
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
	base := a.deps.Config.Viz.ProfileAgentURL
	if base == "" {
		base, err = a.registry.ProfileNodeURL(ctx, attempt.RemoteHost)
		if err != nil {
			return zero, errors.New("dependency_unavailable")
		}
	}
	if g.ref.Endpoint != "" && g.ref.Endpoint != base {
		return zero, errors.New("execution_unverified")
	}
	ref, err := a.relay.ResolveAgentJob(ctx, base, a.triggerToken(g.cluster), g.jobID)
	ref.Endpoint = base
	if err != nil {
		return zero, errors.New(asRelayError(err).Code)
	}
	if ref.Cluster != g.cluster || ref.Schedd != tag || ref.Owner != g.owner || ref.Attempt != attempt || (g.ref.ExecutionID != "" && ref != g.ref) {
		return zero, errors.New("execution_unverified")
	}
	return ref, nil
}

type profileIdentityKey struct{}

func (a *profileAgent) bearer(handler http.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		headers := c.Request.Header.Values("Authorization")
		if len(headers) != 1 || !strings.HasPrefix(headers[0], "Bearer ") || a.deps.Store == nil {
			c.Header("WWW-Authenticate", "Bearer")
			c.AbortWithStatus(401)
			return
		}
		token := strings.TrimPrefix(headers[0], "Bearer ")
		ctx := c.Request.Context()
		row, err := a.deps.Store.GetAgentTokenByToken(ctx, token)
		if err != nil {
			c.AbortWithStatus(503)
			return
		}
		if !share.AgentTokenValid(row) || row.Username == "" {
			c.Header("WWW-Authenticate", "Bearer")
			c.AbortWithStatus(401)
			return
		}
		_ = a.deps.Store.TouchAgentToken(ctx, token)
		who := profileIdentity{owner: row.Username, groups: share.ParseUserGroups(row.UserGroups), digest: sha256.Sum256([]byte(token))}
		deadline := time.Now().Add(100 * time.Second)
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(deadline)
		ctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		handler.ServeHTTP(c.Writer, c.Request.WithContext(context.WithValue(ctx, profileIdentityKey{}, who)))
	}
}

func (a *profileAgent) attach(ctx context.Context, who profileIdentity, args attachArgs) (map[string]any, error) {
	if args.Cluster == "" || !captureNativeID.MatchString(args.JobID) {
		return nil, errors.New("invalid_request")
	}
	g := &profileAttachment{profileIdentity: who, cluster: args.Cluster, jobID: args.JobID}
	ref, err := a.resolve(ctx, g)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, old := range a.bindings {
		if old.digest == who.digest && old.cluster == args.Cluster && old.jobID == args.JobID && old.ref == ref && old.ctx.Err() == nil {
			return old.receipt(), nil
		}
	}
	if len(a.bindings) >= 128 {
		return nil, errors.New("rate_limited")
	}
	g.attachment = rand.Text()
	g.ref = ref
	g.runs = make(map[string]*profileRun)
	g.expires = time.Now().UTC().Add(10 * time.Minute)
	lifetime, cancel := context.WithDeadline(context.Background(), g.expires)
	g.ctx = lifetime
	a.bindings[g.attachment] = g
	context.AfterFunc(lifetime, func() { cancel(); a.mu.Lock(); delete(a.bindings, g.attachment); a.mu.Unlock() })
	return g.receipt(), nil
}

func (g *profileAttachment) receipt() map[string]any {
	return map[string]any{"attach_id": g.attachment, "job_id": g.jobID, "cluster": g.cluster, "expires_at": g.expires}
}

// 观测可在发起请求结束后继续。撤销、轮换或过期时，取消跟读并由 Close 请求节点停止。
func (a *profileAgent) watchToken(ctx context.Context, g *profileAttachment, stop context.CancelFunc) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			lookup, done := context.WithTimeout(ctx, 2*time.Second)
			row, err := a.deps.Store.GetAgentToken(lookup, g.owner)
			done()
			if err != nil || !share.AgentTokenValid(row) || sha256.Sum256([]byte(row.Token)) != g.digest {
				stop()
				return
			}
		}
	}
}
