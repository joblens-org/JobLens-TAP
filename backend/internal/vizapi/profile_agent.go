package vizapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/service"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 复用 Agent API 的用户令牌，客户端只需设置标准 Bearer 头。
func (h *profileStreamHandler) registerProfileAgent(rg *gin.RouterGroup) {
	a := &profileAgent{profileStreamHandler: h, bindings: make(map[string]*profileAttachment)}
	if cfg := h.deps.Config; cfg != nil {
		a.registry = service.NewServiceRegistryClient(cfg.ServiceRegistryURL, cfg.ServiceRegistryTimeout)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "joblens-profile", Version: "0.1.0"}, &mcp.ServerOptions{
		GetSessionID: func() string { return "" }, // 无状态传输，不让客户端额外开 SSE 或删除虚构会话。
	})
	mcp.AddTool(s, &mcp.Tool{Name: "attach_job", Description: "核对当前 Condor 作业及执行尝试。先用完整原生号绑定，再将 attach_id 用于其他工具。"}, func(ctx context.Context, _ *mcp.CallToolRequest, input attachArgs) (*mcp.CallToolResult, any, error) {
		who, ok := ctx.Value(profileIdentityKey{}).(profileIdentity)
		if !ok {
			return profileToolFailure("unauthorized", ""), nil, nil
		}
		result, err := a.attach(ctx, who, input)
		if err != nil {
			return profileToolFailure(err.Error(), ""), nil, nil
		}
		return nil, result, nil
	})
	profileTool(s, a, "get_job_metrics", "读取已绑定作业在 ES 的 CPU、RSS 和 I/O 速率摘要。无数据或上游不可用不等于零。", a.metrics)
	profileTool(s, a, "list_profile_capabilities", "查询节点实际启用的短时观测预设，不启动探针；配置可用不保证有命中。", a.capabilities)
	profileTool(s, a, "capture_profile", "运行一个短时观测。每次新观测使用新 operation_id；重复相同参数取回原结果。background=true 提前返回，可用 stop_profile 停止。按 status 和 quality_issues 判断覆盖，勿将缺样当零。", a.captureProfile)
	profileTool(s, a, "stop_profile", "停止本次绑定下的指定 operation_id，等待终态并检查 released；不改变持久采集。", a.stopProfile)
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

func (a metricsArgs) handle() string    { return a.AttachID }
func (a attachmentArgs) handle() string { return a.AttachID }
func (a captureArgs) handle() string    { return a.AttachID }
func (a stopArgs) handle() string       { return a.AttachID }

func profileTool[T interface{ handle() string }](s *mcp.Server, a *profileAgent, name, description string, call func(context.Context, *profileAttachment, T) (map[string]any, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, input T) (*mcp.CallToolResult, any, error) {
		who, ok := ctx.Value(profileIdentityKey{}).(profileIdentity)
		a.mu.Lock()
		g := a.bindings[input.handle()]
		a.mu.Unlock()
		if !ok || g == nil || g.digest != who.digest || g.ctx.Err() != nil {
			return profileToolFailure("invalid_attachment", profileOperationID(input)), nil, nil
		}
		if _, err := a.resolve(ctx, g); err != nil {
			return profileToolFailure(err.Error(), profileOperationID(input)), nil, nil
		}
		result, err := call(ctx, g, input)
		if g.ctx.Err() != nil {
			return profileToolFailure("attachment_expired", profileOperationID(input)), nil, nil
		}
		if err != nil {
			return profileToolFailure(err.Error(), profileOperationID(input)), nil, nil
		}
		return nil, result, nil
	})
}

func profileOperationID(input any) string {
	switch value := input.(type) {
	case captureArgs:
		return value.OperationID
	case stopArgs:
		return value.OperationID
	default:
		return ""
	}
}

// profileToolFailure keeps business failures inside MCP's structured tool
// result. Returning a Go error would turn them into a protocol error and lose
// retryability and operation identity for the Agent.
func profileToolFailure(code, operation string) *mcp.CallToolResult {
	status, retryable := profileErrorClass(code)
	return &mcp.CallToolResult{
		IsError: true,
		StructuredContent: map[string]any{
			"protocol_version": 1,
			"code": code,
			"status": status,
			"retryable": retryable,
			"operation_id": operation,
		},
	}
}

func profileErrorClass(code string) (int, bool) {
	switch code {
	case "invalid_request", "invalid_window":
		return 400, false
	case "protocol_incompatible":
		return 503, false
	case "unauthorized":
		return 401, false
	case "forbidden":
		return 403, false
	case "invalid_attachment", "attachment_expired":
		return 410, false
	case "ambiguous_target", "execution_unverified", "operation_conflict":
		return 409, false
	case "rate_limited":
		return 429, true
	case "request_cancelled":
		return 499, true
	case "profile_unavailable", "dependency_unavailable", "stop_unconfirmed", "capture_incomplete":
		return 503, true
	default:
		return 500, false
	}
}

func (a *profileAgent) metrics(ctx context.Context, g *profileAttachment, args metricsArgs) (map[string]any, error) {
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

func (a *profileAgent) presets(ctx context.Context, g *profileAttachment) ([]string, error) {
	_, err := a.relay.CaptureCapabilities(ctx, g.ref.Endpoint, a.triggerToken(g.cluster))
	if err != nil {
		if relayErr, ok := err.(*service.ProfileRelayError); ok {
			return nil, errors.New(relayErr.Code)
		}
		return nil, errors.New("dependency_unavailable")
	}
	out := []string{}
	names, err := a.relay.CapturePresets(ctx, g.ref.Endpoint, a.triggerToken(g.cluster))
	if err != nil {
		if relayErr, ok := err.(*service.ProfileRelayError); ok {
			return nil, errors.New(relayErr.Code)
		}
		return nil, errors.New("dependency_unavailable")
	}
	for _, p := range names {
		if knownPreset(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (a *profileAgent) capabilities(ctx context.Context, g *profileAttachment, args attachmentArgs) (map[string]any, error) {
	caps, err := a.relay.CaptureCapabilities(ctx, g.ref.Endpoint, a.triggerToken(g.cluster))
	if err != nil {
		if relayErr, ok := err.(*service.ProfileRelayError); ok {
			return nil, errors.New(relayErr.Code)
		}
		return nil, errors.New("dependency_unavailable")
	}
	available, err := a.relay.CapturePresets(ctx, g.ref.Endpoint, a.triggerToken(g.cluster))
	if err != nil {
		if relayErr, ok := err.(*service.ProfileRelayError); ok {
			return nil, errors.New(relayErr.Code)
		}
		return nil, errors.New("dependency_unavailable")
	}
	names := make([]string, 0, len(available))
	for _, name := range available {
		if knownPreset(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	profiles := make([]map[string]any, 0, len(names))
	for _, name := range names {
		if descriptor, ok := publicProfileCapability(name); ok {
			profiles = append(profiles, descriptor)
		}
	}
	return map[string]any{
		"protocol_version": 1,
		// Keep presets for existing clients while adding typed descriptors for
		// clients that need units and coverage semantics.
		"presets": names,
		"profiles": profiles,
		// Duration and one-active-capture are Trigger/Core request semantics;
		// capacity facts below come from the versioned arm endpoint.
		"min_duration_ms": 100,
		"max_duration_ms": 60000,
		"max_records": caps.Limits.MaxRecords,
		"active_per_job": 1,
		"capacity_scope": "per-job capture is serialized; node limits are authoritative",
		"limits": map[string]any{
			"max_active": caps.Limits.MaxActive,
			"max_slots": caps.Limits.MaxSlots,
			"max_records": caps.Limits.MaxRecords,
			"max_record_bytes": caps.Limits.MaxRecordBytes,
			"retention_seconds": caps.Limits.RetentionSecs,
		},
		"follow_supported": caps.FollowSupported,
		"follow_max_readers": caps.FollowMaxReaders,
	}, nil
}
