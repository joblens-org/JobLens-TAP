// records.go 监控记录与可见性路由（Phase 3 Task 3）。
//
// 路由（调用方挂到 /api/v2 组，路径自带 /joblens）：
//
//	POST /joblens/monitor_record  幂等写入监控记录
//	GET  /joblens/is_recorded     作业是否已有监控记录（按 owner 过滤）
//	GET  /joblens/user_records    用户监控记录列表
//	POST /joblens/job_is_exist    调度器存在性 + 本地记录兜底
//	PATCH /joblens/monitor_records/:id/note     属主修改备注
//	PATCH /joblens/monitor_records/:id/archive  属主归档/恢复
//
// 移植权威：legacy/backend/api/joblens.py L283–456 与
// legacy/backend/services/record_service.py；记录读写在 internal/viz/records，
// 作业存在性经 internal/viz/jobs（T2）完成。
//
// 原四端点旧 {status,msg,data} 形态（逐端点核对 joblens.py）；新增写端点
// 成功时同形态，输入/授权错误使用 HTTP 4xx：
//   - monitor_record：200 "Success!" / 200 "Job has been record" / 500；
//   - is_recorded：200 / J06 "无记录" / 500；
//   - user_records：200 / 400（空用户名）/ 500；
//   - job_is_exist：200 / J05 "已停止但有记录" / J01 "确认不存在" /
//     J07 "调度器暂不可用" / 400 / 500。
//
// 认证：与 legacy 一致，为前端 cookie 面端点——由 T9 中间件统一 401，端点自身
// 保留旧端点的会话语义；新增写端点校验 CSRF 与记录属主。
package vizapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/records"
	"github.com/joblens/tap/internal/viz/usergroups"
)

// PluginStatus 子集（对照 legacy/backend/api/status.py）：仅取本文件用到的分支码。
const (
	pluginSuccess             = "200"
	pluginInternalError       = "500"
	pluginUpstreamUnavailable = "J07" // SCHEDULER_UNAVAILABLE：上游查询失败，结果未知（可重试）
	pluginStopButRecord       = "J05" // STOP_BUT_RECORDED：作业已停止但有记录
	pluginJobNotExist         = "J01" // JOB_NOT_EXIST：调度器无此作业且无记录
	pluginNoRecordForJob      = "J06" // NO_RECORD_FOR_JOB：无监控记录
)

// RecordDeps 监控记录路由依赖（T11 装配用）。
type RecordDeps struct {
	Config  *config.Config
	Store   *store.Store
	Auth    *auth.Store
	Cluster *cluster.Manager
	// Jobs 是 T2 的作业查询服务；nil 时按 T2 同款构造（装配方通常显式注入）。
	Jobs *jobs.Service
}

// recordHandler 持有路由共享依赖：记录服务、作业服务与认证解析。
type recordHandler struct {
	deps     RecordDeps
	service  *records.Service
	jobs     *jobs.Service
	authDeps AuthDeps
}

// RegisterRecordRoutes 注册记录与可见性路由（调用方挂到 /api/v2 组）。
func RegisterRecordRoutes(rg *gin.RouterGroup, deps RecordDeps) {
	newRecordHandler(deps).register(rg)
}

// newRecordHandler 构造 handler：记录服务复用 store，作业服务缺省时同 T2 构造。
func newRecordHandler(deps RecordDeps) *recordHandler {
	jobService := deps.Jobs
	if jobService == nil {
		jobService = jobs.NewService(deps.Config, deps.Cluster, deps.Store)
	}
	return &recordHandler{
		deps:     deps,
		service:  records.NewService(deps.Store),
		jobs:     jobService,
		authDeps: AuthDeps{Config: deps.Config, Store: deps.Store, Auth: deps.Auth},
	}
}

func (h *recordHandler) register(rg *gin.RouterGroup) {
	rg.POST("/joblens/monitor_record", h.monitorRecord)
	rg.GET("/joblens/is_recorded", h.isRecorded)
	rg.GET("/joblens/user_records", h.userRecords)
	rg.POST("/joblens/job_is_exist", h.jobIsExist)
	rg.PATCH("/joblens/monitor_records/:id/note", h.updateRecordNote)
	rg.PATCH("/joblens/monitor_records/:id/archive", h.updateRecordArchive)
}

// vizConfig 返回 VizConfig 指针（deps.Config 缺失时 nil，由调用方兜底）。
func (h *recordHandler) vizConfig() *config.VizConfig {
	if h.deps.Config == nil {
		return nil
	}
	return &h.deps.Config.Viz
}

// currentUsername 对齐 legacy get_username + get_is_admin（与 T2 同款语义）：
// disabled/dev 回落 fallback user；external_ticket/legacy_compat 无会话抛 401
// {"detail":"No valid session"}；其余模式保留「空用户名继续」。
func (h *recordHandler) currentUsername(c *gin.Context) (string, *store.SessionUser, bool) {
	user, err := currentUser(c, h.authDeps)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return "", nil, false
	}
	username := ""
	if user != nil {
		username = user.Username
	}
	if username == "" {
		mode := modeOf(h.authDeps)
		if mode == "external_ticket" || mode == "legacy_compat" {
			abortDetail(c, http.StatusUnauthorized, "No valid session")
			return "", nil, false
		}
	}
	return username, user, true
}

// monitorRecord 对齐 add_joblens_monitor_record（joblens.py:283-320）：
// 幂等写入，成功与幂等命中均为 200，仅 msg 不同；异常统一 500。
func (h *recordHandler) monitorRecord(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		writeLegacyRecord(c, pluginInternalError, "Error: "+err.Error(), nil)
		return
	}

	result, err := h.addMonitorRecord(c, username, isAdmin, body)
	if err != nil {
		if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
			writeLegacyRecord(c, "403", "job is not visible", nil)
			return
		}
		writeLegacyRecord(c, pluginInternalError, "Error: "+err.Error(), nil)
		return
	}
	if !result.Created {
		writeLegacyRecord(c, pluginSuccess, "Job has been record", nil)
		return
	}
	writeLegacyRecord(c, pluginSuccess, "Success!", nil)
}

// addMonitorRecord 解析请求体并委托 records.Service；缺 jobInfo/tgt_username/
// cluster_name 键时报错（对照 Python 的 KeyError → 端点 500）。
func (h *recordHandler) addMonitorRecord(c *gin.Context, username string, isAdmin bool, body map[string]any) (records.AddResult, error) {
	jobInfoValue, ok := body["jobInfo"]
	if !ok {
		return records.AddResult{}, errors.New("'jobInfo'")
	}
	jobInfo, ok := jobInfoValue.(map[string]any)
	if !ok {
		return records.AddResult{}, errors.New("'jobInfo'")
	}
	tgtValue, ok := body["tgt_username"]
	if !ok {
		return records.AddResult{}, errors.New("'tgt_username'")
	}
	clusterValue, ok := body["cluster_name"]
	if !ok {
		return records.AddResult{}, errors.New("'cluster_name'")
	}
	tgtUsername, _ := tgtValue.(string)
	clusterName, _ := clusterValue.(string)
	user, err := currentUser(c, h.authDeps)
	if err != nil {
		return records.AddResult{}, err
	}
	groups, err := usergroups.EffectiveUserGroups(h.vizConfig(), usergroups.SessionGroups(user), username, isAdmin, optionalString(tgtUsername), usergroups.StringList(body["user_groups"]))
	if err != nil {
		return records.AddResult{}, err
	}
	owner := username
	if isAdmin && tgtUsername != "" {
		owner = tgtUsername
	}
	scope, err := h.jobs.AuthorizeJob(c.Request.Context(), jobs.JobAccessRequest{ClusterName: clusterName, Username: owner, JobID: jsonScalarString(jobInfo["jobId"]), Groups: groups, LiveOnly: true, IsAdmin: isAdmin})
	if err != nil {
		return records.AddResult{}, err
	}

	return h.service.AddRecord(c.Request.Context(), records.AddParams{
		Username:       username,
		IsAdmin:        isAdmin,
		JobInfo:        jobInfo,
		TgtUsername:    tgtUsername,
		ClusterName:    scope.ClusterName(),
		UserGroupsList: groups,
	})
}

// isRecorded 对齐 get_job_is_recorded（joblens.py:326-354）：命中 200、无记录 J06、
// 异常 500；job_id/cluster_name 为必填 Query（缺失对应 FastAPI 422）。
func (h *recordHandler) isRecorded(c *gin.Context) {
	username, _, ok := h.currentUsername(c)
	if !ok {
		return
	}
	jobID, hasJob := c.GetQuery("job_id")
	clusterName, hasCluster := c.GetQuery("cluster_name")
	if !hasJob || !hasCluster {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid query parameters")
		return
	}
	recorded, err := h.service.IsJobRecorded(c.Request.Context(), username, jobID, clusterName, queryStringPtr(c, "user_groups"))
	if err != nil {
		writeLegacyRecord(c, pluginInternalError, "ERROR: "+err.Error(), nil)
		return
	}
	if recorded {
		writeLegacyRecord(c, pluginSuccess, fmt.Sprintf("Record for job %s exist.", jobID), nil)
		return
	}
	writeLegacyRecord(c, pluginNoRecordForJob, fmt.Sprintf("No record for job %s", jobID), nil)
}

// userRecords 对齐 get_user_monitor_records（joblens.py:360-388）：空用户名 400；
// 成功 200 data 为记录列表；异常 500 "Internet Error"。
func (h *recordHandler) userRecords(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	if username == "" {
		writeLegacyRecord(c, "400", "Parameter verification failed", nil)
		return
	}
	isAdmin := user != nil && user.IsAdmin
	recs, err := h.service.GetUserRecords(c.Request.Context(), username, isAdmin,
		c.Query("tgt_username"), queryStringPtr(c, "user_groups"))
	if err != nil {
		writeLegacyRecord(c, pluginInternalError, "Internet Error: "+err.Error(), nil)
		return
	}
	writeLegacyRecord(c, pluginSuccess, "Success!", recs)
}

// jobIsExist 对齐 get_job_is_exist（joblens.py:394-455）：
// 有效用户组 → admin 代查 → cluster_name 必填 → 调度器存在性（OR 语义）→
// 不存在时本地记录兜底（J05/J01）。
//
// 成功分支 data 为命中作业条目列表（对齐 job_service.job_exists 的 list[dict]
// 返回），空列表走 J05/J01 兜底；分支码/msg/错误映射不变。
func (h *recordHandler) jobIsExist(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		writeLegacyRecord(c, pluginInternalError, "Failed to get user job: "+err.Error(), nil)
		return
	}
	jobIDValue, ok := body["jobId"]
	if !ok {
		writeLegacyRecord(c, pluginInternalError, "Failed to get user job: 'jobId'", nil)
		return
	}
	jobID, _ := jobIDValue.(string)
	if jobID == "" {
		jobID = fmt.Sprint(jobIDValue)
	}
	tgtUsername, _ := body["target_username"].(string)
	clusterName, _ := body["cluster_name"].(string)

	// explicit_groups：仅当键存在且非 null 时构造（对照 Python is not None 语义）。
	var explicitGroups []string
	if rawGroups, hasGroups := body["user_groups"]; hasGroups && rawGroups != nil {
		explicitGroups = usergroups.StringList(rawGroups)
	}
	groupsList, err := usergroups.EffectiveUserGroups(
		h.vizConfig(),
		usergroups.SessionGroups(user),
		username,
		isAdmin,
		optionalString(tgtUsername),
		explicitGroups,
	)
	if err != nil {
		writeLegacyRecord(c, pluginInternalError, "Failed to get user job: "+err.Error(), nil)
		return
	}

	if clusterName == "" {
		writeLegacyRecord(c, "400", "cluster_name is required", nil)
		return
	}
	// admin 代查：归属在用户组计算之后覆盖（对照 Python 顺序）。
	if isAdmin && tgtUsername != "" {
		username = tgtUsername
	}

	scope, err := h.jobs.AuthorizeJob(c.Request.Context(), jobs.JobAccessRequest{ClusterName: clusterName, Username: username, JobID: jobID, Groups: groupsList, IsAdmin: isAdmin})
	switch {
	case errors.Is(err, jobs.ErrJobNotVisible):
		// 只有所有 tag 都确认查不到、且没有可信 grant 时才走到这里。
		writeLegacyRecord(c, pluginJobNotExist, fmt.Sprintf("The user %s does not have a job named %s", username, jobID), nil)
		return
	case errors.Is(err, jobs.ErrSchedulerUnavailable):
		// 上游失败不能伪装成 J01；详细原因只进服务端日志，响应只给可重试提示。
		slog.Warn("job existence check unavailable",
			"cluster", clusterName, "job_id", jobID, "user", username, "error", err)
		writeLegacyRecord(c, pluginUpstreamUnavailable, "Scheduler temporarily unavailable, please retry", nil)
		return
	case errors.Is(err, jobs.ErrNoSchedulerTags):
		// 没有可查询的 tag 属于配置/路由问题，不是“作业不存在”，也不承诺可重试。
		slog.Warn("job existence check has no scheduler tags",
			"cluster", clusterName, "job_id", jobID, "user", username, "error", err)
		writeLegacyRecord(c, pluginInternalError, "Failed to get user job", nil)
		return
	case errors.Is(err, jobs.ErrInvalidJobEvidence):
		slog.Warn("job existence check rejected invalid scheduler evidence",
			"cluster", clusterName, "job_id", jobID, "user", username, "error", err)
		writeLegacyRecord(c, pluginInternalError, "Failed to verify job, please retry", nil)
		return
	case err != nil:
		slog.Error("job existence check failed",
			"cluster", clusterName, "job_id", jobID, "user", username, "error", err)
		writeLegacyRecord(c, pluginInternalError, "Failed to get user job", nil)
		return
	}
	if scope.Historical() {
		data := gin.H{"jobId": jobID, "owner": username, "cluster_name": scope.ClusterName()}
		record, findErr := h.service.FindRecord(c.Request.Context(), username, jobID, scope.ClusterName(), nil)
		if findErr != nil {
			writeLegacyRecord(c, pluginInternalError, "Failed to get user job: "+findErr.Error(), nil)
			return
		}
		if record != nil {
			data["startTime"] = record["startTime"]
			data["nodeIp"] = record["nodeIp"]
		}
		writeLegacyRecord(c, pluginStopButRecord, fmt.Sprintf("User %s's job %s stop but has a record.", username, jobID), data)
		return
	}
	writeLegacyRecord(c, pluginSuccess, "job exist", scope.Jobs())
}

// recordForMutation 记录 ID 只作定位，写操作仅限当前会话属主。
func (h *recordHandler) recordForMutation(c *gin.Context) (*store.Record, bool) {
	username, _, ok := h.currentUsername(c)
	if !ok {
		return nil, false
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		abortDetail(c, http.StatusBadRequest, "invalid record id")
		return nil, false
	}
	record, err := h.deps.Store.GetRecordByID(c.Request.Context(), id)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	if record == nil || record.Owner != username {
		abortDetail(c, http.StatusNotFound, "record not found")
		return nil, false
	}
	return record, true
}

func (h *recordHandler) updateRecordNote(c *gin.Context) {
	if !requireSessionCSRF(c, h.authDeps) {
		return
	}
	record, ok := h.recordForMutation(c)
	if !ok {
		return
	}
	var body struct {
		Note *string `json:"note"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Note == nil {
		abortDetail(c, http.StatusBadRequest, "invalid note")
		return
	}
	if len([]rune(*body.Note)) > 500 {
		abortDetail(c, http.StatusBadRequest, "note too long")
		return
	}
	if _, err := h.deps.Store.UpdateRecordNote(c.Request.Context(), record.ID, record.Owner, *body.Note); err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	writeLegacyRecord(c, pluginSuccess, "Success!", gin.H{"note": *body.Note})
}

func (h *recordHandler) updateRecordArchive(c *gin.Context) {
	if !requireSessionCSRF(c, h.authDeps) {
		return
	}
	record, ok := h.recordForMutation(c)
	if !ok {
		return
	}
	var body struct {
		Archived *bool `json:"archived"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Archived == nil {
		abortDetail(c, http.StatusBadRequest, "invalid archive status")
		return
	}
	if _, err := h.deps.Store.UpdateRecordArchive(c.Request.Context(), record.ID, record.Owner, *body.Archived); err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	writeLegacyRecord(c, pluginSuccess, "Success!", gin.H{"archived": *body.Archived})
}

// writeLegacyRecord 写旧 {status,msg,data} 形态响应（HTTP 恒 200，业务码在 body）。
func writeLegacyRecord(c *gin.Context, status, msg string, data any) {
	c.JSON(http.StatusOK, gin.H{"status": status, "msg": msg, "data": data})
}

// queryStringPtr 区分「参数缺省」与「参数为空串」：缺省返回 nil（不过滤），
// 显式传空串返回指向空串的指针（对照 FastAPI Query(None) 的 is not None 语义）。
func queryStringPtr(c *gin.Context, key string) *string {
	if value, ok := c.GetQuery(key); ok {
		return &value
	}
	return nil
}

// joinOrNil 非空列表用逗号拼接；空列表返回 nil（对照 user_groups_str 及不过滤语义）。
func joinOrNil(groups []string) *string {
	if len(groups) == 0 {
		return nil
	}
	joined := strings.Join(groups, ",")
	return &joined
}
