// Condor 单节点试点：GET 订阅已在采的实例，POST 为作业属主限时启动一个
// 节点预设并跟随结果。共用实时归属检查、并发配额和写期限。两条路径都不改
// 持久选择，也不实现 Agent grant、attach 或组租约。
package vizapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/middleware"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/usergroups"
)

const (
	// ProfileStreamPath 是 Spectra 侧的 profile 流入口（与 middleware 的
	// 日志/写期限豁免表共用同一路径常量）。
	ProfileStreamPath = middleware.ProfileStreamPath
	// ProfileCollectorsPath 列出目标节点已配置的采集器实例（只读发现）。
	ProfileCollectorsPath = "/api/v2/joblens/profiles/collectors"

	// profileFormatNDJSON 是首版唯一允许的格式。
	profileFormatNDJSON = "ndjson"

	profileCopyBuffer = 32 << 10
)

// ProfileJobAuthorizer 是作业归属校验接缝；生产装配为 *jobs.Service，
// 语义（无会话 401 / 非属主 403）与详情流一致。
type ProfileJobAuthorizer interface {
	AuthorizeProfileJob(ctx context.Context, req jobs.JobAccessRequest) (string, error)
}

// ProfileStreamDeps 是 profile 流路由的依赖。
type ProfileStreamDeps struct {
	ESManager *repository.ClientManager
	Auth      *auth.Store
	Config    *config.Config
	Cluster   *cluster.Manager
	// Relay 可在测试中替换；nil 时使用默认的中继客户端。
	Relay *service.ProfileRelay
	// Jobs 是归属校验；nil 时该路由失败关闭。
	Jobs ProfileJobAuthorizer
}

// RegisterProfileStreamRoutes 注册 profile 流入口（挂在 /api/v2 组下）。
func RegisterProfileStreamRoutes(rg *gin.RouterGroup, deps ProfileStreamDeps) {
	h := &profileStreamHandler{deps: deps, relay: deps.Relay}
	if h.relay == nil {
		h.relay = service.NewProfileRelay()
	}
	total, subject := 8, 2
	writeTimeout := 10 * time.Second
	if deps.Config != nil {
		viz := deps.Config.Viz
		total, subject = viz.ProfileStreamTotal, viz.ProfileStreamSubject
		writeTimeout = viz.ProfileStreamWriteTimeout
	}
	h.gate = newProfileStreamGate(total, subject)
	h.writeTimeout = writeTimeout
	h.registerProfileAgent(rg)
	rg.GET("/joblens/profiles/stream", h.stream)
	rg.POST("/joblens/profiles/capture", h.capture)
	rg.GET("/joblens/profiles/collectors", h.collectors)
}

type profileStreamHandler struct {
	deps         ProfileStreamDeps
	relay        *service.ProfileRelay
	gate         *profileStreamGate
	writeTimeout time.Duration
}

// stream 处理 GET /api/v2/joblens/profiles/stream。
//
// 查询参数：
//
//	cluster    逻辑集群名（必填；用于归属校验与节点令牌）
//	job_id     Condor 完整原生作业号，如 "517.0"（原样透传，不做数字化）
//	collector  节点侧采集器实例名（必填；不允许任何内置默认）
//	format     仅允许 ndjson（首版）
func (h *profileStreamHandler) stream(c *gin.Context) {
	collector := strings.TrimSpace(c.Query("collector"))
	format := strings.TrimSpace(c.Query("format"))
	if collector == "" || (format != "" && format != profileFormatNDJSON) {
		h.fail(c, http.StatusBadRequest, "invalid_request", "collector is required; only ndjson is supported", false)
		return
	}
	h.serveProfile(c, collector, 0)
}

var captureNativeID = regexp.MustCompile(`^[0-9]+[.][0-9]+$`)

// capture 只创建预先配置的限时探针，不写持久采集选择，不接受调用方传入节点或探针参数。
func (h *profileStreamHandler) capture(c *gin.Context) {
	cfg := h.deps.Config
	if cfg == nil || cfg.Viz.ProfileCaptureCluster == "" {
		h.fail(c, 503, "dependency_unavailable", "online capture is not configured", false)
		return
	}
	user := AuthUser(c)
	if user == nil || !containsString(user.Permissions, "joblens:user") {
		h.fail(c, 403, "forbidden", "a user session is required", false)
		return
	}
	if !validateSessionCSRF(c, AuthDeps{Auth: h.deps.Auth}) {
		return
	}
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil || len(q) != 4 || len(q["cluster"]) != 1 || len(q["job_id"]) != 1 || len(q["preset"]) != 1 || len(q["duration_ms"]) != 1 || !captureNativeID.MatchString(q.Get("job_id")) {
		h.fail(c, 400, "invalid_request", "expected cluster, job_id, preset and duration_ms", false)
		return
	}
	if q.Get("cluster") != cfg.Viz.ProfileCaptureCluster {
		h.fail(c, 403, "forbidden", "capture is not enabled for this cluster", false)
		return
	}
	ms, err := strconv.Atoi(q.Get("duration_ms"))
	if err != nil || ms < 100 || ms > 60000 {
		h.fail(c, 400, "invalid_request", "duration_ms must be 100..60000", false)
		return
	}
	preset := q.Get("preset")
	if !knownPreset(preset) {
		h.fail(c, 400, "invalid_request", "unsupported capture preset", false)
		return
	}
	h.serveProfile(c, preset, ms)
}

func knownPreset(name string) bool {
	switch name {
	case "point-getrusage", "span-wall", "file-io", "on-cpu", "off-cpu":
		return true
	}
	return false
}

// durationMS 为零表示只订阅已在采的实例；非零表示用给定预设临时启动一次采集。
func (h *profileStreamHandler) serveProfile(c *gin.Context, collector string, durationMS int) {
	// 清写截止必须放在最前面：慢握手后的流前错误也要写得出去。
	h.clearWriteDeadline(c)
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	user := AuthUser(c)
	if user == nil {
		h.fail(c, http.StatusUnauthorized, "unauthorized", "authentication is required", false)
		return
	}

	clusterName := strings.TrimSpace(c.Query("cluster"))
	if clusterName == "" {
		h.fail(c, http.StatusBadRequest, "invalid_request", "cluster is required to authorize the job", false)
		return
	}
	nativeID := strings.TrimSpace(c.Query("job_id"))
	if nativeID == "" || strings.ContainsAny(nativeID, " \t\r\n") {
		h.fail(c, http.StatusBadRequest, "invalid_request", "job_id must be a native scheduler job id", false)
		return
	}
	format := profileFormatNDJSON
	base := ""
	if h.deps.Config != nil {
		base = h.deps.Config.Viz.ProfileAgentURL
	}
	if base == "" {
		h.fail(c, http.StatusServiceUnavailable, "profile_agent_unconfigured", "no profile agent endpoint is configured", false)
		return
	}

	// 归属校验只接受实时运行作业：不可见 403，上游异常 500。放在配额之前，
	// 未授权请求不能占用流名额。
	if h.deps.Jobs == nil {
		slog.Error("profile stream: job authorizer is not wired")
		h.fail(c, http.StatusInternalServerError, "internal_error", "authorization is unavailable", false)
		return
	}
	schedd, err := h.deps.Jobs.AuthorizeProfileJob(ctx, jobs.JobAccessRequest{
		ClusterName: clusterName,
		Username:    user.Username,
		JobID:       nativeID,
		Groups:      usergroups.SessionGroups(user),
		IsAdmin:     durationMS == 0 && user.IsAdmin,
	})
	if err != nil {
		if errors.Is(err, scheduler.ErrAmbiguousJob) {
			h.fail(c, http.StatusConflict, "ambiguous_target", "multiple running jobs match this id", false)
			return
		}
		if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
			h.fail(c, http.StatusForbidden, "forbidden", "job is not visible", false)
			return
		}
		slog.Warn("profile stream: job authorization failed", "cluster", clusterName, "job_id", nativeID, "error", err)
		h.fail(c, http.StatusInternalServerError, "internal_error", "job authorization is unavailable", false)
		return
	}

	release, ok := h.gate.acquire(user.Username)
	if !ok {
		c.Header("Retry-After", "2")
		h.fail(c, http.StatusTooManyRequests, "rate_limited", "concurrent profile stream quota is full", true)
		return
	}
	defer release()

	token := h.triggerToken(clusterName)

	// 路由表前置判定：实例是否存在、通道是否直连 StreamWriter、format 是否支持，
	// 全部在开流之前回答，不用 streams/open 试错。
	if durationMS > 0 {
		if token == "" {
			h.fail(c, 503, "dependency_unavailable", "node authentication is not configured", false)
			return
		}
	} else if rejection := h.preflight(ctx, base, token, collector, format); rejection != nil {
		h.writeRelayError(c, rejection, "preflight")
		return
	}

	ref, err := h.relay.ResolveJob(ctx, base, token, "condor", nativeID)
	if err != nil {
		h.writeRelayError(c, err, "resolve")
		return
	}

	if schedd == "" || ref.Schedd != schedd {
		h.fail(c, http.StatusConflict, "execution_unverified", "the node job does not match the authorized schedd", false)
		return
	}

	var resp *http.Response
	if durationMS > 0 {
		if ref.Owner != user.Username {
			h.fail(c, 409, "execution_unverified", "the node owner does not match the current user", false)
			return
		}
		followCtx, stop := context.WithTimeout(ctx, 85*time.Second)
		defer stop()
		resp, err = h.relay.OpenCapture(followCtx, base, token, ref, collector, durationMS)
	} else {
		resp, err = h.relay.OpenStream(ctx, base, token, ref.JobID, ref.ExecutionID, collector, format)
	}
	if err != nil {
		h.writeRelayError(c, err, "open")
		return
	}
	defer resp.Body.Close()
	headers := c.Writer.Header()
	headers.Set("Content-Type", "application/x-ndjson")
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Accel-Buffering", "no")
	headers.Set("X-JobLens-Job-Id", ref.JobID)
	if durationMS > 0 {
		headers.Set("X-JobLens-Capture-Id", resp.Header.Get("X-JobLens-Capture-Id"))
		headers.Set("X-JobLens-Execution-Id", ref.ExecutionID)
		headers.Set("X-JobLens-Preset", collector)
	} else {
		headers.Set("X-JobLens-Stream-Id", resp.Header.Get("X-JobLens-Stream-Id"))
		headers.Set("X-JobLens-Collector", collector)
		headers.Set("X-JobLens-Format", format)
	}
	c.Status(http.StatusOK)

	started := time.Now()
	var bytes, frames int64
	buf := make([]byte, profileCopyBuffer)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			for _, b := range buf[:n] {
				if b == '\n' {
					frames++
				}
			}
			// 每次写前刷新滚动期限：停读的客户端只能在期限内占住这一块写。
			if !h.armWriteDeadline(c) {
				cancel()
				return
			}
			if _, writeErr := c.Writer.Write(buf[:n]); writeErr != nil {
				// 客户端断开或写超时：取消上游读并归还节点订阅。
				slog.Info("profile stream: downstream write failed", "job_id", ref.JobID, "error", writeErr)
				cancel()
				return
			}
			if flusher, ok := c.Writer.(http.Flusher); ok {
				flusher.Flush()
			}
			bytes += int64(n)
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, context.Canceled) {
				slog.Info("profile stream: upstream read ended with error", "job_id", ref.JobID, "error", readErr)
			}
			break
		}
	}

	slog.Info("profile stream finished",
		"cluster", clusterName,
		"native_job_id", nativeID,
		"job_id", ref.JobID,
		"collector", collector,
		"stream_id", resp.Header.Get("X-JobLens-Stream-Id"),
		"bytes", bytes,
		"frames", frames,
		"duration_ms", time.Since(started).Milliseconds(),
	)
}

// collectors 处理 GET /api/v2/joblens/profiles/collectors：以节点
// streams/routes 为准，列出每个采集器实例的每个通道、writer 绑定与可开流判定。
// 不再从 collectors/status 拼猜：路由表是节点自己的真实配置视图。
func (h *profileStreamHandler) collectors(c *gin.Context) {
	user := AuthUser(c)
	if user == nil {
		h.fail(c, http.StatusUnauthorized, "unauthorized", "authentication is required", false)
		return
	}
	clusterName := strings.TrimSpace(c.Query("cluster"))
	if clusterName == "" {
		h.fail(c, http.StatusBadRequest, "invalid_request", "cluster is required to resolve the node token", false)
		return
	}
	base := ""
	if h.deps.Config != nil {
		base = h.deps.Config.Viz.ProfileAgentURL
	}
	if base == "" {
		h.fail(c, http.StatusServiceUnavailable, "profile_agent_unconfigured", "no profile agent endpoint is configured", false)
		return
	}
	token := h.triggerToken(clusterName)
	ctx := c.Request.Context()

	caps, err := h.relay.Capabilities(ctx, base, token)
	if err != nil {
		h.writeRelayError(c, err, "capabilities")
		return
	}
	routes, err := h.relay.ProfileRoutes(ctx, base, token)
	if err != nil {
		h.writeRelayError(c, err, "routes")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status": "ok",
		"node":   caps,
		"routes": routes,
	})
}

// preflight 用节点路由表回答“这个实例、这个 format 现在能不能开流”。
// 返回 nil 表示可以开流；否则是可直接写给调用方的公开错误。
func (h *profileStreamHandler) preflight(ctx context.Context, base, token, collector, format string) *service.ProfileRelayError {
	caps, err := h.relay.Capabilities(ctx, base, token)
	if err != nil {
		return asRelayError(err)
	}
	if !caps.ProfileStreamReady {
		return &service.ProfileRelayError{
			Status: http.StatusServiceUnavailable, Code: "dependency_unavailable",
			Message: "the node profile relay is not enabled (profile_stream_ready=false)",
		}
	}
	routes, err := h.relay.ProfileRoutes(ctx, base, token)
	if err != nil {
		return asRelayError(err)
	}
	var route *service.NodeRoute
	for i := range routes {
		if routes[i].Name == collector {
			route = &routes[i]
			break
		}
	}
	if route == nil {
		return &service.ProfileRelayError{
			Status: http.StatusNotFound, Code: "profile_not_found",
			Message: fmt.Sprintf("collector %q is not configured on that node", collector),
		}
	}
	if !route.RouteOK {
		reason := strings.TrimSpace(route.RouteError)
		if reason == "" {
			reason = "the node reported no output route"
		}
		return &service.ProfileRelayError{
			Status: http.StatusConflict, Code: "profile_unavailable",
			Message: fmt.Sprintf("collector %q has no usable output route: %s", collector, reason),
		}
	}
	if route.Scope != "job" {
		return &service.ProfileRelayError{
			Status: http.StatusConflict, Code: "profile_unavailable",
			Message: fmt.Sprintf("collector %q is %s-scoped; only job-scoped collectors can be relayed", collector, route.Scope),
		}
	}
	var channel *service.NodeChannel
	for i := range route.Channels {
		if route.Channels[i].Kind == "document" {
			channel = &route.Channels[i]
			break
		}
	}
	if channel == nil {
		return &service.ProfileRelayError{
			Status: http.StatusConflict, Code: "profile_unavailable",
			Message: fmt.Sprintf("collector %q has no document channel", collector),
		}
	}
	if len(channel.Writers) == 0 {
		return &service.ProfileRelayError{
			Status: http.StatusConflict, Code: "profile_unavailable",
			Message: fmt.Sprintf("collector %q document channel has no writer", collector),
		}
	}
	if channel.DirectWriter == nil {
		return &service.ProfileRelayError{
			Status: http.StatusConflict, Code: "profile_unavailable",
			Message: fmt.Sprintf("collector %q document channel has non-stream writers only", collector),
		}
	}
	if !channel.Stream {
		return &service.ProfileRelayError{
			Status: http.StatusConflict, Code: "profile_unavailable",
			Message: fmt.Sprintf("collector %q document channel is not wired to a stream writer", collector),
		}
	}
	for _, supported := range channel.Formats {
		if supported == format {
			return nil
		}
	}
	return &service.ProfileRelayError{
		Status: http.StatusConflict, Code: "profile_unavailable",
		Message: fmt.Sprintf("collector %q document channel does not support format %s", collector, format),
	}
}

// asRelayError 把底层错误收敛成带公开错误码的形态（已映射的保持原样）。
func asRelayError(err error) *service.ProfileRelayError {
	if relayErr, ok := err.(*service.ProfileRelayError); ok {
		return relayErr
	}
	return &service.ProfileRelayError{
		Status: http.StatusBadGateway, Code: "upstream_unavailable", Message: "the node request failed",
	}
}

// triggerToken 取节点统一鉴权令牌：集群 scheme 的 extra.trigger_token 优先，
// 未配置集群元数据时回落到进程级兜底值。空串表示不注入（未启用鉴权的节点）。
func (h *profileStreamHandler) triggerToken(clusterName string) string {
	if h.deps.Cluster != nil && clusterName != "" {
		if meta, ok := h.deps.Cluster.Get(clusterName); ok && meta.TriggerToken != "" {
			return meta.TriggerToken
		}
	}
	if h.deps.Config != nil {
		return h.deps.Config.Viz.ProfileTriggerToken
	}
	return ""
}

func (h *profileStreamHandler) writeRelayError(c *gin.Context, err error, stage string) {
	relayErr, ok := err.(*service.ProfileRelayError)
	if !ok {
		relayErr = &service.ProfileRelayError{
			Status: http.StatusBadGateway, Code: "upstream_unavailable",
			Message: "the node request failed",
		}
	}
	slog.Warn("profile stream: relay request failed", "stage", stage, "code", relayErr.Code, "error", err)
	h.fail(c, relayErr.Status, relayErr.Code, relayErr.Message, relayErr.Retryable)
}

// clearWriteDeadline 清掉本次响应的绝对写截止（同一个 http.Server 只有一条）。
// ErrNotSupported 只可能出现在没有 net/http 连接能力的测试 writer 上。
func (h *profileStreamHandler) clearWriteDeadline(c *gin.Context) {
	if err := http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{}); err != nil {
		slog.Debug("profile stream: could not clear the write deadline", "error", err)
	}
}

// armWriteDeadline 为下一次写设置滚动进度期限。返回 false 表示 writer 不支持
// 且不是可忽略的 ErrNotSupported，调用方应终止流。
func (h *profileStreamHandler) armWriteDeadline(c *gin.Context) bool {
	timeout := h.writeTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	err := http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(timeout))
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		return true
	}
	slog.Warn("profile stream: could not set the write progress deadline", "error", err)
	return false
}

// fail 按 §3.3 的公开形状写流前错误体（带滚动期限，避免慢握手后写不出去）。
func (h *profileStreamHandler) fail(c *gin.Context, status int, code, message string, retryable bool) {
	h.armWriteDeadline(c)
	c.JSON(status, gin.H{"code": code, "message": message, "retryable": retryable})
}

// profileStreamGate 是 profile 流的并发闸：全局与单调用方两层，非阻塞。
type profileStreamGate struct {
	mu        sync.Mutex
	total     int
	subject   int
	active    int
	bySubject map[string]int
}

func newProfileStreamGate(total, subject int) *profileStreamGate {
	if total < 1 {
		total = 1
	}
	if subject < 1 {
		subject = 1
	}
	return &profileStreamGate{total: total, subject: subject, bySubject: make(map[string]int)}
}

// acquire 尝试占一个名额；失败不排队（调用方回 429）。
func (g *profileStreamGate) acquire(subject string) (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active >= g.total || g.bySubject[subject] >= g.subject {
		return nil, false
	}
	g.active++
	g.bySubject[subject]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.active--
		if n := g.bySubject[subject] - 1; n > 0 {
			g.bySubject[subject] = n
		} else {
			delete(g.bySubject, subject)
		}
	}, true
}
