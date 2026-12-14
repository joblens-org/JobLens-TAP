package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/joblens/tap/internal/scheduler"
)

// Job profile 流的最小中继（设计稿 v2 的 B 门切片，Agent Profile 入口 v2 §3–§4）。
//
// 这里只做两件事：
//  1. 用 Condor 原生作业号在目标节点上定位唯一本地执行（jobs/list → jobs/get），
//     取得节点 v1 relay 需要的本地 JobID 与 execution_id；
//  2. 打开节点 v1 relay（GET /joblens/v2/jobs/<JobID>/profile/stream），
//     把 NDJSON 字节原样交给调用方。
//
// 首版不涉及 attach / grant / 租约：这些在 B 门后续阶段接线。节点的
// 节点令牌（extra.trigger_token）按仓库既有做法逐请求注入，绝不缓存。

// ProfileJobRef 是一次已核验的节点本地执行。
type ProfileJobRef struct {
	Endpoint    string // 核对过的目标地址，仅 MCP 绑定时使用
	Attempt     scheduler.CondorAttempt
	Cluster     string
	Owner       string // 节点作业属主，限时采集需与发起人一致
	Schedd      string // 本地记录对应的调度器命名空间
	JobID       string // 节点本地记录句柄（十进制字符串，v1 relay 的路径参数）
	ExecutionID string // 64 hex 执行号；随 include_stream_identity=true 返回
}

// ProfileRelayError 是可直接映射为对外业务错误的中继失败。
// Code 使用设计稿 §3.3 的公开词表，绝不回显上游正文。
type ProfileRelayError struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
}

func (e *ProfileRelayError) Error() string { return e.Code + ": " + e.Message }

func profileErr(status int, code, message string, retryable bool) *ProfileRelayError {
	return &ProfileRelayError{Status: status, Code: code, Message: message, Retryable: retryable}
}

// ProfileRelay 用独立流客户端访问节点 Trigger。控制调用有界，流式 GET 不设
// 整请求超时（§9 D2：10 s 的整请求 Timeout 会截断长流）。
type ProfileRelay struct {
	control *http.Client
	stream  *http.Client
}

// NewProfileRelay 构造中继客户端。
func NewProfileRelay() *ProfileRelay {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
		MaxIdleConnsPerHost:   4,
	}
	return &ProfileRelay{
		control: &http.Client{
			Transport: transport.Clone(),
			Timeout:   15 * time.Second,
			// 控制调用同样不跟随重定向：节点令牌只允许发给经核准的节点。
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		stream: &http.Client{
			Transport: transport,
			// 不跟随重定向：只在经核准的节点上取流。
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ResolveJob 在节点上按原生作业号定位唯一、仍在运行的本地执行。
// 返回的是节点自己的事实：本地 JobID 与 execution_id，二者都不能由 Spectra 推导。
func (r *ProfileRelay) ResolveJob(ctx context.Context, base, token, scheduler, nativeID string) (ProfileJobRef, error) {
	return r.resolveJob(ctx, base, token, scheduler, nativeID, false)
}

func (r *ProfileRelay) ResolveAgentJob(ctx context.Context, base, token, nativeID string) (ProfileJobRef, error) {
	return r.resolveJob(ctx, base, token, "condor", nativeID, true)
}

func (r *ProfileRelay) resolveJob(ctx context.Context, base, token, schedulerName, nativeID string, attempt bool) (ProfileJobRef, error) {
	base, err := agentBaseURL(base)
	if err != nil {
		return ProfileJobRef{}, profileErr(http.StatusServiceUnavailable, "profile_agent_unconfigured", "target agent endpoint is invalid", false)
	}
	query := url.Values{}
	query.Set("limit", "50")
	query.Set("state", "active")
	if schedulerName != "" {
		query.Set("scheduler_type", schedulerName)
	}
	query.Set("JobNativeID", nativeID)

	var page struct {
		Records []map[string]any `json:"records"`
	}
	if err := r.getJSON(ctx, r.control, base+"/joblens/v2/jobs?"+query.Encode(), token, &page); err != nil {
		return ProfileJobRef{}, err
	}

	var matched []string
	for _, record := range page.Records {
		if stringValue(record["JobNativeID"]) != nativeID {
			continue
		}
		// 节点已按 scheduler_type 过滤；记录自带时再核一次，缺失时以原生号为准。
		if schedulerName != "" {
			if st := stringValue(record["scheduler_type"]); st != "" && st != schedulerName {
				continue
			}
		}
		id := stringValue(record["JobID"])
		if id == "" {
			continue
		}
		matched = append(matched, id)
	}
	switch len(matched) {
	case 0:
		return ProfileJobRef{}, profileErr(http.StatusConflict, "execution_unverified",
			"no verified local execution matches that native job id", false)
	case 1:
	default:
		return ProfileJobRef{}, profileErr(http.StatusConflict, "ambiguous_target",
			"more than one local execution matches that native job id", false)
	}

	opts := "?include_stream_identity=true"
	if attempt {
		opts += "&include_attempt=true"
	}
	var detail map[string]any
	if err := r.getJSON(ctx, r.control,
		base+"/joblens/v2/jobs/"+url.PathEscape(matched[0])+opts, token, &detail); err != nil {
		return ProfileJobRef{}, err
	}
	executionID := stringValue(detail["execution_id"])
	if executionID == "" {
		return ProfileJobRef{}, profileErr(http.StatusConflict, "execution_unverified",
			"the local execution carries no verified execution id", false)
	}
	// 同一快照内再核一次号，避免 jobs/get 与 jobs/list 之间换了执行。
	if native := stringValue(detail["JobNativeID"]); native != "" && native != nativeID {
		return ProfileJobRef{}, profileErr(http.StatusConflict, "execution_unverified",
			"the local execution changed while it was being resolved", false)
	}
	if attempt && (detail["JobNativeID"] != nativeID || detail["scheduler_type"] != "condor" || detail["JobID"] != matched[0] || detail["state"] != "active") {
		return ProfileJobRef{}, profileErr(409, "execution_unverified", "incomplete node identity", false)
	}
	w, _ := detail["attempt_witness"].(map[string]any)
	evidence := scheduler.AttemptFromFields(w["global_job_id"], w["num_job_starts"], w["job_current_start_date"], w["remote_host"])
	attrs, _ := detail["attributes"].(map[string]any)
	return ProfileJobRef{Cluster: stringValue(detail["clusterName"]), Attempt: evidence, JobID: matched[0], ExecutionID: executionID, Schedd: stringValue(detail["clusterTag"]), Owner: stringValue(attrs["owner"])}, nil
}

// OpenStream 打开节点 v1 relay。调用方负责关闭响应体。
// 失败按 §4 的上游状态映射表转换成 §3.3 的公开错误，不把节点正文传给调用方。
func (r *ProfileRelay) OpenStream(ctx context.Context, base, token, jobID, executionID, collector, format string) (*http.Response, error) {
	base, err := agentBaseURL(base)
	if err != nil {
		return nil, profileErr(http.StatusServiceUnavailable, "profile_agent_unconfigured", "target agent endpoint is invalid", false)
	}
	query := url.Values{}
	query.Set("execution_id", executionID)
	query.Set("collector_name", collector)
	query.Set("format", format)
	target := base + "/joblens/v2/jobs/" + url.PathEscape(jobID) + "/profile/stream?" + query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, profileErr(http.StatusInternalServerError, "internal_error", "could not build the stream request", false)
	}
	applyProfileToken(req, token)
	req.Header.Set("Accept", "application/x-ndjson")

	resp, err := r.stream.Do(req)
	if err != nil {
		return nil, streamTransportError(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, upstreamFailureError(resp)
	}
	if strings.TrimSpace(resp.Header.Get("X-JobLens-Stream-Id")) == "" {
		resp.Body.Close()
		return nil, profileErr(http.StatusBadGateway, "invalid_upstream", "the node stream did not identify itself", false)
	}
	return resp, nil
}

// NodeProfileCapabilities 是节点声明并经 Trigger 透传的 profile 流能力。
type NodeProfileCapabilities struct {
	ProfileStreamReady   bool `json:"profile_stream_ready"`
	ProfileStreamVersion int  `json:"profile_stream_version"`
}

// NodeCollector 是节点 CollectorScheduler/status 里的一个采集器实例。
// 注意：该来源只说明实例是否存在、是否在跑，不说明它有没有把 document
// 通道接到 StreamWriter；后者只能由 streams/open 的结果得知（见报告）。
type NodeCollector struct {
	Name      string  `json:"name"`
	Scope     string  `json:"scope"`
	State     string  `json:"state"`
	HasError  bool    `json:"has_error"`
	JobCount  int     `json:"job_count"`
	PeriodMS  float64 `json:"period_ms"`
	LastError string  `json:"last_error"`
}

// Capabilities 读取节点能力（含 profile_stream_ready）。
func (r *ProfileRelay) Capabilities(ctx context.Context, base, token string) (NodeProfileCapabilities, error) {
	base, err := agentBaseURL(base)
	if err != nil {
		return NodeProfileCapabilities{}, profileErr(http.StatusServiceUnavailable, "profile_agent_unconfigured", "target agent endpoint is invalid", false)
	}
	var payload NodeProfileCapabilities
	if err := r.getJSON(ctx, r.control, base+"/joblens/v2/capabilities?include_profile_stream=true", token, &payload); err != nil {
		return NodeProfileCapabilities{}, err
	}
	return payload, nil
}

// CollectorStatus 读取节点已配置的采集器实例（CollectorScheduler/status）。
func (r *ProfileRelay) CollectorStatus(ctx context.Context, base, token string) ([]NodeCollector, error) {
	base, err := agentBaseURL(base)
	if err != nil {
		return nil, profileErr(http.StatusServiceUnavailable, "profile_agent_unconfigured", "target agent endpoint is invalid", false)
	}
	var payload struct {
		Collectors []NodeCollector `json:"collectors"`
	}
	if err := r.getJSON(ctx, r.control, base+"/joblens/collectors/status", token, &payload); err != nil {
		return nil, err
	}
	return payload.Collectors, nil
}

// NodeWriter 是通道上的一个 writer 绑定（名字与类型来自节点配置）。
type NodeWriter struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// NodeChannel 是采集器实例声明的一个输出通道及其真实路由。
// Stream 由节点判定：route_ok && job scope && direct_index 存在。
type NodeChannel struct {
	Name                     string       `json:"name"`
	Kind                     string       `json:"kind"`
	CarriesObservationWindow bool         `json:"carries_observation_window"`
	Writers                  []NodeWriter `json:"writers"`
	DirectWriter             *string      `json:"direct_writer"`
	Stream                   bool         `json:"stream"`
	Formats                  []string     `json:"formats"`
}

// NodeRoute 是一个采集器实例的只读路由描述（Core streams/routes）。
type NodeRoute struct {
	Name       string        `json:"name"`
	Type       string        `json:"type"`
	Scope      string        `json:"scope"`
	Trigger    string        `json:"trigger"`
	ConfigName string        `json:"config_name"`
	RouteOK    bool          `json:"route_ok"`
	RouteError string        `json:"route_error"`
	Channels   []NodeChannel `json:"channels"`
}

// ProfileRoutes 读取节点上每个采集器实例的通道→writer 路由。
// 该调用只读、不占订阅；即使 relay 开关关闭也能读。
func (r *ProfileRelay) ProfileRoutes(ctx context.Context, base, token string) ([]NodeRoute, error) {
	base, err := agentBaseURL(base)
	if err != nil {
		return nil, profileErr(http.StatusServiceUnavailable, "profile_agent_unconfigured", "target agent endpoint is invalid", false)
	}
	var payload struct {
		Routes []NodeRoute `json:"routes"`
	}
	if err := r.getJSON(ctx, r.control, base+"/joblens/v2/profile/routes", token, &payload); err != nil {
		return nil, err
	}
	return payload.Routes, nil
}

func (r *ProfileRelay) getJSON(ctx context.Context, client *http.Client, target, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return profileErr(http.StatusInternalServerError, "internal_error", "could not build the agent request", false)
	}
	applyProfileToken(req, token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return streamTransportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return upstreamFailureError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return streamTransportError(err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return profileErr(http.StatusBadGateway, "invalid_upstream", "the node returned an unreadable response", false)
	}
	return nil
}

func applyProfileToken(req *http.Request, token string) {
	if token != "" {
		req.Header.Set(AgentTokenHeader, token)
	}
}

// streamTransportError 区分超时与一般连接失败：二者都不代表"请求未受理"。
func streamTransportError(err error) error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return profileErr(http.StatusGatewayTimeout, "upstream_timeout", "the node did not answer in time", false)
	}
	if errors.Is(err, context.Canceled) {
		return profileErr(http.StatusBadGateway, "upstream_aborted", "the node request was cancelled", false)
	}
	return profileErr(http.StatusBadGateway, "upstream_unavailable", "the node could not be reached", false)
}

// upstreamFailureError 读取节点 v1 relay 的错误正文（有界）并按真实词表映射。
//
// v1 relay 的错误正文是 {"code","message"}（J:trigger/api/profile_stream.py:43-55
// 的 _CORE_ERROR_HTTP 与各 _error 调用点）。同一个 HTTP 状态可能对应不同原因，
// 只看状态码会把“采集器实例不存在”误报成“节点不可用”，所以必须按 code 区分：
//
//	400 invalid_request                      → 400 invalid_request
//	404 not_found（实例/执行不存在）          → 404 profile_not_found
//	404 无 code（旧节点没有这条路由）         → 503 dependency_unavailable
//	409 stream_route_unconfigured            → 409 profile_unavailable
//	409 stream_busy                          → 409 lease_conflict（可重试）
//	409 execution_mismatch|execution_unverified → 409 execution_unverified
//	409 stream_expired                       → 410 lease_expired
//	429 profile_quota_exceeded               → 429 rate_limited（可重试）
//	502 invalid_stream_meta                  → 502 invalid_upstream
//	503 stream_unavailable|reader_not_ready|profile_capacity_unavailable → 503
//	504 stream_handshake_timeout             → 504 upstream_timeout
//
// 正文只用于取 code，绝不回显；读失败或非 JSON 一律按状态码兜底。
func upstreamFailureError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	var payload struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &payload)
	code := payload.Code

	switch resp.StatusCode {
	case http.StatusBadRequest:
		return profileErr(http.StatusBadRequest, "invalid_request", "the node rejected the stream request as invalid", false)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return profileErr(http.StatusServiceUnavailable, "dependency_unavailable",
			"the node does not authorize this profile stream request", false)
	case http.StatusNotFound:
		if code == "not_found" {
			// 采集器实例（或本地执行）在目标节点上不可见，不是依赖故障。
			return profileErr(http.StatusNotFound, "profile_not_found",
				"the profile instance is not visible on that execution", false)
		}
		return profileErr(http.StatusServiceUnavailable, "dependency_unavailable",
			"the node does not expose the profile stream endpoint", false)
	case http.StatusConflict:
		switch code {
		case "capture_conflict":
			return profileErr(http.StatusConflict, code, "another capture is active for this job", true)
		case "capture_preset_unconfigured":
			return profileErr(http.StatusConflict, code, "the node has no recipe for this preset", false)
		case "stream_busy":
			return profileErr(http.StatusConflict, "lease_conflict",
				"the node source is already held by another reader", true)
		case "execution_mismatch", "execution_unverified":
			return profileErr(http.StatusConflict, "execution_unverified",
				"the node could not verify that execution", false)
		case "stream_expired":
			return profileErr(http.StatusGone, "lease_expired",
				"the node stream is no longer available", false)
		case "stream_route_unconfigured":
			return profileErr(http.StatusConflict, "profile_unavailable",
				"the node has no document route for that collector", false)
		default:
			return profileErr(http.StatusConflict, "profile_unavailable",
				"the node refused the profile stream", false)
		}
	case http.StatusTooManyRequests:
		return profileErr(http.StatusTooManyRequests, "rate_limited", "the node stream quota is full", true)
	case http.StatusBadGateway:
		return profileErr(http.StatusBadGateway, "invalid_upstream", "the node stream handshake failed", false)
	case http.StatusServiceUnavailable:
		return profileErr(http.StatusServiceUnavailable, "dependency_unavailable",
			"the node profile stream is unavailable", false)
	case http.StatusGatewayTimeout:
		return profileErr(http.StatusGatewayTimeout, "upstream_timeout", "the node stream handshake timed out", false)
	default:
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return profileErr(http.StatusBadGateway, "invalid_upstream",
				"the node redirected the profile request", false)
		}
		return profileErr(http.StatusBadGateway, "upstream_unavailable",
			fmt.Sprintf("the node answered %d", resp.StatusCode), false)
	}
}
