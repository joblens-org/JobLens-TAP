package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 采集控制：原生身份选择器与能力协商的唯一构造/下发路径。
// 普通触发与管理员批次共用同一条代码路径；旧 Agent 的 opt=add 载荷只在
// Agent 明确不具备原生身份控制能力时使用，且从不携带 Spectra 伪造的内部 ID。

const (
	// AgentCapabilitiesPath 能力发现路径
	AgentCapabilitiesPath = "/joblens/capabilities"
	// AgentCollectionPath 原生身份采集控制路径
	AgentCollectionPath = "/joblens/collection"

	// AgentTokenHeader Trigger 统一鉴权请求头
	AgentTokenHeader = "X-JobLens-Token"

	// minCollectionControlVersion Spectra 支持的原生身份控制契约最低版本
	minCollectionControlVersion = 1

	// CollectionScopeInstance 单实例作用域
	CollectionScopeInstance = "instance"
	// CollectionScopeJob 逻辑作业作用域（由 Agent 解析当前本地全部实例）
	CollectionScopeJob = "job"

	// CollectionOperationSet 设置采集器选择
	CollectionOperationSet = "set"
	// CollectionOperationResetAuto 恢复自动策略
	CollectionOperationResetAuto = "reset_auto"

	// ControlContractNative 新契约（原生身份选择器）
	ControlContractNative = "native"
	// ControlContractLegacy 旧契约（opt=add）
	ControlContractLegacy = "legacy"

	capabilityDefaultTTL = 10 * time.Minute
	capabilityDefaultMax = 256

	agentResponseLimit = 8 << 20
)

// NativeSelector 是 Agent 侧的原生身份选择器。
// JobNativeID 始终是调度器原生字符串（Condor "ClusterId.ProcId"、Slurm 逻辑作业号），
// 原样透传：不拼接数字、不哈希、不转换为内部 JobID。
type NativeSelector struct {
	SchedulerType string `json:"scheduler_type"`
	ClusterName   string `json:"clusterName"`
	ClusterTag    string `json:"clusterTag,omitempty"`
	NativeJobID   string `json:"JobNativeID"`
	StepID        string `json:"step_id,omitempty"`
}

// CollectionControlRequest 是 POST /joblens/collection 的请求体。
// Collectors 为指针：nil 表示省略（reset_auto）。set 必须给出非空列表，
// 因为 Agent 侧显式 [] 表示停止采集，Spectra 目前没有停止入口，构造阶段直接拒绝。
type CollectionControlRequest struct {
	Selector         NativeSelector `json:"selector"`
	Scope            string         `json:"scope"`
	EnsureRegistered bool           `json:"ensure_registered"`
	Operation        string         `json:"operation"`
	Collectors       *[]string      `json:"collectors,omitempty"`
	ExpectedRevision *uint64        `json:"expected_revision,omitempty"`
}

// LegacyCollectionRequest 是旧 Agent 的 opt=add 请求体。
// JobID 恢复冻结 TAP 基线语义（parseJobIDToUint64：Condor 原生 ID 去点拼接、
// Slurm 逻辑作业号）：现网 Trigger 的 add_condorjob/add_slurmjob 在缺失 JobID 时
// 直接报错（agent-api.md §5.4 曾标注的代际差异）。JobID 只作旧 Agent 作业注册键，
// 身份仍以 typed sub_attr 为准；Spectra 依旧不分配哈希，也不发 instance_id。
type LegacyCollectionRequest struct {
	Operation  string         `json:"opt"`
	JobID      uint64         `json:"JobID"`
	Slot       string         `json:"slot,omitempty"`
	Collectors []string       `json:"Lens"`
	SubAttr    map[string]any `json:"sub_attr"`
}

// ControlTarget 描述一次采集控制下发目标，普通触发与管理员批次使用同一结构。
type ControlTarget struct {
	Endpoint         string   // Agent 基础地址（不含路径）
	SchedulerType    string   // condor / slurm
	ClusterName      string   // 集群命名空间
	ClusterTag       string   // 调度器命名空间 tag
	NativeJobID      string   // Condor "12.34"、Slurm "67890"（可带 ".step"）
	StepID           string   // 可选 Slurm step；为空时由 NativeJobID 后缀推导
	Owner            string   // 旧协议 sub_attr 兼容字段（condor owner / slurm user）
	Slot             string   // 旧协议 Condor 动态 slot
	Collectors       []string // 已按注册中心映射为节点侧实例名
	Scope            string   // 可选，缺省按身份唯一性推导
	Operation        string   // 可选，缺省 set
	ExpectedRevision *uint64  // 绑定版本；nil 表示无条件（最后写入者生效）
	TriggerToken     string   // 集群 scheme extra.trigger_token；空表示不注入（无鉴权节点）
}

// ControlResult 是一次采集控制下发的结果。
type ControlResult struct {
	Contract string         // native / legacy
	Status   string         // Agent 自报状态，空表示未提供
	Body     map[string]any // Agent 原始响应体
}

// Accepted 判断 Agent 是否接受了下发：旧 Agent 返回 ok/success，新契约返回 accepted。
func (r ControlResult) Accepted() bool {
	switch strings.ToLower(strings.TrimSpace(r.Status)) {
	case "ok", "success", "accepted":
		return true
	default:
		return false
	}
}

type collectionPayloads struct {
	native     CollectionControlRequest
	legacy     LegacyCollectionRequest
	legacyPath string
}

// NativeJobIdentity 归一化调度器原生作业标识。
// Condor 原样保留 "cluster.proc"；Slurm 拆分逻辑作业号与 step，两者都保持字符串，
// 任何情况下都不做数字拼接。
func NativeJobIdentity(schedulerType, jobID, stepID string) (nativeJobID, step string, err error) {
	jobID = strings.TrimSpace(jobID)
	stepID = strings.TrimSpace(stepID)
	switch strings.ToLower(strings.TrimSpace(schedulerType)) {
	case "condor":
		parts := strings.Split(jobID, ".")
		if len(parts) != 2 || !isDecimal(parts[0]) || !isDecimal(parts[1]) {
			return "", "", fmt.Errorf("condor 原生作业标识 %q 必须为 \"ClusterId.ProcId\"", jobID)
		}
		if stepID != "" {
			return "", "", fmt.Errorf("condor 原生身份没有 step_id，收到 %q", stepID)
		}
		return jobID, "", nil
	case "slurm":
		parts := strings.SplitN(jobID, ".", 2)
		if !isDecimal(parts[0]) {
			return "", "", fmt.Errorf("slurm 原生作业标识 %q 无效", jobID)
		}
		if len(parts) == 2 {
			if !isDecimal(parts[1]) {
				return "", "", fmt.Errorf("slurm 原生作业标识 %q 的 step 无效", jobID)
			}
			if stepID != "" && stepID != parts[1] {
				return "", "", fmt.Errorf("slurm step %q 与作业标识 %q 冲突", stepID, jobID)
			}
			stepID = parts[1]
		}
		if stepID != "" && !isDecimal(stepID) {
			return "", "", fmt.Errorf("slurm step %q 无效", stepID)
		}
		return parts[0], stepID, nil
	default:
		return "", "", fmt.Errorf("unsupported cluster type: %s", schedulerType)
	}
}

// BuildCollectionControlRequest 构造原生身份控制请求（唯一构造路径）。
func BuildCollectionControlRequest(target ControlTarget) (CollectionControlRequest, error) {
	payloads, err := buildCollectionPayloads(target)
	if err != nil {
		return CollectionControlRequest{}, err
	}
	return payloads.native, nil
}

func buildCollectionPayloads(target ControlTarget) (collectionPayloads, error) {
	if _, err := agentBaseURL(target.Endpoint); err != nil {
		return collectionPayloads{}, err
	}
	scheduler := strings.ToLower(strings.TrimSpace(target.SchedulerType))
	nativeJobID, step, err := NativeJobIdentity(scheduler, target.NativeJobID, target.StepID)
	if err != nil {
		return collectionPayloads{}, err
	}
	if strings.TrimSpace(target.ClusterName) == "" {
		return collectionPayloads{}, fmt.Errorf("缺少集群命名空间，无法构造采集控制请求")
	}
	operation := strings.TrimSpace(target.Operation)
	if operation == "" {
		operation = CollectionOperationSet
	}
	var collectors []string
	if target.Collectors != nil {
		collectors = make([]string, 0, len(target.Collectors))
		for _, c := range target.Collectors {
			c = strings.TrimSpace(c)
			if c == "" {
				return collectionPayloads{}, fmt.Errorf("采集器名称不能为空")
			}
			collectors = append(collectors, c)
		}
	}
	switch operation {
	case CollectionOperationSet:
		if len(collectors) == 0 {
			return collectionPayloads{}, fmt.Errorf("set 操作必须显式给出采集器；停止采集请使用 reset_auto")
		}
	case CollectionOperationResetAuto:
		if collectors != nil {
			return collectionPayloads{}, fmt.Errorf("reset_auto 不接受采集器列表")
		}
	default:
		return collectionPayloads{}, fmt.Errorf("不支持的采集控制操作: %s", operation)
	}
	// 作用域只在身份唯一时收窄到实例：Slurm 未给 step 时交给 Agent 解析本地全部 step，
	// 不能猜测 step 0。
	scope := strings.TrimSpace(target.Scope)
	if scope == "" {
		scope = CollectionScopeInstance
		if scheduler == "slurm" && step == "" {
			scope = CollectionScopeJob
		}
	}
	if scope != CollectionScopeInstance && scope != CollectionScopeJob {
		return collectionPayloads{}, fmt.Errorf("不支持的采集作用域: %s", scope)
	}
	if scope == CollectionScopeJob && scheduler == "condor" {
		// Condor 库存按执行实例计，job 作用域没有意义。
		scope = CollectionScopeInstance
	}

	native := CollectionControlRequest{
		Selector: NativeSelector{
			SchedulerType: scheduler,
			ClusterName:   target.ClusterName,
			ClusterTag:    target.ClusterTag,
			NativeJobID:   nativeJobID,
			StepID:        step,
		},
		Scope:            scope,
		EnsureRegistered: true,
		Operation:        operation,
		ExpectedRevision: target.ExpectedRevision,
	}
	if collectors != nil {
		native.Collectors = &collectors
	}

	// 旧协议只有 opt=add（设置采集），无法表达 reset_auto，因此仅在 set 时构造。
	legacy := LegacyCollectionRequest{}
	if operation == CollectionOperationSet {
		legacy = LegacyCollectionRequest{Operation: "add", Collectors: collectors, SubAttr: map[string]any{}}
		if legacy.Collectors == nil {
			legacy.Collectors = []string{}
		}
		switch scheduler {
		case "condor":
			parts := strings.SplitN(nativeJobID, ".", 2)
			clusterID, err := strconv.ParseUint(parts[0], 10, 64)
			if err != nil {
				return collectionPayloads{}, fmt.Errorf("condor cluster_id 无效: %w", err)
			}
			procID, err := strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				return collectionPayloads{}, fmt.Errorf("condor proc_id 无效: %w", err)
			}
			if strings.TrimSpace(target.Slot) == "" {
				return collectionPayloads{}, fmt.Errorf("旧协议下无法确认 Condor 执行 slot")
			}
			legacyJobID, err := strconv.ParseUint(parts[0]+parts[1], 10, 64)
			if err != nil {
				return collectionPayloads{}, fmt.Errorf("condor 旧协议 JobID 无效: %w", err)
			}
			legacy.JobID = legacyJobID
			legacy.Slot = target.Slot
			legacy.SubAttr["cluster_id"] = clusterID
			legacy.SubAttr["proc_id"] = procID
			if target.Owner != "" {
				legacy.SubAttr["owner"] = target.Owner
			}
		case "slurm":
			jobIDValue, err := strconv.ParseUint(nativeJobID, 10, 64)
			if err != nil || jobIDValue == 0 {
				return collectionPayloads{}, fmt.Errorf("Slurm 作业 ID 无效")
			}
			stepValue := uint64(0)
			if step != "" {
				stepValue, err = strconv.ParseUint(step, 10, 32)
				if err != nil {
					return collectionPayloads{}, fmt.Errorf("Slurm step 无效: %w", err)
				}
			}
			legacy.SubAttr["job_id"] = jobIDValue
			legacy.SubAttr["step_id"] = stepValue
			legacy.JobID = jobIDValue
			if target.Owner != "" {
				legacy.SubAttr["user"] = target.Owner
			}
		}
	}
	return collectionPayloads{native: native, legacy: legacy, legacyPath: "/joblens/" + scheduler + "_job"}, nil
}

// AgentCapabilities 是 GET /joblens/capabilities 的解析结果。
type AgentCapabilities struct {
	InventoryVersion         int
	CollectionControlVersion int
	NativeIdentitySelectors  bool
	JobScope                 string
	SchemaVersion            string
}

// SupportsNativeIdentityControl 判断 Agent 是否提供原生身份控制契约。
// 只有 Agent 明确声明（推荐能力字段与版本同时满足）才走新路径。
func (c AgentCapabilities) SupportsNativeIdentityControl() bool {
	return c.CollectionControlVersion >= minCollectionControlVersion && c.NativeIdentitySelectors
}

type capabilityEntry struct {
	at   time.Time
	caps AgentCapabilities
}

// CapabilityCache 是按 Agent 地址索引的有界能力缓存（TTL + 条目上限）。
type CapabilityCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	now     func() time.Time
	entries map[string]capabilityEntry
}

// NewCapabilityCache 创建能力缓存；参数非正时使用默认值（10 分钟 / 256 条）。
func NewCapabilityCache(ttl time.Duration, max int, now func() time.Time) *CapabilityCache {
	if ttl <= 0 {
		ttl = capabilityDefaultTTL
	}
	if max <= 0 {
		max = capabilityDefaultMax
	}
	if now == nil {
		now = time.Now
	}
	return &CapabilityCache{ttl: ttl, max: max, now: now, entries: map[string]capabilityEntry{}}
}

// Get 读取未过期的能力；过期的条目立即删除。
func (c *CapabilityCache) Get(endpoint string) (AgentCapabilities, bool) {
	key := capabilityKey(endpoint)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return AgentCapabilities{}, false
	}
	if c.now().Sub(entry.at) >= c.ttl {
		delete(c.entries, key)
		return AgentCapabilities{}, false
	}
	return entry.caps, true
}

// Put 写入能力并淘汰过期与最旧条目，保证缓存条目数不超过上限。
func (c *CapabilityCache) Put(endpoint string, caps AgentCapabilities) {
	key := capabilityKey(endpoint)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.entries[key] = capabilityEntry{at: now, caps: caps}
	for k, v := range c.entries {
		if now.Sub(v.at) >= c.ttl {
			delete(c.entries, k)
		}
	}
	for len(c.entries) > c.max {
		oldestKey := ""
		var oldest time.Time
		for k, v := range c.entries {
			if oldestKey == "" || v.at.Before(oldest) {
				oldestKey, oldest = k, v.at
			}
		}
		delete(c.entries, oldestKey)
	}
}

// Invalidate 显式失效单个 Agent 的能力缓存（用于“路由不存在”响应）。
func (c *CapabilityCache) Invalidate(endpoint string) {
	key := capabilityKey(endpoint)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// Len 返回当前缓存条目数（诊断与测试用）。
func (c *CapabilityCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func capabilityKey(endpoint string) string {
	base, err := agentBaseURL(endpoint)
	if err != nil {
		return strings.TrimRight(strings.TrimSpace(endpoint), "/")
	}
	return base
}

// AgentResponseError 表示 Agent 返回了非 2xx 响应。
type AgentResponseError struct {
	StatusCode int
	Path       string
	Body       string
}

func (e *AgentResponseError) Error() string {
	return fmt.Sprintf("agent returned status %d for %s: %s", e.StatusCode, e.Path, e.Body)
}

// UnsupportedRoute 判断响应是否明确表示“该路由不存在/未实现”，
// 只有这种情况可以把新 Spectra 降级到旧载荷。
func (e *AgentResponseError) UnsupportedRoute() bool {
	switch e.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

// nativeNotFoundCodes 是 Core 业务 not_found 的 code 集合；Trigger 把它们
// 归一化为 HTTP 404（见 _COLLECTION_ERROR_STATUS），与真正的路由缺失同码。
var nativeNotFoundCodes = map[string]struct{}{
	"not_found":            {},
	"no_verified_instance": {},
	"instance_not_found":   {},
	"job_not_found":        {},
}

func isNativeNotFoundCode(code string) bool {
	_, ok := nativeNotFoundCodes[strings.TrimSpace(code)]
	return ok
}

// structuredErrorCode 从 Trigger/Core 的错误体里取 code。
// Trigger 归一化后的 404 体是 {"code":...,"message":...}（无 status）；
// 200 业务错误体是 {"status":"error","code":...,"message":...}。
// 必须同时有 message/msg，避免把代理返回的普通 JSON（如 {"code":...}）当成业务错误。
func structuredErrorCode(body string) string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return ""
	}
	if status := stringValue(doc["status"]); status != "" && status != "error" {
		return ""
	}
	code := stringValue(doc["code"])
	if code == "" {
		return ""
	}
	if _, ok := doc["message"]; !ok {
		if _, ok := doc["msg"]; !ok {
			return ""
		}
	}
	return code
}

// nativeNotFoundBody 判断 200 响应是否是结构化业务 not_found（不同 Trigger/代理
// 形态可能把 Core 错误原样透传，而不是映射成 404）。
func nativeNotFoundBody(response map[string]any) bool {
	if stringValue(response["status"]) != "error" {
		return false
	}
	return isNativeNotFoundCode(stringValue(response["code"]))
}

// ControlOptions 创建 ControlDispatcher 的可选参数。
type ControlOptions struct {
	Client       *http.Client
	Capabilities *CapabilityCache
	// RetryInitialDelay/RetryMaxAttempts/RetryMultiplier 控制出站重试；
	// 管理员批次保持 1 次（add 不重试），普通触发沿用原有配置。
	RetryInitialDelay time.Duration
	RetryMaxAttempts  int
	RetryMultiplier   float64
}

// ControlDispatcher 负责能力发现与采集控制下发。
type ControlDispatcher struct {
	client          *http.Client
	caps            *CapabilityCache
	initialDelay    time.Duration
	attempts        int
	retryMultiplier float64
}

var defaultCapabilityCache = NewCapabilityCache(0, 0, time.Now)

// NewControlDispatcher 创建采集控制下发器；未显式提供缓存时使用进程内共享缓存。
func NewControlDispatcher(opts ControlOptions) *ControlDispatcher {
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	caps := opts.Capabilities
	if caps == nil {
		caps = defaultCapabilityCache
	}
	attempts := opts.RetryMaxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	multiplier := opts.RetryMultiplier
	if multiplier < 1 {
		multiplier = 1
	}
	return &ControlDispatcher{client: client, caps: caps, initialDelay: opts.RetryInitialDelay, attempts: attempts, retryMultiplier: multiplier}
}

// Capabilities 返回 Agent 能力：命中缓存直接复用，否则做一次发现并缓存结果。
// 只有“显式不支持”（路由不存在或未声明能力）才缓存为不支持；网络错误、
// 鉴权失败与服务端错误一律返回错误，交给调用方，绝不据此降级。
func (d *ControlDispatcher) Capabilities(ctx context.Context, endpoint, token string) (AgentCapabilities, error) {
	base, err := agentBaseURL(endpoint)
	if err != nil {
		return AgentCapabilities{}, err
	}
	if caps, ok := d.caps.Get(base); ok {
		return caps, nil
	}
	caps, err := d.discoverCapabilities(ctx, base, token)
	if err != nil {
		return AgentCapabilities{}, err
	}
	d.caps.Put(base, caps)
	return caps, nil
}

// Dispatch 按能力协商结果下发采集控制。
func (d *ControlDispatcher) Dispatch(ctx context.Context, target ControlTarget) (ControlResult, error) {
	payloads, err := buildCollectionPayloads(target)
	if err != nil {
		return ControlResult{}, err
	}
	base, err := agentBaseURL(target.Endpoint)
	if err != nil {
		return ControlResult{}, err
	}
	caps, err := d.Capabilities(ctx, base, target.TriggerToken)
	if err != nil {
		return ControlResult{}, err
	}
	if !caps.SupportsNativeIdentityControl() {
		slog.Debug("[collection] agent lacks native identity control",
			"agent", base,
			"collection_control_version", caps.CollectionControlVersion,
			"native_identity_selectors", caps.NativeIdentitySelectors,
		)
		return d.dispatchLegacy(ctx, base, payloads, target.TriggerToken)
	}
	// 业务 not_found 与路由缺失同码（Trigger 都映射为 404）：前者是“作业尚未
	// 登记”，后者是“Agent 不支持新契约”。只有前者且请求了按需登记时才回退一次
	// 旧载荷，并且不失效能力缓存——Agent 的原生能力仍然成立。
	legacyFallback := func(reason string) (ControlResult, error) {
		slog.Warn("[collection] native target not found, falling back to legacy payload",
			"agent", base,
			"reason", reason,
			"native_job_id", payloads.native.Selector.NativeJobID,
		)
		return d.dispatchLegacy(ctx, base, payloads, target.TriggerToken)
	}

	result, err := d.dispatchNative(ctx, base, payloads.native, target.TriggerToken)
	if err == nil {
		if payloads.native.EnsureRegistered && nativeNotFoundBody(result.Body) {
			return legacyFallback("native business not_found with ensure_registered")
		}
		return result, nil
	}
	var responseErr *AgentResponseError
	if errors.As(err, &responseErr) && responseErr.UnsupportedRoute() {
		if code := structuredErrorCode(responseErr.Body); isNativeNotFoundCode(code) {
			if payloads.native.EnsureRegistered {
				return legacyFallback("native business not_found with ensure_registered")
			}
			// 业务 404 不是路由缺失：保留其含义，不降级。
			return ControlResult{}, err
		}
		// 路由缺失是显式“不支持”：失效缓存，本次按旧协议补一次。
		d.caps.Invalidate(base)
		slog.Warn("[collection] native control route missing, falling back to legacy payload",
			"agent", base,
			"status", responseErr.StatusCode,
		)
		return d.dispatchLegacy(ctx, base, payloads, target.TriggerToken)
	}
	// 409/503/超时/鉴权失败都保持新契约：不降级、不猜测身份。
	return ControlResult{}, err
}

func (d *ControlDispatcher) dispatchNative(ctx context.Context, base string, request CollectionControlRequest, token string) (ControlResult, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return ControlResult{}, fmt.Errorf("marshal collection control request failed: %w", err)
	}
	response, err := d.do(ctx, http.MethodPost, base+AgentCollectionPath, body, token)
	if err != nil {
		return ControlResult{}, err
	}
	return ControlResult{Contract: ControlContractNative, Status: stringValue(response["status"]), Body: response}, nil
}

func (d *ControlDispatcher) dispatchLegacy(ctx context.Context, base string, payloads collectionPayloads, token string) (ControlResult, error) {
	if payloads.legacy.Operation == "" {
		return ControlResult{}, fmt.Errorf("旧 Agent 无法表达该采集控制操作：%s", payloads.native.Operation)
	}
	body, err := json.Marshal(payloads.legacy)
	if err != nil {
		return ControlResult{}, fmt.Errorf("marshal legacy collection request failed: %w", err)
	}
	response, err := d.do(ctx, http.MethodPost, base+payloads.legacyPath, body, token)
	if err != nil {
		return ControlResult{}, err
	}
	return ControlResult{Contract: ControlContractLegacy, Status: stringValue(response["status"]), Body: response}, nil
}

func (d *ControlDispatcher) discoverCapabilities(ctx context.Context, base, token string) (AgentCapabilities, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+AgentCapabilitiesPath, nil)
	if err != nil {
		return AgentCapabilities{}, fmt.Errorf("build capabilities request failed: %w", err)
	}
	if token != "" {
		req.Header.Set(AgentTokenHeader, token)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return AgentCapabilities{}, fmt.Errorf("agent capabilities unavailable: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, agentResponseLimit+1))
	if err != nil {
		return AgentCapabilities{}, fmt.Errorf("read agent capabilities failed: %w", err)
	}
	if len(data) > agentResponseLimit {
		return AgentCapabilities{}, fmt.Errorf("agent capabilities response exceeds %d bytes", agentResponseLimit)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		// 旧 Agent 没有该路由：显式不支持，允许使用旧载荷。
		return AgentCapabilities{}, nil
	default:
		return AgentCapabilities{}, &AgentResponseError{StatusCode: resp.StatusCode, Path: AgentCapabilitiesPath, Body: truncate(string(data), 512)}
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		// 路由存在但返回值不构成能力声明，等同于未声明能力。
		slog.Warn("[collection] agent capabilities response is not a JSON object", "agent", base)
		return AgentCapabilities{}, nil
	}
	return parseAgentCapabilities(document), nil
}

func parseAgentCapabilities(document map[string]any) AgentCapabilities {
	caps := AgentCapabilities{
		JobScope: stringValue(document["job_scope"]),
		// The Agent capability field is db_schema_version; schema_version is
		// accepted as a legacy alias so older spellings still surface.
		SchemaVersion: stringValue(document["db_schema_version"]),
	}
	if caps.SchemaVersion == "" {
		caps.SchemaVersion = stringValue(document["schema_version"])
	}
	if v, ok := intValue(document["inventory_version"]); ok {
		caps.InventoryVersion = v
	}
	if v, ok := intValue(document["collection_control_version"]); ok {
		caps.CollectionControlVersion = v
	}
	if v, ok := boolValue(document["native_identity_selectors"]); ok {
		caps.NativeIdentitySelectors = v
	}
	return caps
}

func (d *ControlDispatcher) do(ctx context.Context, method, endpoint string, body []byte, token string) (map[string]any, error) {
	var lastError error
	for attempt := 0; attempt < d.attempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(float64(d.initialDelay) * math.Pow(d.retryMultiplier, float64(attempt-1)))
			if delay > 0 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(delay):
				}
			}
		}
		response, err := d.doOnce(ctx, method, endpoint, body, token)
		if err == nil {
			return response, nil
		}
		lastError = err
		if !retryableAgentError(ctx, err) {
			break
		}
		slog.Warn("agent collection control failed, retrying", "attempt", attempt+1, "url", endpoint, "error", err)
	}
	return nil, lastError
}

func (d *ControlDispatcher) doOnce(ctx context.Context, method, endpoint string, body []byte, token string) (map[string]any, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("build agent request failed: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(AgentTokenHeader, token)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call agent failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, agentResponseLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read agent response failed: %w", err)
	}
	if len(data) > agentResponseLimit {
		return nil, fmt.Errorf("agent response exceeds %d bytes", agentResponseLimit)
	}
	path := req.URL.Path
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &AgentResponseError{StatusCode: resp.StatusCode, Path: path, Body: truncate(string(data), 512)}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("parse agent response failed: %w", err)
	}
	return decoded, nil
}

// retryableAgentError 只对传输错误与 5xx 重试；4xx 是确定性结果，501 属于显式不支持。
func retryableAgentError(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var responseErr *AgentResponseError
	if errors.As(err, &responseErr) {
		return responseErr.StatusCode >= 500 && responseErr.StatusCode != http.StatusNotImplemented
	}
	return true
}

func agentBaseURL(endpoint string) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", fmt.Errorf("invalid agent endpoint %q", endpoint)
	}
	path := strings.TrimRight(u.Path, "/")
	return u.Scheme + "://" + u.Host + path, nil
}

func isDecimal(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func intValue(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		parsed, err := strconv.Atoi(x.String())
		return parsed, err == nil
	case string:
		parsed, err := strconv.Atoi(x)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func boolValue(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		parsed, err := strconv.ParseBool(x)
		return parsed, err == nil
	default:
		return false, false
	}
}

func stringValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
