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
	base, err := agentBaseURL(base)
	if err != nil {
		return ProfileJobRef{}, profileErr(http.StatusServiceUnavailable, "profile_agent_unconfigured", "target agent endpoint is invalid", false)
	}
	query := url.Values{}
	query.Set("limit", "50")
	query.Set("state", "active")
	if scheduler != "" {
		query.Set("scheduler_type", scheduler)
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
		if scheduler != "" {
			if st := stringValue(record["scheduler_type"]); st != "" && st != scheduler {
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

	var detail map[string]any
	if err := r.getJSON(ctx, r.control,
		base+"/joblens/v2/jobs/"+url.PathEscape(matched[0])+"?include_stream_identity=true", token, &detail); err != nil {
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
	return ProfileJobRef{JobID: matched[0], ExecutionID: executionID}, nil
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
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, mapUpstreamStatus(resp.StatusCode)
	}
	if strings.TrimSpace(resp.Header.Get("X-JobLens-Stream-Id")) == "" {
		resp.Body.Close()
		return nil, profileErr(http.StatusBadGateway, "invalid_upstream", "the node stream did not identify itself", false)
	}
	return resp, nil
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
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return mapUpstreamStatus(resp.StatusCode)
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

// mapUpstreamStatus 采用设计稿 §4 的 B7 上游映射：节点鉴权/未知路由归为依赖
// 不可用，业务句柄问题按公开词表回写。
func mapUpstreamStatus(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return profileErr(http.StatusServiceUnavailable, "dependency_unavailable", "the node does not expose the profile stream", false)
	case http.StatusConflict:
		return profileErr(http.StatusConflict, "profile_unavailable", "the node refused the profile stream", false)
	case http.StatusGone:
		return profileErr(http.StatusGone, "lease_expired", "the profile stream is no longer available", false)
	case http.StatusTooManyRequests:
		return profileErr(http.StatusTooManyRequests, "rate_limited", "the node stream quota is full", true)
	case http.StatusGatewayTimeout:
		return profileErr(http.StatusGatewayTimeout, "upstream_timeout", "the node stream handshake timed out", false)
	case http.StatusBadGateway:
		return profileErr(http.StatusBadGateway, "invalid_upstream", "the node stream handshake failed", false)
	case http.StatusUnprocessableEntity:
		return profileErr(http.StatusNotFound, "profile_not_found", "the profile is not visible on that execution", false)
	case http.StatusLocked:
		return profileErr(http.StatusConflict, "lease_conflict", "a subscriber already holds that source", true)
	case http.StatusFailedDependency: // 424: node-side source preparation failed
		return profileErr(http.StatusConflict, "profile_unavailable", "the source is not ready on the node", false)
	default:
		return profileErr(http.StatusBadGateway, "upstream_unavailable",
			fmt.Sprintf("the node answered %d", status), false)
	}
}
