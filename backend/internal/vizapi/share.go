// share.go 分享与 Agent Token 的 cookie 认证端点（Phase 3 Task 8）。
//
// 移植权威：legacy/backend/api/share.py（cookie 面）+ 同源的 intro 端点由
// intro.go 承载、relay 由 relay.go 承载、availability 由 availability.go 承载。
//
// 路由挂载（对照 legacy app/main.py：share/relay/agent/streaming 四个 router 均
// prefix="/api/v2"）——本注册函数挂到 /api/v2 组，路径自带 /joblens 与 /docs：
//
//	POST   /joblens/share          幂等创建数据分享链接
//	GET    /joblens/agent-token    查询当前用户 Agent Token（不存在 data=null）
//	POST   /joblens/agent-token    创建/轮换 Agent Token（user_groups 取会话快照）
//	DELETE /joblens/agent-token    撤销当前用户 Agent Token
//	GET    /share/:token           免认证数据中转（relay.go）
//	GET/POST /share/:token/stream  免认证 NDJSON 分享流（share_stream.go）
//	GET    /share/:token/availability 免认证可用性探测
//	GET    /docs/data-intro        公开双语字段释义（intro.go）
//	GET    /docs/data-intro/version 文档版本探针（intro.go）
//
// 响应形态：cookie 面成功用 T1 新信封（ok → {data,meta}）；凭证端点（share 创建、
// agent-token）错误用 HTTP 状态码 + {"error": {code,message}} 或 {"error": "..."}，
// 逐端点对齐 legacy。
package vizapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/share"
)

// ShareDeps 分享 / Agent 面（cookie + relay + intro + availability）路由依赖。
type ShareDeps struct {
	Config *config.Config
	Store  *store.Store
	Auth   *auth.Store

	// Cluster 供 relay/availability 解析集群类型与已授权 tags。
	Cluster *cluster.Manager
	// Query / ESManager 供 relay 的单 PIT 流与 availability 的单次聚合使用。
	Query     *service.QueryService
	ESManager *repository.ClientManager
}

// RegisterShareRoutes 注册分享面路由（调用方挂到 /api/v2 组；T11 装配）。
func RegisterShareRoutes(rg *gin.RouterGroup, deps ShareDeps) {
	newShareHandler(deps).register(rg)
}

// shareHandler 持有分享面共享依赖与可注入接缝。
type shareHandler struct {
	deps     ShareDeps
	authDeps AuthDeps

	// relaySource 是 relay 单 PIT 流的消费接缝（生产为 QueryService 适配）。
	relaySource share.RelaySource
	// availabilityCounter 是 availability 单次聚合接缝（生产为 ES terms 聚合）。
	availabilityCounter share.AvailabilityCounter
	// admission 是 availability 的并发准入（限额同 Viz.StreamAdmission*）。
	admission *detail.Admission
	// mappings 供 relay/stream 的 condor tag 解析。
	mappings *cluster.Mappings
}

// newShareHandler 构造 handler：注入生产 relay/availability 接缝。
func newShareHandler(deps ShareDeps) *shareHandler {
	h := &shareHandler{
		deps:                deps,
		authDeps:            AuthDeps{Config: deps.Config, Store: deps.Store, Auth: deps.Auth},
		mappings:            loadClusterMappings(deps.Config),
		relaySource:         &share.QueryRelaySource{Query: deps.Query},
		availabilityCounter: newESAvailabilityCounter(deps.Query, deps.ESManager, deps.Config),
		admission:           detail.NewAdmission(admissionLimits(deps.Config)),
	}
	return h
}

// register 注册分享面全部路由（对照 legacy share_router + relay_router +
// streaming_router 的 availability）。
func (h *shareHandler) register(rg *gin.RouterGroup) {
	rg.POST("/joblens/share", h.createJobShare)
	rg.GET("/joblens/agent-token", h.getAgentToken)
	rg.POST("/joblens/agent-token", h.upsertAgentToken)
	rg.DELETE("/joblens/agent-token", h.revokeAgentToken)
	rg.GET("/share/:token", h.getSharedJobData)
	rg.GET("/share/:token/stream", h.shareStream)
	rg.POST("/share/:token/stream", h.shareStream)
	rg.GET("/share/:token/availability", h.availability)
	rg.GET("/docs/data-intro", h.dataIntro)
	rg.GET("/docs/data-intro/version", h.dataIntroVersion)
}

// vizConfig 返回 VizConfig 指针（deps.Config 缺失时 nil）。
func (h *shareHandler) vizConfig() *config.VizConfig {
	if h.deps.Config == nil {
		return nil
	}
	return &h.deps.Config.Viz
}

// shareTTLHours 对齐 legacy get_share_ttl_hours（默认 168）。
func (h *shareHandler) shareTTLHours() int {
	if viz := h.vizConfig(); viz != nil && viz.ShareTTLHours > 0 {
		return viz.ShareTTLHours
	}
	return 168
}

// agentTokenTTLHours 对齐 legacy get_agent_token_ttl_hours（默认 720）。
func (h *shareHandler) agentTokenTTLHours() int {
	if viz := h.vizConfig(); viz != nil && viz.AgentTokenTTLHours > 0 {
		return viz.AgentTokenTTLHours
	}
	return 720
}

// publicBaseURL 构建对外绝对 URL 的 base（对齐 legacy share.service.build_public_url）：
// 优先 env 显式配置；否则组合标准转发头恢复公网形态；再无则回退请求自身。
func (h *shareHandler) publicBaseURL(c *gin.Context) string {
	if viz := h.vizConfig(); viz != nil && viz.PublicBaseURL != "" {
		return viz.PublicBaseURL
	}
	scheme := firstForwarded(c, "X-Forwarded-Proto")
	if scheme == "" {
		if c.Request.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	host := firstForwarded(c, "X-Forwarded-Host")
	if host == "" {
		host = c.Request.Host
	}
	prefix := strings.TrimRight(firstForwarded(c, "X-Forwarded-Prefix"), "/")
	return scheme + "://" + host + prefix
}

// firstForwarded 取转发头第一段（多级反代会产生逗号串联值）。
func firstForwarded(c *gin.Context, name string) string {
	return strings.TrimSpace(strings.Split(c.GetHeader(name), ",")[0])
}

// cookieUsername 对齐 legacy get_username + get_is_admin（与 T2/T3 同款语义）：
// disabled/dev 回落 fallback user；external_ticket/legacy_compat 无会话抛
// 401 {"detail":"No valid session"}；其余模式保留「空用户名继续」。
func cookieUsername(c *gin.Context, deps AuthDeps) (string, *store.SessionUser, bool) {
	user, err := currentUser(c, deps)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return "", nil, false
	}
	username := ""
	if user != nil {
		username = user.Username
	}
	if username == "" {
		mode := modeOf(deps)
		if mode == "external_ticket" || mode == "legacy_compat" {
			abortDetail(c, http.StatusUnauthorized, "No valid session")
			return "", nil, false
		}
	}
	return username, user, true
}

// createJobShare 对齐 create_job_share_endpoint（share.py:66-111）：
// body 必须是 JSON 对象，cluster_name/job_id 必填，user_groups 必须是列表（默认空）。
func (h *shareHandler) createJobShare(c *gin.Context) {
	username, _, ok := cookieUsername(c, h.authDeps)
	if !ok {
		return
	}
	body, ok := decodeJSONObject(c)
	if !ok {
		WriteErr(c, http.StatusBadRequest, "INVALID_REQUEST", "request body must be valid JSON")
		return
	}
	clusterName, _ := body["cluster_name"].(string)
	jobID, _ := body["job_id"].(string)
	if clusterName == "" || jobID == "" {
		WriteErr(c, http.StatusBadRequest, "INVALID_REQUEST", "cluster_name and job_id are required")
		return
	}
	groups, ok := stringListField(body["user_groups"])
	if !ok {
		WriteErr(c, http.StatusBadRequest, "INVALID_REQUEST", "user_groups must be a list")
		return
	}

	link, err := share.CreateJobShare(c.Request.Context(), h.deps.Store, share.CreateShareParams{
		ClusterName:   clusterName,
		JobID:         jobID,
		UserGroups:    groups,
		CreatedBy:     username,
		TTLHours:      h.shareTTLHours(),
		PublicBaseURL: h.publicBaseURL(c),
	})
	if err != nil {
		// token 值不入日志。
		WriteErr(c, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create share link")
		return
	}
	WriteOK(c, link, nil)
}

// getAgentToken 对齐 get_agent_token_endpoint（share.py:117-126）：无记录 data=null，
// Cache-Control: no-store。
func (h *shareHandler) getAgentToken(c *gin.Context) {
	username, _, ok := cookieUsername(c, h.authDeps)
	if !ok {
		return
	}
	row, err := h.deps.Store.GetAgentToken(c.Request.Context(), username)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.Header("Cache-Control", "no-store")
	WriteOK(c, share.AgentTokenViewFrom(row), nil)
}

// upsertAgentToken 对齐 upsert_agent_token_endpoint（share.py:129-149）：
// user_groups 一律取服务端 session 用户快照，忽略请求体（防越权）。
func (h *shareHandler) upsertAgentToken(c *gin.Context) {
	username, user, ok := cookieUsername(c, h.authDeps)
	if !ok {
		return
	}
	sessionGroups := []string{}
	if user != nil {
		sessionGroups = user.Groups
	}
	row, err := h.deps.Store.UpsertAgentToken(c.Request.Context(), username, sessionGroups, h.agentTokenTTLHours())
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.Header("Cache-Control", "no-store")
	WriteOK(c, share.AgentTokenViewFrom(row), nil)
}

// revokeAgentToken 对齐 revoke_agent_token_endpoint（share.py:152-159）：ok(None)。
func (h *shareHandler) revokeAgentToken(c *gin.Context) {
	username, _, ok := cookieUsername(c, h.authDeps)
	if !ok {
		return
	}
	if err := h.deps.Store.RevokeAgentToken(c.Request.Context(), username); err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	WriteOK(c, nil, nil)
}

// decodeJSONObject 严格解析请求体为 JSON 对象；非法/非对象返回 ok=false。
func decodeJSONObject(c *gin.Context) (map[string]any, bool) {
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	var body map[string]any
	if err := decoder.Decode(&body); err != nil {
		return nil, false
	}
	return body, true
}

// stringListField 解析 JSON 字符串数组；键缺失/null 视为空列表（对齐 Python
// `body.get("user_groups") or []`），非列表或含非字符串元素返回 ok=false。
func stringListField(value any) ([]string, bool) {
	if value == nil {
		return []string{}, true
	}
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			// 对齐 Python [str(g) for g in user_groups]：标量按 str() 归一。
			out = append(out, jsonScalarString(item))
			continue
		}
		out = append(out, text)
	}
	return out, true
}
