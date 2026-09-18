// jobs.go 前端面基础查询路由（Phase 3 Task 2）。
//
// 7 条路由（调用方挂到 /api/v2 组，路径自带 /joblens）：
//
//	GET /joblens/query_job       作业列表（筛选/排序/分页/统计 + 缓存）
//	GET /joblens/query_clusters  逻辑集群列表
//	GET /joblens/user_groups     用户组（session/远端/linux 三来源）
//	GET /joblens/query_services  服务注册中心转发
//	GET /joblens/health          健康检查
//	GET /joblens/es_health       ES 连接状态
//	GET /joblens/ready           就绪探针
//
// 移植权威：legacy/backend/api/joblens.py L44–248（query_job/query_clusters/
// user_groups/query_services）与 L582–620（health/es_health/ready），
// docs/contracts/http-api.md §1.1/§2。
//
// envelope 形态（逐端点核对 joblens.py 对 ok/err 的使用）：
//   - query_clusters / health / es_health / ready 用 T1 新信封（ok → {data,meta}；
//     err → {error:{code,message}}），对应 Python 的 ok()/err()；
//   - query_job / user_groups / query_services 仍为旧 {status,msg,data} 形态
//     （契约 §2 冻结的"旧形态与新形态混用"事实），不使用 T1 helper。
//
// 路径合并：集群解析/多 schedd/tag 并行/缓存全部在 internal/viz/jobs 进程内完成，
// 不再经 viz→TAP HTTP。health/es_health 复用 TAP 数据面同一套健康语义（见下）。
package vizapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
	"github.com/joblens/tap/internal/viz/usergroups"
)

// JobDeps 前端面基础查询路由依赖（T11 装配用）。
type JobDeps struct {
	Config  *config.Config
	Store   *store.Store
	Auth    *auth.Store
	Cluster *cluster.Manager

	// Query / ESManager 供 job_monitor_data 的进程内三路径编排使用（T4）；
	// 缺失时对应路由仍注册，但请求会得到 500（对齐"依赖未装配"）。
	Query     *service.QueryService
	ESManager *repository.ClientManager
}

// monitorService 是 job_monitor_data 依赖的服务接缝（生产为 *monitor.Service，
// 测试可注入 fake 以隔离 ES 与作业可见性）。
type monitorService interface {
	GetMonitorData(ctx context.Context, rc *jobs.ResolvedCluster, p monitor.Params) monitor.Result
}

// checkService 是 job_is_monitoring / job_opt 预检依赖的聚合版检查接缝（T5）。
// 与 monitorService 分离，避免破坏 T4 既有 fake（只实现 GetMonitorData）。
type checkService interface {
	CheckJob(ctx context.Context, rc *jobs.ResolvedCluster, p monitor.CheckParams) monitor.CheckResult
}

// collectService 是 job_opt 依赖的进程内采集触发组合接缝（T5）。
type collectService interface {
	TriggerCollect(ctx context.Context, rc *jobs.ResolvedCluster, p monitor.CollectParams) monitor.CollectResult
}

// jobHandler 持有路由共享依赖：查询服务、认证解析、ES 健康探针与 HTTP 客户端。
type jobHandler struct {
	deps     JobDeps
	service  *jobs.Service
	authDeps AuthDeps

	// esProbe 是 es_health 的 ES 探测接缝（生产默认探测全部启用集群）。
	esProbe func(ctx context.Context) (map[string]any, error)
	// httpClient 用于 query_services 的 registry 查询。
	httpClient *http.Client
	// now 是 health 时间戳接缝（测试注入）。
	now func() time.Time

	// monitor 是 job_monitor_data 的服务接缝（T4）。
	monitor monitorService
	// checker 是 job_is_monitoring / job_opt 预检接缝（T5，生产为 *monitor.Service）。
	checker checkService
	// collector 是 job_opt 采集触发组合接缝（T5，生产为 *monitor.Service）。
	collector collectService
	// jobVisible 是作业可见性接缝（生产默认 jobs.Service.JobVisibleToUser）。
	jobVisible func(ctx context.Context, clusterName, username, jobID string, groups []string, groupsStr *string) (bool, error)
}

// RegisterJobRoutes 注册前端面基础查询路由（调用方挂到 /api/v2 组）。
func RegisterJobRoutes(rg *gin.RouterGroup, deps JobDeps) {
	h := newJobHandler(deps)
	h.register(rg)
}

// newJobHandler 构造 handler：进程内 jobs.Service + ES 探针 + registry 客户端。
func newJobHandler(deps JobDeps) *jobHandler {
	h := &jobHandler{
		deps:       deps,
		service:    jobs.NewService(deps.Config, deps.Cluster, deps.Store),
		authDeps:   AuthDeps{Config: deps.Config, Store: deps.Store, Auth: deps.Auth},
		esProbe:    newESProbe(deps.Cluster),
		httpClient: &http.Client{Timeout: 10 * time.Second},
		now:        time.Now,
	}
	monitorSvc := monitor.NewService(deps.Config, deps.Query, deps.ESManager)
	// job_opt 采集触发复用 TAP 数据面同一 CollectionService（进程内组合，去掉 HTTP 跳）；
	// 依赖缺失时保持未注入，路由仍注册，请求返回 J02/失败（对齐"依赖未装配"）。
	if deps.Config != nil && deps.Cluster != nil {
		collectionSvc := service.NewCollectionService(deps.Config, deps.Cluster)
		monitorSvc.SetCollectTrigger(func(ctx context.Context, clusterName, clusterTag, jobID, collector string) (*model.TriggerCollectionResponse, error) {
			return collectionSvc.TriggerCollection(ctx, clusterName, clusterTag, jobID, collector)
		})
	}
	h.monitor = monitorSvc
	h.checker = monitorSvc
	h.collector = monitorSvc
	h.jobVisible = h.service.JobVisibleToUser
	return h
}

func (h *jobHandler) register(rg *gin.RouterGroup) {
	rg.GET("/joblens/query_job", h.queryJob)
	rg.GET("/joblens/query_clusters", h.queryClusters)
	rg.GET("/joblens/user_groups", h.userGroups)
	rg.GET("/joblens/query_services", h.queryServices)
	rg.GET("/joblens/health", h.health)
	rg.GET("/joblens/es_health", h.esHealth)
	rg.GET("/joblens/ready", h.ready)
	rg.POST("/joblens/job_monitor_data", h.jobMonitorData)
	rg.POST("/joblens/job_is_monitoring", h.jobIsMonitoring)
	rg.POST("/joblens/job_opt", h.jobOpt)
}

// vizConfig 返回 VizConfig 指针（deps.Config 缺失时返回 nil，由调用方兜底）。
func (h *jobHandler) vizConfig() *config.VizConfig {
	if h.deps.Config == nil {
		return nil
	}
	return &h.deps.Config.Viz
}

// currentUsername 对齐 legacy get_username + get_is_admin：
// disabled/dev 回落 fallback user；external_ticket/legacy_compat 无会话抛 401
// {"detail":"No valid session"}（其余模式保留 legacy 的"空用户名继续"语义）。
func (h *jobHandler) currentUsername(c *gin.Context) (string, *store.SessionUser, bool) {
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

// queryJob 对齐 query_htc_job（joblens.py:72-156）：服务端筛选 + 排序 + 分页 + 统计。
func (h *jobHandler) queryJob(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	// FastAPI 必填 Query(...) → 缺失/非法返回 422；此处返回同状态码的 detail 形态。
	clusterName := c.Query("cluster_name")
	page, errPage := strconv.Atoi(c.Query("page"))
	limit, errLimit := strconv.Atoi(c.Query("limit"))
	if clusterName == "" || errPage != nil || errLimit != nil {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid query parameters")
		return
	}

	originalUsername := username
	target := c.Query("target_username")
	if isAdmin && target != "" {
		username = target
	}

	groups, err := usergroups.EffectiveUserGroups(
		h.vizConfig(),
		usergroups.SessionGroups(user),
		originalUsername,
		isAdmin,
		optionalString(target),
		usergroups.ParseGroupParam(c.Query("user_groups")),
	)
	if err != nil {
		writeLegacyJobError(c, "500", fmt.Sprintf("Get user %s jobs failed: %v.", username, err), "")
		return
	}

	result, queryErr := h.service.QueryJobs(c.Request.Context(), jobs.QueryParams{
		ClusterName: clusterName,
		Username:    username,
		Groups:      groups,
		Page:        page,
		Limit:       limit,
		SortBy:      defaultIfEmpty(c.Query("sort_by"), jobs.DefaultSortBy),
		SortOrder:   defaultIfEmpty(c.Query("sort_order"), jobs.DefaultSortOrder),
		Filters: jobs.Filters{
			Status:          optionalString(c.Query("status")),
			ServiceNode:     optionalString(c.Query("service_node")),
			JobID:           optionalString(c.Query("job_id")),
			WorkNode:        optionalString(c.Query("work_node")),
			SubmitTimeStart: optionalString(c.Query("submit_time_start")),
			SubmitTimeEnd:   optionalString(c.Query("submit_time_end")),
			StartTimeStart:  optionalString(c.Query("start_time_start")),
			StartTimeEnd:    optionalString(c.Query("start_time_end")),
		},
		ForceRefresh: parseBoolQuery(c.Query("force_refresh")),
	})
	if queryErr != nil {
		var notFound *jobs.ClusterNotFoundError
		if errors.As(queryErr, &notFound) {
			// 集群不存在/被隐藏/已禁用：404 软状态（前端静默空态，不弹错误）
			writeLegacyJobError(c, "404", queryErr.Error(), "")
			return
		}
		writeLegacyJobError(c, "500", fmt.Sprintf("Get user %s jobs failed: %v.", username, queryErr), "")
		return
	}

	writeLegacyJobSuccess(c, fmt.Sprintf("Query user %s jobs successfully.", username), result)
}

// queryClusters 对齐 query_clusters（joblens.py:162-182）：新信封 ok(list)。
func (h *jobHandler) queryClusters(c *gin.Context) {
	WriteOK(c, h.service.ListClusters(), nil)
}

// userGroups 对齐 get_user_groups（joblens.py:188-217）：旧 {status,msg,data} 形态，
// data.userGroups = [{group, cluster_name}]；admin + target_username 查远端组。
func (h *jobHandler) userGroups(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin
	clusterName := c.Query("cluster_name")
	target := c.Query("target_username")

	queryUser := username
	var (
		groups   []string
		groupErr error
	)
	if isAdmin && target != "" {
		queryUser = target
		groups, groupErr = usergroups.RemoteUserGroups(h.vizConfig(), queryUser)
	} else {
		groups = usergroups.SessionGroups(user)
	}
	if groupErr != nil {
		// 对齐 joblens.py:213-217：失败 data 为裸 []（非 {userGroups: []}）。
		writeLegacyUserGroupsError(c, "500", fmt.Sprintf("Server error: %v", groupErr))
		return
	}
	writeLegacyUserGroups(c, "200", fmt.Sprintf("Get user groups for %s successfully.", queryUser),
		usergroups.GroupsResponse(groups, clusterName))
}

// queryServices 对齐 query_joblens_services（joblens.py:223-243）：转发 registry
// services 查询，旧 {status,msg,data} 形态。
func (h *jobHandler) queryServices(c *gin.Context) {
	if _, _, ok := h.currentUsername(c); !ok {
		return
	}
	serviceURL := ""
	if viz := h.vizConfig(); viz != nil {
		serviceURL = viz.RegistryServicesURL
		if serviceURL == "" {
			serviceURL = viz.RegistryHost + ":" + viz.RegistryPort + "/services"
		}
	}
	resp, err := h.httpClient.Get(serviceURL)
	if err != nil {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	// 对齐 Python json.loads(req.content.decode())：数字保留原始形态（UseNumber）。
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	writeLegacyServices(c, "200", "success", data)
}

// health 对齐 check_health（joblens.py:582-592）：新信封 ok(TAP /health 的 data)。
// 路径合并后不再经 HTTP 转发，直接复用 TAP 数据面 /health 的 data 形态。
func (h *jobHandler) health(c *gin.Context) {
	WriteOK(c, map[string]any{
		"status": "healthy",
		"time":   h.now().UTC().Format(time.RFC3339),
	}, nil)
}

// esHealth 对齐 es_health（joblens.py:598-610）：探测 ES；成功 ok(data)，
// 失败 502 UPSTREAM_ERROR（对齐 TAP /ready code!=0 的分支）。
func (h *jobHandler) esHealth(c *gin.Context) {
	data, err := h.esProbe(c.Request.Context())
	if err != nil {
		WriteErr(c, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
		return
	}
	WriteOK(c, data, nil)
}

// ready 对齐 ready（joblens.py:616-619）：ok(null)。
func (h *jobHandler) ready(c *gin.Context) {
	WriteOK(c, nil, nil)
}

// jobMonitorData 对齐 get_job_monitor_data（joblens.py:461-522）：
// 会话 → 有效用户组（admin 越权边界）→ admin 代查 → start_time 必填 →
// 集群解析 → 作业可见性（403）→ 进程内三路径编排。HTTP 恒 200，形态为旧
// {status,msg,data}（FastAPI 直接返回 dict）。
func (h *jobHandler) jobMonitorData(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	var body map[string]any
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		writeLegacyMonitorError(c, err)
		return
	}
	jobIDValue, hasJob := body["jobId"]
	if !hasJob {
		writeLegacyMonitor(c, monitor.Result{Status: "500", Msg: "Failed to get job monitor data: 'jobId'", Data: nil})
		return
	}
	jobID := jsonScalarString(jobIDValue)
	targetUsername, _ := body["target_username"].(string)
	startTime, _ := body["start_time"].(string)
	clusterName, _ := body["cluster_name"].(string)

	var explicitGroups []string
	if rawGroups, has := body["user_groups"]; has && rawGroups != nil {
		explicitGroups = usergroups.StringList(rawGroups)
	}
	groups, err := usergroups.EffectiveUserGroups(
		h.vizConfig(),
		usergroups.SessionGroups(user),
		username,
		isAdmin,
		optionalString(targetUsername),
		explicitGroups,
	)
	if err != nil {
		writeLegacyMonitorError(c, err)
		return
	}
	groupsStr := joinOrNil(groups)

	// admin 代查：归属在用户组计算之后覆盖（对照 Python 顺序）。
	if isAdmin && targetUsername != "" {
		username = targetUsername
	}

	if startTime == "" {
		writeLegacyMonitor(c, monitor.Result{Status: "400", Msg: "start_time is required", Data: nil})
		return
	}

	rc, err := h.service.ResolveCluster(clusterName)
	if err != nil {
		writeLegacyMonitorError(c, err)
		return
	}
	visible, err := h.jobVisible(c.Request.Context(), clusterName, username, jobID, groups, groupsStr)
	if err != nil {
		writeLegacyMonitorError(c, err)
		return
	}
	if !visible {
		writeLegacyMonitor(c, monitor.Result{
			Status: "403",
			Msg:    fmt.Sprintf("User %s is not authorized to query job %s", username, jobID),
			Data:   nil,
		})
		return
	}

	result := h.monitor.GetMonitorData(c.Request.Context(), rc, monitor.Params{
		JobID:          jobID,
		ClusterName:    clusterName,
		StartTime:      startTime,
		EndTime:        stringOrEmpty(body["end_time"]),
		Sections:       stringSlice(body["sections"]),
		Interval:       stringOrEmpty(body["interval"]),
		Since:          stringOrEmpty(body["since"]),
		Cursor:         stringOrEmpty(body["cursor"]),
		CursorProvided: cursorProvided(body),
		Limit:          body["limit"],
		Groups:         groups,
	})
	writeLegacyMonitor(c, result)
}

// writeLegacyMonitor 写 job_monitor_data 的旧 {status,msg,data} 形态（HTTP 恒 200）。
func writeLegacyMonitor(c *gin.Context, result monitor.Result) {
	c.JSON(http.StatusOK, gin.H{"status": result.Status, "msg": result.Msg, "data": result.Data})
}

// writeLegacyMonitorError 对齐 Python 的异常分支文案。
func writeLegacyMonitorError(c *gin.Context, err error) {
	writeLegacyMonitor(c, monitor.Result{
		Status: "500",
		Msg:    "Failed to get job monitor data: " + err.Error(),
		Data:   nil,
	})
}

// jobIsMonitoring 对齐 job_is_monitoring（joblens.py:528-576）：
// 会话 → 聚合版进程内 CheckJob → 恒 HTTP 200 的旧 {status,msg,data} 形态；
// code!=0 时 is_monitoring=false / time_diff=null（前端静默），异常返回 500。
func (h *jobHandler) jobIsMonitoring(c *gin.Context) {
	if _, _, ok := h.currentUsername(c); !ok {
		return
	}

	var body map[string]any
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		writeLegacyCheckMonitoringError(c, err)
		return
	}
	jobIDValue, hasJob := body["jobId"]
	if !hasJob {
		writeLegacyCheckMonitoringError(c, errors.New("'jobId'"))
		return
	}
	jobID := jsonScalarString(jobIDValue)
	clusterName, _ := body["cluster_name"].(string)

	rc, err := h.service.ResolveCluster(clusterName)
	if err != nil {
		writeLegacyCheckMonitoringError(c, err)
		return
	}

	result := h.checker.CheckJob(c.Request.Context(), rc, monitor.CheckParams{
		JobID:  jobID,
		Groups: stringListOrNil(body["user_groups"]),
	})
	if result.Code != 0 {
		writeLegacyMonitor(c, monitor.Result{
			Status: "200",
			Msg:    "get job monitor",
			Data:   gin.H{"is_monitoring": false, "time_diff": nil},
		})
		return
	}
	writeLegacyMonitor(c, monitor.Result{
		Status: "200",
		Msg:    "get job monitor",
		Data: gin.H{
			"is_monitoring": result.Data.Exists,
			"time_diff":     checkDurationOrNil(result.Data),
		},
	})
}

// jobOpt 对齐 joblens_job_opt（joblens.py:249-277）：无认证依赖（公开路由），
// 进程内「聚合预检 + 串行 tag 触发」组合，恒 HTTP 200 的旧 {status,msg,data} 形态；
// 任意异常返回 500 Err:<e>（data=null）。
func (h *jobHandler) jobOpt(c *gin.Context) {
	var body map[string]any
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	clusterNameValue, hasCluster := body["cluster_name"]
	if !hasCluster {
		writeLegacyServices(c, "500", "Err:'cluster_name'", nil)
		return
	}
	jobIDValue, hasJob := body["jobId"]
	if !hasJob {
		writeLegacyServices(c, "500", "Err:'jobId'", nil)
		return
	}
	clusterName := jsonScalarString(clusterNameValue)

	rc, err := h.service.ResolveCluster(clusterName)
	if err != nil {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	result := h.collector.TriggerCollect(c.Request.Context(), rc, monitor.CollectParams{
		ClusterName: clusterName,
		JobID:       jsonScalarString(jobIDValue),
		RawJobID:    jobIDValue,
		Groups:      stringListOrNil(body["user_groups"]),
	})
	writeLegacyServices(c, result.Status, result.Msg, result.Data)
}

// writeLegacyCheckMonitoringError 写 job_is_monitoring 的异常分支（对齐
// Python f"Failed to check job is monitoring: {e}"）。
func writeLegacyCheckMonitoringError(c *gin.Context, err error) {
	writeLegacyMonitor(c, monitor.Result{
		Status: "500",
		Msg:    "Failed to check job is monitoring: " + err.Error(),
		Data:   nil,
	})
}

// checkDurationOrNil 返回 duration_sec；Time 缺失时对齐 Python 的 None。
func checkDurationOrNil(data *monitor.CheckData) any {
	if data == nil || data.Time == nil {
		return nil
	}
	return data.Time.DurationSec
}

// stringListOrNil 提取 JSON 字符串数组；缺失/null/含非字符串项时返回 nil。
func stringListOrNil(value any) []string {
	if value == nil {
		return nil
	}
	return stringSlice(value)
}

// jsonScalarString 复刻 Python str() 对 JSON 标量的常见形态（整值 float 保留 ".0"）。
func jsonScalarString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "True"
		}
		return "False"
	case float64:
		if !math.IsInf(v, 0) && !math.IsNaN(v) && v == math.Trunc(v) {
			return strconv.FormatFloat(v, 'f', 1, 64)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

// stringOrEmpty 键缺失/非字符串时返回空串（对齐 Python 的 falsy 回落）。
func stringOrEmpty(value any) string {
	text, _ := value.(string)
	return text
}

// cursorProvided 对齐 Python `cursor is not None`：键存在且值非 null 即为真
// （显式空串也算提供，用于开启分页封装）。
func cursorProvided(body map[string]any) bool {
	value, ok := body["cursor"]
	return ok && value != nil
}

// stringSlice 提取 JSON 字符串数组；非数组/含非字符串项时返回 nil。
func stringSlice(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil
		}
		out = append(out, text)
	}
	return out
}

// newESProbe 构造 es_health 的默认 ES 探测：遍历全部启用集群，惰性取 ES 客户端
// 并 Ping；任一不健康返回错误（对齐 TAP /ready 的 allHealthy 判定）。
// 复用 repository.ClientManager（惰性创建 + 缓存），不新增独立连接池。
func newESProbe(clusterMgr *cluster.Manager) func(ctx context.Context) (map[string]any, error) {
	if clusterMgr == nil {
		return func(context.Context) (map[string]any, error) {
			return map[string]any{"clusters": map[string]any{}}, nil
		}
	}
	esMgr := repository.NewClientManager(clusterMgr)
	return func(ctx context.Context) (map[string]any, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		clusters := map[string]any{}
		healthy := true
		for _, meta := range clusterMgr.GetAll() {
			if meta == nil {
				continue
			}
			client, _, err := esMgr.GetClientForCluster(meta.Name)
			if err != nil {
				clusters[meta.Name] = "unhealthy: " + err.Error()
				healthy = false
				continue
			}
			if err := client.Ping(ctx); err != nil {
				clusters[meta.Name] = "unhealthy: " + err.Error()
				healthy = false
				continue
			}
			clusters[meta.Name] = "healthy"
		}
		if !healthy {
			return nil, errors.New("some clusters are unavailable")
		}
		return map[string]any{"clusters": clusters}, nil
	}
}

// --- 旧 {status,msg,data} 形态写出 helper（契约 §2；非 T1 信封）---

// writeLegacyJobSuccess 写 query_job 成功响应。
func writeLegacyJobSuccess(c *gin.Context, msg string, data any) {
	c.JSON(http.StatusOK, gin.H{"status": "200", "msg": msg, "data": data})
}

// writeLegacyJobError 写 query_job 软状态响应（404/500，data 为 ""）。
func writeLegacyJobError(c *gin.Context, status, msg, data string) {
	c.JSON(http.StatusOK, gin.H{"status": status, "msg": msg, "data": data})
}

// writeLegacyUserGroups 写 user_groups 成功响应：data.userGroups = [{group, cluster_name}]。
func writeLegacyUserGroups(c *gin.Context, status, msg string, groups []usergroups.GroupInfo) {
	c.JSON(http.StatusOK, gin.H{"status": status, "msg": msg, "data": gin.H{"userGroups": groups}})
}

// writeLegacyUserGroupsError 写 user_groups 失败响应：data 为裸空列表（契约冻结形态）。
func writeLegacyUserGroupsError(c *gin.Context, status, msg string) {
	c.JSON(http.StatusOK, gin.H{"status": status, "msg": msg, "data": []any{}})
}

// writeLegacyServices 写 query_services 响应（旧 {status,msg,data}）。
func writeLegacyServices(c *gin.Context, status, msg string, data any) {
	c.JSON(http.StatusOK, gin.H{"status": status, "msg": msg, "data": data})
}

// --- 查询参数 helper ---

// optionalString 把空串归一为 nil（对齐 Python Query(None) 与 falsy 判断）。
func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// defaultIfEmpty 空串回退默认值。
func defaultIfEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// parseBoolQuery 对齐 FastAPI bool query 解析：true/1/yes/on（大小写不敏感）为真，
// 其余（含非法值）为假。
func parseBoolQuery(value string) bool {
	parsed, err := strconv.ParseBool(strings.TrimSpace(value))
	if err != nil {
		return false
	}
	return parsed
}
