// profile_stream.go — Spectra 侧 job profile 流的最小入口。
//
// 这是设计稿《Agent Profile 入口契约 v2》B 门的最小切片：给定一个 Condor 原生
// 作业号，定位节点上的唯一本地执行，经节点已合入的 v1 relay
// （GET /joblens/v2/jobs/<JobID>/profile/stream）把 NDJSON 帧原样中继给调用方。
//
// 首版明确不做（均在 B 门后续阶段）：
//   - grant / attach / A1–A4 的组句柄与状态机；
//   - capture start/stop、runtime 组租约、观测窗与数值验收；
//   - framed 通道（节点没有声明 binary 通道，只会回 409 stream_route_unconfigured）。
//
// 该入口只是最小版本：它用 query 参数选目标，没有 A5 返回的签名 URL，也没有
// grant 归属校验。对外契约与 §3.3 的错误词表保持一致，后续接入 attach 时
// 路径会变成 /api/v2/joblens/mcp/attachments/{attach_id}/profiles/{profile_id}/stream。
package vizapi

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/middleware"
	"github.com/joblens/tap/internal/service"
)

const (
	// ProfileStreamPath 是 Spectra 侧的 profile 流入口（与 middleware 的
	// 日志/写期限豁免表共用同一路径常量）。
	ProfileStreamPath = middleware.ProfileStreamPath

	defaultProfileCollector = "basic_profile"
	defaultProfileFormat    = "ndjson"
	// profileFormatNDJSON 是首版唯一允许的格式。
	profileFormatNDJSON = "ndjson"

	profileCopyBuffer = 32 << 10
)

// ProfileStreamDeps 是 profile 流路由的依赖。
type ProfileStreamDeps struct {
	Config  *config.Config
	Cluster *cluster.Manager
	// Relay 可在测试中替换；nil 时使用默认的中继客户端。
	Relay *service.ProfileRelay
}

// RegisterProfileStreamRoutes 注册 profile 流入口（挂在 /api/v2 组下）。
func RegisterProfileStreamRoutes(rg *gin.RouterGroup, deps ProfileStreamDeps) {
	h := &profileStreamHandler{deps: deps, relay: deps.Relay}
	if h.relay == nil {
		h.relay = service.NewProfileRelay()
	}
	rg.GET("/joblens/profiles/stream", h.stream)
}

type profileStreamHandler struct {
	deps  ProfileStreamDeps
	relay *service.ProfileRelay
}

// stream 处理 GET /api/v2/joblens/profiles/stream。
//
// 查询参数：
//
//	cluster    逻辑集群名（可带 ":tag"）；用于取该集群的节点令牌
//	job_id     Condor 完整原生作业号，如 "517.0"（原样透传，不做数字化）
//	collector  节点侧采集器实例名，缺省 basic_profile
//	format     仅允许 ndjson（首版）
func (h *profileStreamHandler) stream(c *gin.Context) {
	base := ""
	if h.deps.Config != nil {
		base = h.deps.Config.Viz.ProfileAgentURL
	}
	if base == "" {
		writeProfileError(c, http.StatusServiceUnavailable, "profile_agent_unconfigured",
			"no profile agent endpoint is configured", false)
		return
	}

	nativeID := strings.TrimSpace(c.Query("job_id"))
	if nativeID == "" || strings.ContainsAny(nativeID, " \t\r\n") {
		writeProfileError(c, http.StatusBadRequest, "invalid_request", "job_id must be a native scheduler job id", false)
		return
	}
	clusterName := strings.TrimSpace(c.Query("cluster"))
	collector := strings.TrimSpace(c.Query("collector"))
	if collector == "" {
		collector = defaultProfileCollector
	}
	format := strings.TrimSpace(c.Query("format"))
	if format == "" {
		format = defaultProfileFormat
	}
	if format != profileFormatNDJSON {
		writeProfileError(c, http.StatusBadRequest, "invalid_request",
			"the first version only relays ndjson", false)
		return
	}

	token := h.triggerToken(clusterName)
	ctx := c.Request.Context()

	ref, err := h.relay.ResolveJob(ctx, base, token, "condor", nativeID)
	if err != nil {
		h.writeRelayError(c, err, "resolve")
		return
	}

	resp, err := h.relay.OpenStream(ctx, base, token, ref.JobID, ref.ExecutionID, collector, format)
	if err != nil {
		h.writeRelayError(c, err, "open")
		return
	}
	defer resp.Body.Close()

	// 同一 http.Server 只有一个绝对写截止（默认 30s）；流式响应只清掉本次的。
	// ErrNotSupported 只可能出现在没有 net/http 连接能力的测试 writer 上。
	if err := http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{}); err != nil {
		slog.Debug("profile stream: could not clear the write deadline", "error", err)
	}

	headers := c.Writer.Header()
	headers.Set("Content-Type", "application/x-ndjson")
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Accel-Buffering", "no")
	headers.Set("X-JobLens-Stream-Id", resp.Header.Get("X-JobLens-Stream-Id"))
	headers.Set("X-JobLens-Job-Id", ref.JobID)
	headers.Set("X-JobLens-Collector", collector)
	headers.Set("X-JobLens-Format", format)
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
			if _, writeErr := c.Writer.Write(buf[:n]); writeErr != nil {
				// 客户端断开：取消上游读并归还节点订阅。
				slog.Info("profile stream: downstream write failed", "job_id", ref.JobID, "error", writeErr)
				return
			}
			if flusher, ok := c.Writer.(http.Flusher); ok {
				flusher.Flush()
			}
			bytes += int64(n)
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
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
	writeProfileError(c, relayErr.Status, relayErr.Code, relayErr.Message, relayErr.Retryable)
}

// writeProfileError 按 §3.3 的公开形状写流前错误体。
func writeProfileError(c *gin.Context, status int, code, message string, retryable bool) {
	c.JSON(status, gin.H{"code": code, "message": message, "retryable": retryable})
}
