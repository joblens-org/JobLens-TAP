package vizapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP 仅持有本次执行的短授权。历史 Agent token 和浏览器 cookie 都不能调用工具。
func (h *profileStreamHandler) registerProfileAgent(rg *gin.RouterGroup) {
	a := &profileAgent{profileStreamHandler: h, grants: make(map[[sha256.Size]byte]*profileGrant)}
	rg.POST("/joblens/mcp-grants", a.grantResource)
	rg.GET("/joblens/mcp-grants", a.grantResource)
	rg.DELETE("/joblens/mcp-grants/:id", a.grantResource)
	s := mcp.NewServer(&mcp.Implementation{Name: "joblens-profile", Version: "0.1.0"}, &mcp.ServerOptions{
		GetSessionID: func() string { return "" }, // 无状态传输，不让客户端额外开 SSE 或删除虚构会话。
	})
	profileTool(s, a, "attach_job", "核对当前 Condor 作业及执行尝试。先用完整原生号绑定，再将 attach_id 用于其他工具。", a.attach)
	profileTool(s, a, "get_job_metrics", "读取已绑定作业在 ES 的 CPU、RSS 和 I/O 速率摘要。无数据或上游不可用不等于零。", a.metrics)
	profileTool(s, a, "list_profile_capabilities", "查询节点实际启用的短时观测预设，不启动探针；配置可用不保证有命中。", a.capabilities)
	profileTool(s, a, "capture_profile", "运行一个短时观测。每次新观测使用新 operation_id；重复相同参数取回原结果。background=true 提前返回，可用 stop_profile 停止。按 status 和 quality_issues 判断覆盖，勿将缺样当零。", a.captureProfile)
	profileTool(s, a, "stop_profile", "停止本次授权下的指定 operation_id，等待终态并检查 released；不改变持久采集。", a.stopProfile)
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		rg.Handle(method, "/joblens/mcp", a.bearer(transport))
	}
}

type attachArgs struct {
	Cluster string `json:"cluster"`
	JobID   string `json:"job_id" jsonschema:"完整 Condor 作业号，例如 525.0"`
}
type attachmentArgs struct {
	AttachID string `json:"attach_id"`
}
type metricsArgs struct {
	AttachID string `json:"attach_id"`
	Seconds  int    `json:"seconds" jsonschema:"回看秒数 1 至 86400"`
}

func profileTool[T any](s *mcp.Server, a *profileAgent, name, description string, call func(context.Context, *profileGrant, T) (map[string]any, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, input T) (*mcp.CallToolResult, any, error) {
		g, ok := ctx.Value(grantContextKey{}).(*profileGrant)
		if !ok || g.ctx.Err() != nil {
			return nil, nil, errors.New("grant_expired")
		}
		if _, err := a.resolve(ctx, g); err != nil {
			return nil, nil, err
		}
		result, err := call(ctx, g, input)
		if g.ctx.Err() != nil {
			return nil, nil, errors.New("grant_expired")
		}
		return nil, result, err
	})
}

func (a *profileAgent) attach(_ context.Context, g *profileGrant, args attachArgs) (map[string]any, error) {
	if args.Cluster != g.cluster || args.JobID != g.jobID {
		return nil, errors.New("forbidden")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.attachment == "" {
		g.attachment = rand.Text()
	}
	return map[string]any{"attach_id": g.attachment, "job_id": g.jobID, "cluster": g.cluster, "expires_at": g.expires}, nil
}

func (g *profileGrant) bound(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return id != "" && id == g.attachment && g.ctx.Err() == nil
}

func (a *profileAgent) metrics(ctx context.Context, g *profileGrant, args metricsArgs) (map[string]any, error) {
	if !g.bound(args.AttachID) {
		return nil, errors.New("invalid_attachment")
	}
	if args.Seconds < 1 || args.Seconds > 86400 {
		return nil, errors.New("invalid_window")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	result, err := profileMetrics(ctx, a.deps, g.owner, g.cluster, g.jobID, g.ref.Schedd, g.groups, args.Seconds, time.Unix(g.ref.Attempt.StartedAt, 0))
	if err != nil {
		return map[string]any{"status": "unavailable"}, nil
	}
	return result, nil
}

func (a *profileAgent) presets(ctx context.Context, g *profileGrant) ([]string, error) {
	names, err := a.relay.CapturePresets(ctx, a.deps.Config.Viz.ProfileAgentURL, a.triggerToken(g.cluster))
	if err != nil {
		return nil, errors.New("dependency_unavailable")
	}
	out := []string{}
	for _, p := range names {
		if knownPreset(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (a *profileAgent) capabilities(ctx context.Context, g *profileGrant, args attachmentArgs) (map[string]any, error) {
	if !g.bound(args.AttachID) {
		return nil, errors.New("invalid_attachment")
	}
	names, err := a.presets(ctx, g)
	if err != nil {
		return nil, err
	}
	return map[string]any{"presets": names, "min_duration_ms": 100, "max_duration_ms": 60000, "max_records": 64, "active_per_job": 1}, nil
}
