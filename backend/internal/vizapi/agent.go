// agent.go 访问令牌面端点（Phase 3 Task 8；公网收敛后统称"Agent 面"）。
//
// 移植权威：legacy/backend/api/agent.py。
//
// 路由挂载（统一前缀 /api/v2/agent/:token，认证由 AgentTokenAuth 中间件统一完成）：
//
//	POST /agent/:token/collect                以 token 所属用户身份触发采集（best-effort 幂等）
//	POST /agent/:token/renew                  令牌自续期（仅当前有效时可达；expires=max(既有, now+TTL)）
//	GET  /agent/:token/guide                  内嵌 token 的使用指南（有意回显 token，no-store）
//	GET  /agent/:token/skill                  与代码实际接口对齐的 TAP 查询手册（原 /skill 迁入）
//	GET  /agent/:token/data-intro             字段释义文档（原公开端点迁入，须凭证）
//	GET  /agent/:token/data-intro/version     字段释义文档版本探针
//	GET  /agent/:token/jobs/:cluster/:job     作业数据（原 share 面迁入）
//	GET|POST /agent/:token/jobs/:cluster/:job/stream      作业详情流（原 share 面迁入）
//	GET  /agent/:token/jobs/:cluster/:job/availability    数据可用性（原 share 面迁入）
//	GET  /agent/:token/jobs/:cluster/:job/coverage        数据覆盖区间（有数据的时间段）
//
// token 即凭证（用户级访问令牌），标准 HTTP 语义：
// 404 token 不存在 / 410 token 过期或撤销 / 400 参数错误 / 502 上游失败
// / 429 采集并发闸拒绝（+ Retry-After: 2）。除 guide/skill 外 token 值绝不写入
// 响应或日志（/api/v2/agent/ 前缀已由 middleware.RedactTokenPath 覆盖）。
//
// user_groups 一律取 token 快照，忽略请求体，避免客户端越权扩大采集范围。
package vizapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	skillpkg "github.com/joblens/tap/internal/skill"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
	"github.com/joblens/tap/internal/viz/records"
	"github.com/joblens/tap/internal/viz/share"
)

// AgentDeps Agent 面路由依赖（T11 装配用）。
type AgentDeps struct {
	Jobs      *jobs.Service
	Config    *config.Config
	Store     *store.Store
	Cluster   *cluster.Manager
	Query     *service.QueryService
	ESManager *repository.ClientManager
}

// RegisterAgentRoutes 注册 Agent 免认证路由（调用方挂到 /api/v2 组；T11 装配）。
func RegisterAgentRoutes(rg *gin.RouterGroup, deps AgentDeps) {
	newAgentHandler(deps).register(rg)
}

// agentJob 是 Agent 请求体校验后的作业标识。
type agentJob struct {
	ClusterName string
	JobID       string
}

// agentHandler 持有 Agent 面依赖与可注入接缝。
type agentHandler struct {
	deps    AgentDeps
	share   *shareHandler
	gate    *collectGate
	jobs    *jobs.Service
	monitor *monitor.Service

	// agentCollect 是 collect 的组合接缝（解析集群 + 触发采集）。
	agentCollect func(ctx context.Context, clusterName, jobID string, rawJobID any, groups []string) monitor.CollectResult
	// addMonitorRecord 是监控记录幂等写入接缝。
	addMonitorRecord func(ctx context.Context, p records.AddParams) (records.AddResult, error)
	// now 是监控起始时间接缝（测试可注入）。
	now func() time.Time
}

// newAgentHandler 构造 handler：复用 T5 的采集组合与 records 服务。
func newAgentHandler(deps AgentDeps) *agentHandler {
	h := &agentHandler{
		deps:    deps,
		share:   newShareHandler(ShareDeps{Config: deps.Config, Store: deps.Store, Cluster: deps.Cluster, Query: deps.Query, ESManager: deps.ESManager}),
		gate:    newCollectGate(collectLimitFromEnv()),
		jobs:    jobs.NewService(deps.Config, deps.Cluster, deps.Store),
		monitor: monitor.NewService(deps.Config, deps.Query, deps.ESManager),
		now:     time.Now,
	}
	h.addMonitorRecord = func(ctx context.Context, p records.AddParams) (records.AddResult, error) {
		return records.NewService(deps.Store).AddRecord(ctx, p)
	}
	if deps.Jobs != nil {
		h.jobs = deps.Jobs
	}
	if deps.Config != nil && deps.Cluster != nil {
		collection := service.NewCollectionService(deps.Config, deps.Cluster)
		h.monitor.SetCollectTrigger(collection.TriggerCollection)
		h.monitor.SetDirectCollectTrigger(collection.TriggerDirectCollection)
	}
	h.agentCollect = h.defaultAgentCollect()
	return h
}

// defaultAgentCollect 构造生产采集组合：解析集群 → T5 聚合预检 + 串行 tag 触发。
func (h *agentHandler) defaultAgentCollect() func(context.Context, string, string, any, []string) monitor.CollectResult {
	return func(ctx context.Context, clusterName, jobID string, rawJobID any, groups []string) monitor.CollectResult {
		scope := requestJobScope(ctx)
		if scope == nil {
			return monitor.CollectResult{Status: "403", Msg: "job is not visible"}
		}
		rc := scope.ResolvedCluster()
		from, to, err := scope.ClampWindow("", "")
		if err != nil {
			return monitor.CollectResult{Status: "403", Msg: err.Error()}
		}
		return h.monitor.TriggerCollect(ctx, rc, monitor.CollectParams{
			From: from, To: to,
			ClusterName:    scope.ClusterName(),
			JobID:          jobID,
			RawJobID:       rawJobID,
			Groups:         groups,
			AuthorizedJobs: scope.Jobs(),
		})
	}
}

// register 注册访问令牌面全部路由（统一认证：AgentTokenAuth 校验 :token）。
// 数据消费路径由原 share 面迁入并携带作业标识（集群/作业不再是令牌的绑定属性）。
func (h *agentHandler) register(rg *gin.RouterGroup) {
	group := rg.Group("/agent/:token")
	group.Use(AgentTokenAuth(h.deps.Store))
	group.POST("/collect", h.collect)
	group.POST("/renew", h.renew)
	group.GET("/guide", h.guide)
	group.GET("/resources/*resource", h.resource)
	group.GET("/skill", h.skill)
	group.GET("/data-intro", h.share.dataIntro)
	group.GET("/data-intro/version", h.share.dataIntroVersion)
	jobGroup := group.Group("/jobs/:cluster/:job", h.requireJobVisible)
	jobGroup.GET("", h.share.getJobData)
	jobGroup.GET("/stream", h.share.jobStream)
	jobGroup.POST("/stream", h.share.jobStream)
	jobGroup.GET("/availability", h.share.jobAvailability)
	jobGroup.GET("/coverage", h.share.jobCoverage)
}

// errBareCondorJobID 仅 Agent 接口使用；legacy job_opt 保持既有参数契约。
var errBareCondorJobID = errors.New("Condor job_id must be <Cluster>.<Proc> (e.g. 9848641.0)")

// checkAgentJobID 在调度器查询前明确提示缺少 Condor ProcId 的裸数字 ID。
func (h *agentHandler) checkAgentJobID(clusterName, jobID string) error {
	if jobID == "" {
		return nil
	}
	for _, digit := range jobID {
		if digit < '0' || digit > '9' {
			return nil
		}
	}
	rc, err := h.jobs.ResolveCluster(clusterName)
	if err != nil {
		return err
	}
	if rc.Type == "condor" {
		return errBareCondorJobID
	}
	return nil
}

// collect 对齐 agent_trigger_collect（agent.py:117-172）。
func (h *agentHandler) collect(c *gin.Context) {
	row := agentTokenFromContext(c)
	if row == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	job, ok := validateAgentJobBody(c)
	if !ok {
		return
	}
	if err := h.checkAgentJobID(job.ClusterName, job.JobID); err != nil {
		if errors.Is(err, errBareCondorJobID) {
			abortDetail(c, http.StatusBadRequest, err.Error())
		} else {
			abortDetail(c, http.StatusInternalServerError, "internal error")
		}
		return
	}
	groups := share.ParseUserGroups(row.UserGroups)
	scope, err := h.jobs.AuthorizeJob(c.Request.Context(), jobs.JobAccessRequest{ClusterName: job.ClusterName, Username: row.Username, JobID: job.JobID, Groups: groups, LiveOnly: true, IsAdmin: row.IsAdmin})
	if err != nil {
		if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
			abortDetail(c, http.StatusForbidden, "job is not visible")
		} else {
			slog.Error("agent collect authorization failed",
				"cluster", job.ClusterName, "job_id", job.JobID,
				"username", row.Username, "error", err)
			abortDetail(c, http.StatusInternalServerError, "internal error")
		}
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), authorizedScopeKey{}, scope))

	if !h.gate.enter(job.ClusterName, job.JobID) {
		c.Header("Retry-After", "2")
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "collection busy"})
		return
	}
	defer h.gate.leave(job.ClusterName, job.JobID)

	result := h.agentCollect(c.Request.Context(), job.ClusterName, job.JobID, job.JobID, groups)
	if result.Status != "200" {
		// 对齐 Python：PluginStatus.SUCCESS 之外一律 502（含 J02 全失败）。
		c.JSON(http.StatusBadGateway, gin.H{"error": "collection failed", "message": result.Msg})
		return
	}

	recorded := h.ensureMonitorRecord(c.Request.Context(), row, job, groups, scope)
	c.JSON(http.StatusOK, gin.H{
		"status":   "accepted",
		"message":  defaultIfEmpty(result.Msg, "collection triggered"),
		"recorded": recorded,
		"note":     "data may take seconds to appear; re-query the job data link",
	})
}

// renew 令牌面自续期：仅在令牌当前有效时可达（过期/撤销由 AgentTokenAuth 统一
// 410 拦截，过期后无法自救，revoked 恒优先）。expires_at 推进到 max(既有值,
// now+TTL)：活跃 agent 每次续期最多把生命延长一个 TTL，静默闲置超过 TTL 仍会
// 失效，用户侧撤销/轮换立即终止续期能力。token 值与 user_groups/is_admin 快照
// 不变（快照语义见 agent-api.md §2）。
func (h *agentHandler) renew(c *gin.Context) {
	row := agentTokenFromContext(c)
	if row == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	updated, err := h.deps.Store.RenewAgentToken(c.Request.Context(), row.Token, h.share.agentTokenTTLHours())
	if err != nil {
		slog.Error("agent token renew failed", "username", row.Username, "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	if updated == nil || !share.TokenValid(updated.Revoked, updated.ExpiresAt) {
		// 续期窗口内被并发撤销/过期：按统一语义 410。
		c.JSON(http.StatusGone, gin.H{"error": "agent token expired or revoked"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"status": "renewed", "expires_at": updated.ExpiresAt})
}

// resource 通过 Agent Token 提供随服务部署的版本化只读模板和脚本。
func (h *agentHandler) resource(c *gin.Context) {
	body, contentType, ok := share.AgentResource(strings.TrimPrefix(c.Param("resource"), "/"))
	c.Header("Cache-Control", "no-store")
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:])[:16] + `"`
	c.Header("ETag", etag)
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, contentType, body)
}

// skill 返回与代码实际接口对齐的 TAP 查询手册（公网收敛后原 /skill 迁入；
// 正文回显令牌，故 Cache-Control: no-store）。
func (h *agentHandler) skill(c *gin.Context) {
	token := c.Param("token")
	baseURL := h.share.publicBaseURL(c)
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(skillpkg.RenderAgentSkill(baseURL, token)))
}

// registryAliases 从部署的采集器注册表构建「别名 → ES 路径」映射。
// 这是字段别名的唯一来源：guide 的别名表与 /skill 的指向都以此为准，
// 不再由 data_intro.json / api_skill.md 各存一份副本。
func registryAliases(cfg *config.Config) map[string]string {
	if cfg == nil || cfg.Registry == nil {
		return nil
	}
	aliases := make(map[string]string)
	for _, alias := range cfg.Registry.AllAliases() {
		if field, ok := cfg.Registry.GetESField(alias); ok {
			aliases[alias] = field
		}
	}
	return aliases
}

// guide 对齐 agent_guide（agent.py:214-231）：正文有意回显 token，
// 故设置 Cache-Control: no-store；同时给出内容 ETag 供 If-None-Match 重验证
// （指南约 40KB 且含脚本与字段口径，304 可省一次全量传输）。
func (h *agentHandler) guide(c *gin.Context) {
	token := c.Param("token")
	baseURL := h.share.publicBaseURL(c)
	text := share.BuildAgentGuide(baseURL, token, registryAliases(h.deps.Config))
	etag := `"` + guideETag(text) + `"`
	c.Header("Cache-Control", "no-store")
	c.Header("ETag", etag)
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(text))
}

// guideETag 是指南内容的短哈希（SHA-256 前 16 位十六进制，与 data-intro 版本同风格）：
// 只用于重验证，不泄漏正文与令牌。
func guideETag(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:16]
}

// ensureMonitorRecord 对齐 _ensure_monitor_record（agent.py:41-71）：
// 幂等写入 token 用户的监控历史；失败不影响已成功的采集结果，仅返回 false。
// 管理员跨属主触发时 owner 记调度器返回的真实属主（Raw 的 "owner" 键），
// 避免监控历史归属到代查管理员名下。
func (h *agentHandler) ensureMonitorRecord(ctx context.Context, row *store.AgentToken, job agentJob, groups []string, scope *jobs.AuthorizedJobScope) bool {
	if h.addMonitorRecord == nil {
		return false
	}
	for _, owner := range scope.Owners() {
		startTime, nodeIP := "", ""
		for _, observed := range scope.Jobs() {
			if observed["owner"] != owner {
				continue
			}
			startTime, _ = observed["jobStartTime"].(string)
			nodeList, _ := observed["JobNodeList"].(string)
			if nodeList != "" {
				parts := strings.Split(nodeList, "@")
				nodeIP = parts[len(parts)-1]
			}
			break
		}
		_, err := h.addMonitorRecord(ctx, records.AddParams{
			Username: row.Username,
			IsAdmin:  row.IsAdmin,
			JobInfo: map[string]any{
				"owner":            owner,
				"jobId":            job.JobID,
				"startTime":        startTime,
				"nodeIp":           nodeIP,
				"monitorStartTime": monitorStartTime(h.now()),
			},
			TgtUsername:    owner,
			ClusterName:    job.ClusterName,
			UserGroupsList: groups,
		})
		if err != nil {
			return false
		}
	}
	return true
}

// validateAgentJobBody 校验 {cluster_name, job_id} 请求体（对齐 agent.py:102-114）。
func validateAgentJobBody(c *gin.Context) (agentJob, bool) {
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	var body map[string]any
	if err := decoder.Decode(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "request body must be a JSON object"})
		return agentJob{}, false
	}
	clusterName, _ := body["cluster_name"].(string)
	jobID, _ := body["job_id"].(string)
	if clusterName == "" || jobID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cluster_name and job_id are required"})
		return agentJob{}, false
	}
	return agentJob{ClusterName: clusterName, JobID: jobID}, true
}

// monitorStartTime 对齐 agent.py 的 _monitor_start_time：Asia/Shanghai 时区、
// 格式 `%m-%d-%Y, %H:%M:%S`（前端 detail 页 toLocaleString('en-US') 依赖该格式）。
func monitorStartTime(now time.Time) string {
	location := shanghaiLocation()
	return now.In(location).Format("01-02-2006, 15:04:05")
}

// shanghaiLocation 返回 Asia/Shanghai 时区；tzdata 缺失时回退固定 +8。
func shanghaiLocation() *time.Location {
	if location, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return location
	}
	return time.FixedZone("CST", 8*3600)
}

// ---------------------------------------------------------------------------
// 采集并发闸（对齐 legacy services/collect_gate.py）
// ---------------------------------------------------------------------------

// collectGate 是「同 (cluster, job) 去重 + 全局并发上限」的采集闸。
// 不同 (cluster, job) 可并发，直到 active 数达到 limit；重复键直接拒绝。
type collectGate struct {
	mu     sync.Mutex
	active map[string]struct{}
	limit  int
}

// newCollectGate 构造采集闸；limit<=0 回退 legacy 默认 2。
func newCollectGate(limit int) *collectGate {
	if limit <= 0 {
		limit = 2
	}
	return &collectGate{active: map[string]struct{}{}, limit: limit}
}

// enter 尝试占用 (cluster, job)；已在途或超过全局上限返回 false。
func (g *collectGate) enter(cluster, job string) bool {
	key := cluster + "\x00" + job
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.active[key]; exists || len(g.active) >= g.limit {
		return false
	}
	g.active[key] = struct{}{}
	return true
}

// leave 释放 (cluster, job)。
func (g *collectGate) leave(cluster, job string) {
	key := cluster + "\x00" + job
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.active, key)
}

// collectLimitFromEnv 读取 JOBLENS_STREAM_COLLECT_LIMIT（对齐 legacy StreamSettings
// collect_limit 的环境变量覆盖），非法/缺失回退 2。
func collectLimitFromEnv() int {
	raw := strings.TrimSpace(os.Getenv("JOBLENS_STREAM_COLLECT_LIMIT"))
	if raw == "" {
		return 2
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 2
	}
	return value
}
