// agent.go 免认证 Agent 端点（Phase 3 Task 8）。
//
// 移植权威：legacy/backend/api/agent.py。
//
// 路由挂载（对照 legacy app/main.py 的 agent_router prefix="/api/v2"）：
//
//	POST /agent/:token/collect  以 token 所属用户身份触发采集（best-effort 幂等）
//	POST /agent/:token/share    以 token 所属用户身份幂等生成分享链接
//	GET  /agent/:token/guide    内嵌 token 的使用指南（有意回显 token，no-store）
//
// token 即凭证（用户级 Agent Token），标准 HTTP 语义：
// 404 token 不存在 / 410 token 过期或撤销 / 400 参数错误 / 502 上游失败
// / 429 采集并发闸拒绝（+ Retry-After: 2）。除 guide 外 token 值绝不写入响应或
// 日志（/api/v2/agent/ 前缀已由 middleware.RedactTokenPath 覆盖）。
//
// user_groups 一律取 token 快照，忽略请求体，避免客户端越权扩大采集范围。
package vizapi

import (
	"context"
	"encoding/json"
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
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
	"github.com/joblens/tap/internal/viz/records"
	"github.com/joblens/tap/internal/viz/share"
)

// AgentDeps Agent 面路由依赖（T11 装配用）。
type AgentDeps struct {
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
	h.agentCollect = h.defaultAgentCollect()
	return h
}

// defaultAgentCollect 构造生产采集组合：解析集群 → T5 聚合预检 + 串行 tag 触发。
func (h *agentHandler) defaultAgentCollect() func(context.Context, string, string, any, []string) monitor.CollectResult {
	return func(ctx context.Context, clusterName, jobID string, rawJobID any, groups []string) monitor.CollectResult {
		rc, err := h.jobs.ResolveCluster(clusterName)
		if err != nil {
			return monitor.CollectResult{Status: "500", Msg: err.Error(), Data: nil}
		}
		return h.monitor.TriggerCollect(ctx, rc, monitor.CollectParams{
			ClusterName: clusterName,
			JobID:       jobID,
			RawJobID:    rawJobID,
			Groups:      groups,
		})
	}
}

func (h *agentHandler) register(rg *gin.RouterGroup) {
	rg.POST("/agent/:token/collect", h.collect)
	rg.POST("/agent/:token/share", h.createShare)
	rg.GET("/agent/:token/guide", h.guide)
}

// collect 对齐 agent_trigger_collect（agent.py:117-172）。
func (h *agentHandler) collect(c *gin.Context) {
	row, ok := h.loadAgentToken(c)
	if !ok {
		return
	}
	job, ok := validateAgentJobBody(c)
	if !ok {
		return
	}
	groups := share.ParseUserGroups(row.UserGroups)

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

	if err := h.deps.Store.TouchAgentToken(c.Request.Context(), c.Param("token")); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "collection trigger failed"})
		return
	}
	recorded := h.ensureMonitorRecord(c.Request.Context(), row, job, groups)
	c.JSON(http.StatusOK, gin.H{
		"status":   "accepted",
		"message":  defaultIfEmpty(result.Msg, "collection triggered"),
		"recorded": recorded,
		"note":     "data may take seconds to appear; poll the share URL",
	})
}

// createShare 对齐 agent_create_share（agent.py:175-211）：
// 仅回传 5 个公开链接字段，不含 token。
func (h *agentHandler) createShare(c *gin.Context) {
	row, ok := h.loadAgentToken(c)
	if !ok {
		return
	}
	job, ok := validateAgentJobBody(c)
	if !ok {
		return
	}
	groups := share.ParseUserGroups(row.UserGroups)

	link, err := share.CreateJobShare(c.Request.Context(), h.deps.Store, share.CreateShareParams{
		ClusterName:   job.ClusterName,
		JobID:         job.JobID,
		UserGroups:    groups,
		CreatedBy:     row.Username,
		TTLHours:      h.share.shareTTLHours(),
		PublicBaseURL: h.share.publicBaseURL(c),
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "share creation failed"})
		return
	}
	if err := h.deps.Store.TouchAgentToken(c.Request.Context(), c.Param("token")); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "share creation failed"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"url":              link.URL,
		"stream_url":       link.StreamURL,
		"availability_url": link.AvailabilityURL,
		"protocol_version": link.ProtocolVersion,
		"expires_at":       link.ExpiresAt,
	})
}

// guide 对齐 agent_guide（agent.py:214-231）：正文有意回显 token，
// 故设置 Cache-Control: no-store。
func (h *agentHandler) guide(c *gin.Context) {
	row, ok := h.loadAgentToken(c)
	if !ok {
		return
	}
	_ = row
	token := c.Param("token")
	baseURL := h.share.publicBaseURL(c)
	if err := h.deps.Store.TouchAgentToken(c.Request.Context(), token); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent guide unavailable"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(share.BuildAgentGuide(baseURL, token)))
}

// loadAgentToken 校验 Agent Token：不存在 404、过期/撤销 410。
//
// 偏差：store 未暴露 Get+Touch 单事务 API 且本任务禁止修改 store，故校验与 touch
// 为两次调用；校验在前保证撤销即时生效语义不变（见报告）。
func (h *agentHandler) loadAgentToken(c *gin.Context) (*store.AgentToken, bool) {
	row, err := h.deps.Store.GetAgentTokenByToken(c.Request.Context(), c.Param("token"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return nil, false
	}
	if row == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "agent token not found"})
		return nil, false
	}
	if !share.AgentTokenValid(row) {
		c.JSON(http.StatusGone, gin.H{"error": "agent token expired or revoked"})
		return nil, false
	}
	return row, true
}

// ensureMonitorRecord 对齐 _ensure_monitor_record（agent.py:41-71）：
// 幂等写入 token 用户的监控历史；失败不影响已成功的采集结果，仅返回 false。
func (h *agentHandler) ensureMonitorRecord(ctx context.Context, row *store.AgentToken, job agentJob, groups []string) bool {
	if h.addMonitorRecord == nil {
		return false
	}
	_, err := h.addMonitorRecord(ctx, records.AddParams{
		Username: row.Username,
		IsAdmin:  false,
		JobInfo: map[string]any{
			"owner": row.Username,
			"jobId": job.JobID,
			// agent 无调度器信息，startTime/nodeIp 留空（nodeIp 由 service 兜底）。
			"startTime":        "",
			"monitorStartTime": monitorStartTime(h.now()),
		},
		TgtUsername:    "",
		ClusterName:    job.ClusterName,
		UserGroupsList: groups,
	})
	return err == nil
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
