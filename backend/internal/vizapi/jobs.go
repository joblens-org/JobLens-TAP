// jobs.go 前端面基础查询路由（Phase 3 Task 2）。
//
// 10 条路由（调用方挂到 /api/v2 组，路径自带 /joblens）：
//
//	GET /joblens/query_job         作业列表（筛选/排序/分页/统计 + 缓存）
//	GET /joblens/cluster_overview  授权范围快照统计与分布（方案 v4.1 Task 3，新信封）
//	GET /joblens/running_jobs_live RUNNING 作业实时样本 + 基础字段内联（方案 v4.1
//	                               Task 4，新信封）
//	GET /joblens/query_clusters    逻辑集群列表
//	GET /joblens/user_groups       用户组（session/远端/linux 三来源）
//	GET /joblens/query_services    服务注册中心转发
//
// 移植权威：legacy/backend/api/joblens.py L44–248（query_job/query_clusters/
// user_groups/query_services），docs/contracts/http-api.md §1.1/§2。
// health 已收敛为全局统一端点（见 cmd/joblens 的 /health 双入口注册）。
//
// envelope 形态（逐端点核对 joblens.py 对 ok/err 的使用）：
//   - query_clusters 用 T1 新信封（ok → {data,meta}；err → {error:{code,message}}）；
//   - query_job / user_groups / query_services 仍为旧 {status,msg,data} 形态
//     （契约 §2 冻结的"旧形态与新形态混用"事实），不使用 T1 helper。
//
// 路径合并：集群解析/多 schedd/tag 并行/缓存全部在 internal/viz/jobs 进程内完成，
// 不再经 viz→TAP HTTP。
package vizapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
	"github.com/joblens/tap/internal/viz/usergroups"
)

// JobDeps 前端面基础查询路由依赖（T11 装配用）。
type JobDeps struct {
	Jobs    *jobs.Service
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

// liveService 是 running_jobs_live 的接缝（生产 *monitor.Service 方法值，测试注入
// fake）。与 monitorService/checkService 分离，避免破坏既有 fake（接口隔离）。
type liveService interface {
	LatestByJobs(ctx context.Context, rc *jobs.ResolvedCluster, refs []monitor.JobRef) ([]monitor.JobLive, error)
	// PeakByJobs 是内存峰值增强字段（2026-11 R2b）：失败由调用方降级，不参与
	// 端点成败判定。
	PeakByJobs(ctx context.Context, rc *jobs.ResolvedCluster, refs []monitor.PeakRef) ([]monitor.JobPeak, error)
}

// timeseriesService 是 cluster_timeseries 的接缝（生产 *monitor.Service 方法值，
// 测试注入 fake）。与 liveService 分离（接口隔离），避免破坏既有 fake。
type timeseriesService interface {
	ClusterTimeseries(ctx context.Context, rc *jobs.ResolvedCluster, p monitor.TSParams) (*monitor.TSResult, error)
}

// jobHandler 持有路由共享依赖：查询服务、认证解析、ES 健康探针与 HTTP 客户端。
type jobHandler struct {
	deps     JobDeps
	service  *jobs.Service
	authDeps AuthDeps

	// httpClient 用于 query_services 的 registry 查询。
	httpClient *http.Client
	// servicesCache 是 query_services 转发的进程缓存（TTL + 失败回退，见 services_cache.go）。
	servicesCache *servicesCache

	// monitor 是 job_monitor_data 的服务接缝（T4）。
	monitor monitorService
	// checker 是 job_is_monitoring / job_opt 预检接缝（T5，生产为 *monitor.Service）。
	checker checkService
	// collector 是 job_opt 采集触发组合接缝（T5，生产为 *monitor.Service）。
	collector collectService
	// live 是 running_jobs_live 的实时样本接缝（Task 4，生产为 *monitor.Service）。
	live liveService
	// ts 是 cluster_timeseries 的聚合时序接缝（Task 5，生产为 *monitor.Service）。
	ts timeseriesService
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
		deps:          deps,
		service:       jobs.NewService(deps.Config, deps.Cluster, deps.Store),
		authDeps:      AuthDeps{Config: deps.Config, Store: deps.Store, Auth: deps.Auth},
		httpClient:    &http.Client{Timeout: 10 * time.Second},
		servicesCache: newServicesCache(0),
	}
	if deps.Jobs != nil {
		h.service = deps.Jobs
	}
	monitorSvc := monitor.NewService(deps.Config, deps.Query, deps.ESManager)
	// job_opt 采集触发复用 TAP 数据面同一 CollectionService（进程内组合，去掉 HTTP 跳）；
	// 依赖缺失时保持未注入，路由仍注册，请求返回 J02/失败（对齐"依赖未装配"）。
	if deps.Config != nil && deps.Cluster != nil {
		collectionSvc := service.NewCollectionService(deps.Config, deps.Cluster)
		monitorSvc.SetCollectTrigger(func(ctx context.Context, clusterName, clusterTag, jobID, collector string) (*model.TriggerCollectionResponse, error) {
			return collectionSvc.TriggerCollection(ctx, clusterName, clusterTag, jobID, collector)
		})
		monitorSvc.SetDirectCollectTrigger(collectionSvc.TriggerDirectCollection)
	}
	h.monitor = monitorSvc
	h.checker = monitorSvc
	h.collector = monitorSvc
	h.live = monitorSvc
	h.ts = monitorSvc
	h.jobVisible = h.service.JobVisibleToUser
	return h
}

func (h *jobHandler) register(rg *gin.RouterGroup) {
	rg.GET("/joblens/query_job", h.queryJob)
	rg.GET("/joblens/cluster_overview", h.clusterOverview)
	rg.GET("/joblens/running_jobs_live", h.runningJobsLive)
	rg.GET("/joblens/cluster_timeseries", h.clusterTimeseries)
	rg.GET("/joblens/query_clusters", h.queryClusters)
	rg.GET("/joblens/user_groups", h.userGroups)
	rg.GET("/joblens/query_services", h.queryServices)
	rg.POST("/joblens/job_monitor_data", h.jobMonitorData)
	rg.POST("/joblens/job_is_monitoring", h.jobIsMonitoring)
	rg.POST("/joblens/jobs_are_monitoring", h.jobsAreMonitoring)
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

// clusterOverview 对齐方案 v4.1 Task 3：授权范围（AllJobs 三范围语义）内的快照
// 统计与分布，成功响应用 T1 新信封 WriteOK（分组实现位置依据见 viz/jobs/overview.go
// 头注释）。授权链逐行对齐 queryJob：currentUsername → EffectiveUserGroups
// （explicitGroups 恒 nil，非 admin 无法借参数跨组）→ admin 代查覆盖 username。
//
// 错误分支码（Task 3 指定 404/502，错误体沿用 admin/coverage/availability 等新端点
// 的 {"detail":...} 形态）：集群不存在 404（与 queryJob 的 ClusterNotFoundError 分支
// 同码，此处为新信封端点故用真实 HTTP 状态码而非旧软状态）；其余查询失败按上游
// 故障 502（调度器/池配置/管理 API 故障非本服务内部错误）；用户组解析失败 500
// （与 queryJob 同分支同文案）。
func (h *jobHandler) clusterOverview(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	// FastAPI Query(...) 必填：缺失 → 422（请求校验体，先于业务分支，同 userGroups）。
	clusterName := c.Query("cluster_name")
	if clusterName == "" {
		abortValidationMissing(c, "cluster_name")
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
		nil,
	)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, fmt.Sprintf("Get user %s jobs failed: %v.", username, err))
		return
	}

	// ForceRefresh 不透传：AllJobs 契约恒以 false 取数（强制刷新语义仅 QueryJobs 保留）。
	overview, overviewErr := h.service.Overview(c.Request.Context(), jobs.AllJobsParams{
		ClusterName:    clusterName,
		Username:       username,
		Groups:         groups,
		IsAdmin:        isAdmin,
		TargetUsername: target,
	})
	if overviewErr != nil {
		var notFound *jobs.ClusterNotFoundError
		if errors.As(overviewErr, &notFound) {
			abortDetail(c, http.StatusNotFound, overviewErr.Error())
			return
		}
		abortDetail(c, http.StatusBadGateway, overviewErr.Error())
		return
	}
	WriteOK(c, overview, nil)
}

// runningJobsLiveLimit 是 running_jobs_live 单次下发的授权配对上限（方案 v4.1）：
// 超限按 jobStartTime 降序截断保留最新。
const runningJobsLiveLimit = 500

// runningJobsLiveRow 是 running_jobs_live 的响应行：调度器基础字段 + 实时样本
// 字段（复合键 [cluster_tag, job_id] join；无样本作业 live 字段零值、采样时间为空）。
// Groups 为 scheduler_groups 原值快照（Spec 新契约）：仅有真实调度器来源的行
// 携带该对象（指针 + omitempty），legacy 行键缺席；旧 group 字段语义不变。
//
// MemRequestMB / MemPeakMB（2026-11 R2）：申请内存来自调度器行 mem_request_mb
// （Condor RequestMemory，MiB；Slurm 归一规则未定暂缺），峰值 = max(自作业开始
// 的 ES mem_rss_kb 最大值, 当前最新样本)——与最新样本取 max 保证峰值单调不减。
// 两者 0（未上报/无样本）时 omitempty 缺席，与"未采样"语义分开。
type runningJobsLiveRow struct {
	JobID        string                      `json:"job_id"`
	ClusterTag   string                      `json:"cluster_tag"`
	Owner        string                      `json:"owner"`
	JobType      string                      `json:"job_type"`
	Group        string                      `json:"group"`
	Groups       *scheduler.JobGroupMetadata `json:"scheduler_groups,omitempty"`
	Host         string                      `json:"host"`
	JobStartTime string                      `json:"job_start_time"`

	CPUPercent    float64 `json:"cpu_percent"`
	MemMB         float64 `json:"mem_mb"`
	Connections   int     `json:"connections"`
	PID           string  `json:"pid"`
	CPUSampleTime string  `json:"cpu_sample_time"`
	NetSampleTime string  `json:"net_sample_time"`

	MemRequestMB float64 `json:"mem_request_mb,omitempty"`
	MemPeakMB    float64 `json:"mem_peak_mb,omitempty"`
}

// runningJobsLiveResult 是 running_jobs_live 的响应数据；Jobs 恒非 nil（空序列化
// 为 []，对齐 OverviewResult 的空态约定）。
type runningJobsLiveResult struct {
	Jobs []runningJobsLiveRow `json:"jobs"`
}

// runningJobsLive 对齐方案 v4.1 Task 4：RUNNING 作业的实时样本与调度器基础字段
// 内联返回。授权链逐行对齐 clusterOverview：currentUsername → EffectiveUserGroups
// （explicitGroups 恒 nil，非 admin 无法借参数跨组）→ admin 代查覆盖 username →
// AllJobs 三范围取数。refs 由 AllJobs 行的 (_cluster_tag, jobId) 复合构造（服务端
// 授权配对，禁止拆成独立条件）；join 一律复合键 tag+"\x00"+jobid，与前端 map 键
// 一致。错误码沿用 Task 3 冻结约定：集群不存在 404 / 用户组解析失败 500 / 上游
// 故障（调度器或 ES）502，错误体 {"detail":...}。
func (h *jobHandler) runningJobsLive(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	// FastAPI Query(...) 必填：缺失 → 422（请求校验体，先于业务分支，同 clusterOverview）。
	clusterName := c.Query("cluster_name")
	if clusterName == "" {
		abortValidationMissing(c, "cluster_name")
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
		nil,
	)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, fmt.Sprintf("Get user %s jobs failed: %v.", username, err))
		return
	}

	rows, _, allErr := h.service.AllJobs(c.Request.Context(), jobs.AllJobsParams{
		ClusterName:    clusterName,
		Username:       username,
		Groups:         groups,
		IsAdmin:        isAdmin,
		TargetUsername: target,
	})
	if allErr != nil {
		var notFound *jobs.ClusterNotFoundError
		if errors.As(allErr, &notFound) {
			abortDetail(c, http.StatusNotFound, allErr.Error())
			return
		}
		abortDetail(c, http.StatusBadGateway, allErr.Error())
		return
	}

	// rc：AllJobs 内部已完成集群解析但不回传，此处按 jobMonitorData 的 ResolveCluster
	// 用法补一次（Manager 查找有缓存，代价可忽略）；错误分支与 AllJobs 同码。
	rc, resolveErr := h.service.ResolveCluster(clusterName)
	if resolveErr != nil {
		var notFound *jobs.ClusterNotFoundError
		if errors.As(resolveErr, &notFound) {
			abortDetail(c, http.StatusNotFound, resolveErr.Error())
			return
		}
		abortDetail(c, http.StatusBadGateway, resolveErr.Error())
		return
	}

	kept := selectRunningJobsLiveRows(rows)
	liveRows, liveErr := h.live.LatestByJobs(c.Request.Context(), rc, authorizedJobRefs(kept))
	if liveErr != nil {
		abortDetail(c, http.StatusBadGateway, liveErr.Error())
		return
	}
	// 峰值是增强字段（R2b）：失败降级为缺席 + warn 日志，不让整个 live 端点 502
	// （最新样本仍完整可用；峰值为慢变量，下一轮轮询自然恢复）。
	peaks, peakErr := h.live.PeakByJobs(c.Request.Context(), rc, livePeakRefs(kept))
	peakAvailable := peakErr == nil
	if !peakAvailable {
		slog.Warn("running_jobs_live peak query degraded", "cluster", clusterName, "error", peakErr)
		peaks = nil
	}
	WriteOK(c, runningJobsLiveResult{Jobs: runningJobsLiveRows(kept, liveRows, peaks, peakAvailable)}, nil)
}

// selectRunningJobsLiveRows 过滤 RUNNING 行（键 jobStatus，对齐 BuildOverview 的
// RUNNING 口径）；超过 runningJobsLiveLimit 时按 jobStartTime 降序稳定排序截断
// （保留最新；空开始时间视为最旧、截断时先淘汰），jobStartTime 同序（例如缺
// 开始时间的行，admin 路径自 B3 起携带调度器真实开始时间）时按 jobSubmitTime
// 降序次级比较，两键皆空时保持 AllJobs 行序。未超限时保持 AllJobs 行序。
func selectRunningJobsLiveRows(rows []map[string]any) []map[string]any {
	running := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if jobRowString(row, "jobStatus") == "RUNNING" {
			running = append(running, row)
		}
	}
	if len(running) <= runningJobsLiveLimit {
		return running
	}
	sort.SliceStable(running, func(i, j int) bool {
		startI, startJ := jobRowString(running[i], "jobStartTime"), jobRowString(running[j], "jobStartTime")
		if startI != startJ {
			return startI > startJ
		}
		// 主键全等时稳定排序会退化为行序（如一批缺开始时间的行按 (Tag,JobID)
		// 升序排列），截断将与「保留最新」脱钩；退到 jobSubmitTime 降序次级键，
		// 两键皆空时比较器恒 false、保持行序。
		return jobRowString(running[i], "jobSubmitTime") > jobRowString(running[j], "jobSubmitTime")
	})
	return running[:runningJobsLiveLimit]
}

// authorizedJobRefs 从调度器作业行构造服务端授权配对 refs（复合键 (tag, jobid)
// 去重，顺序与行序一致）。running_jobs_live 与 cluster_timeseries 共用：tag 或
// jobid 为空的行属上游缺陷——不进 refs（配对不完整无法安全下发 ES 查询），
// live 行仍保留在响应中（live 字段零值）——数据面不静默丢作业，也不因单行缺陷
// 失败整个端点。
func authorizedJobRefs(rows []map[string]any) []monitor.JobRef {
	refs := make([]monitor.JobRef, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		tag := jobRowString(row, "_cluster_tag")
		jobID := jobRowString(row, "jobId")
		if tag == "" || jobID == "" {
			continue
		}
		key := tag + "\x00" + jobID
		if seen[key] {
			continue
		}
		seen[key] = true
		refs = append(refs, monitor.JobRef{JobID: jobID, Tag: tag})
	}
	return refs
}

// livePeakRefs 从调度器作业行构造峰值查询单元（复合键去重、顺序与行序一致）：
// Since 取行内 jobStartTime（用户路径上海裸格式 / admin 路径 RFC3339，PeakByJobs
// 自行归一）。无开始时间的行不进峰值查询（无法安全设下界，不做无界扫描）。
func livePeakRefs(rows []map[string]any) []monitor.PeakRef {
	refs := make([]monitor.PeakRef, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		tag := jobRowString(row, "_cluster_tag")
		jobID := jobRowString(row, "jobId")
		startTime := jobRowString(row, "jobStartTime")
		if tag == "" || jobID == "" || startTime == "" {
			continue
		}
		key := tag + "\x00" + jobID
		if seen[key] {
			continue
		}
		seen[key] = true
		refs = append(refs, monitor.PeakRef{JobID: jobID, Tag: tag, Since: startTime})
	}
	return refs
}

// runningJobsLiveRows 把截断后的 RUNNING 行与实时样本按复合键 join 成响应行：
// 基础字段取自调度器行，live 字段查 liveByKey（无样本时零值、两采样时间为空）。
// 峰值按 peakByKey join 后与当前最新样本取 max（缓存轮次之间的新高点由最新
// 样本兜住，峰值单调不减）；peakAvailable=false（峰值查询失败降级）时整列
// 缺席——不用最新样本冒充峰值。峰值与最新样本皆 0 → omitempty 缺席。
func runningJobsLiveRows(rows []map[string]any, liveRows []monitor.JobLive, peaks []monitor.JobPeak, peakAvailable bool) []runningJobsLiveRow {
	liveByKey := make(map[string]monitor.JobLive, len(liveRows))
	for _, liveRow := range liveRows {
		liveByKey[liveRow.Tag+"\x00"+liveRow.JobID] = liveRow
	}
	peakByKey := make(map[string]float64, len(peaks))
	for _, peak := range peaks {
		peakByKey[peak.Tag+"\x00"+peak.JobID] = peak.MemMaxMB
	}
	out := make([]runningJobsLiveRow, 0, len(rows))
	for _, row := range rows {
		tag := jobRowString(row, "_cluster_tag")
		jobID := jobRowString(row, "jobId")
		live := liveByKey[tag+"\x00"+jobID]
		// scheduler_groups 原值快照：行无 metadata（legacy 构造/未知调度器）
		// 时键缺席，不从旧 group 字段补值。
		var groups *scheduler.JobGroupMetadata
		if meta := scheduler.GroupMetadataFromRow(row); meta.Scheduler != "" {
			groups = &meta
		}
		memPeak := 0.0
		if peakAvailable {
			memPeak = peakByKey[tag+"\x00"+jobID]
			if live.MemMB > memPeak {
				memPeak = live.MemMB
			}
		}
		out = append(out, runningJobsLiveRow{
			JobID:        jobID,
			ClusterTag:   tag,
			Owner:        jobRowString(row, "owner"),
			JobType:      runningJobsLiveJobType(row),
			Group:        jobRowString(row, "HepJob_RealGroup"),
			Groups:       groups,
			Host:         jobs.ShortHostnameFromNodelist(jobRowString(row, "JobNodeList")),
			JobStartTime: jobRowString(row, "jobStartTime"),

			CPUPercent:    live.CPUPercent,
			MemMB:         live.MemMB,
			Connections:   live.Connections,
			PID:           live.PID,
			CPUSampleTime: live.CPUSampleTime,
			NetSampleTime: live.NetSampleTime,

			MemRequestMB: jobRowFloat(row, "mem_request_mb"),
			MemPeakMB:    memPeak,
		})
	}
	return out
}

// runningJobsLiveJobType 对齐 viz/jobs jobTypeOf 口径：HepJob_JobType 优先，
// 空则回退 jobType（该 helper 未导出，vizapi 侧按同口径自取键）。
func runningJobsLiveJobType(row map[string]any) string {
	if hepType := jobRowString(row, "HepJob_JobType"); hepType != "" {
		return hepType
	}
	return jobRowString(row, "jobType")
}

// clusterTimeseries 对齐方案 v4.1 Task 5：授权范围内作业的配对授权聚合时序。
// 授权链逐行对齐 clusterOverview：currentUsername → EffectiveUserGroups（explicit
// Groups 恒 nil，非 admin 无法借参数跨组）→ admin 代查覆盖 username → AllJobs
// 三范围取行。refs 由全量 AllJobs 行的 (jobId, _cluster_tag) 复合构造（不过滤
// RUNNING：历史窗口内 IDLE/STOP 作业的样本同样合法）。错误码沿用 Task 3/4 冻结
// 约定：401 无会话 / 422 必填缺失（FastAPI 校验形态）/ 400 INVALID_REQUEST 错误
// 信封（参数白名单与取值校验，全部发生在 ts 服务查询之前）/ 404 集群不存在 /
// 500 用户组解析失败 / 502 上游故障，错误体 {"detail":...}（400 为 {"error":...}）。
func (h *jobHandler) clusterTimeseries(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	isAdmin := user != nil && user.IsAdmin

	// FastAPI Query(...) 必填：缺失 → 422（请求校验体，先于业务分支）。
	clusterName := c.Query("cluster_name")
	from := c.Query("from")
	to := c.Query("to")
	if clusterName == "" {
		abortValidationMissing(c, "cluster_name")
		return
	}
	if from == "" {
		abortValidationMissing(c, "from")
		return
	}
	if to == "" {
		abortValidationMissing(c, "to")
		return
	}

	// 参数取值校验（白名单与显式值边界；与 monitor 服务层共用同一份判定，
	// 全部在 AllJobs/ES 查询之前拒绝）。
	collector := defaultIfEmpty(c.Query("collector"), "cpumem")
	groupBy := defaultIfEmpty(c.Query("group_by"), "none")
	if !monitor.TSCollectorLegal(collector) {
		writeTSInvalidRequest(c, fmt.Sprintf("collector 必须为 cpumem|net|gpu，实际 %q", collector))
		return
	}
	if !monitor.TSGroupByLegal(groupBy) {
		writeTSInvalidRequest(c, fmt.Sprintf("group_by 必须为 none|job|host，实际 %q", groupBy))
		return
	}
	// top_n：缺省 20（服务层契约「缺省 20，显式 ∈[1,50]」——0/-1/51 等显式越界
	// 在此拒绝）；none 模式忽略 TopN（与服务层同口径，只保留整数格式校验）。
	topN := monitor.TSDefaultTopN
	if raw := c.Query("top_n"); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			writeTSInvalidRequest(c, fmt.Sprintf("top_n 必须为整数，实际 %q", raw))
			return
		}
		if groupBy != "none" && !monitor.TSTopNLegal(parsed) {
			writeTSInvalidRequest(c, fmt.Sprintf("top_n 显式值须 ∈[1,%d]，实际 %d", monitor.TSMaxTopN, parsed))
			return
		}
		topN = parsed
	}
	// interval：缺省 60s（TSParams 全量明确的边界职责在 handler）；显式值按
	// Go duration 解析并校验边界。
	interval := monitor.TSMinInterval
	if raw := c.Query("interval"); raw != "" {
		parsed, parseErr := time.ParseDuration(raw)
		if parseErr != nil {
			writeTSInvalidRequest(c, fmt.Sprintf("interval 必须为 Go duration（如 60s/5m/1h），实际 %q", raw))
			return
		}
		if !monitor.TSIntervalLegal(parsed) {
			writeTSInvalidRequest(c, fmt.Sprintf("interval 须 ∈[60s,1h]，实际 %s", parsed))
			return
		}
		interval = parsed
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
		nil,
	)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, fmt.Sprintf("Get user %s jobs failed: %v.", username, err))
		return
	}

	rows, _, allErr := h.service.AllJobs(c.Request.Context(), jobs.AllJobsParams{
		ClusterName:    clusterName,
		Username:       username,
		Groups:         groups,
		IsAdmin:        isAdmin,
		TargetUsername: target,
	})
	if allErr != nil {
		var notFound *jobs.ClusterNotFoundError
		if errors.As(allErr, &notFound) {
			abortDetail(c, http.StatusNotFound, allErr.Error())
			return
		}
		abortDetail(c, http.StatusBadGateway, allErr.Error())
		return
	}

	// rc：AllJobs 内部已完成集群解析但不回传，按 jobMonitorData 的 ResolveCluster
	// 用法补一次（Manager 查找有缓存，代价可忽略）；错误分支与 AllJobs 同码。
	rc, resolveErr := h.service.ResolveCluster(clusterName)
	if resolveErr != nil {
		var notFound *jobs.ClusterNotFoundError
		if errors.As(resolveErr, &notFound) {
			abortDetail(c, http.StatusNotFound, resolveErr.Error())
			return
		}
		abortDetail(c, http.StatusBadGateway, resolveErr.Error())
		return
	}

	result, tsErr := h.ts.ClusterTimeseries(c.Request.Context(), rc, monitor.TSParams{
		Collector:      collector,
		GroupBy:        groupBy,
		From:           from,
		To:             to,
		Interval:       interval,
		TopN:           topN,
		AuthorizedRefs: authorizedJobRefs(rows),
	})
	if tsErr != nil {
		var invalid *monitor.TSValidationError
		if errors.As(tsErr, &invalid) {
			writeTSInvalidRequest(c, invalid.Msg)
			return
		}
		abortDetail(c, http.StatusBadGateway, tsErr.Error())
		return
	}
	WriteOK(c, result, nil)
}

// writeTSInvalidRequest 写参数校验失败响应：400 + {"error":{"code":
// "INVALID_REQUEST","message":...}} 错误信封（前端 adapter 按码识别可重试表单）。
func writeTSInvalidRequest(c *gin.Context, message string) {
	WriteErr(c, http.StatusBadRequest, "INVALID_REQUEST", message)
}

// jobRowString 取调度器作业行字段的字符串值（对齐 viz/jobs jobString 的 Python
// str(j.get(key) or "") 语义：缺失/None → ""；字符串原样；其余标量按既有
// jsonScalarString 的 Python str 形态转换）。
func jobRowString(row map[string]any, key string) string {
	value, ok := row[key]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return jsonScalarString(value)
}

// jobRowFloat 取调度器作业行的数值字段（mem_request_mb 等新增键）：缺失/None/
// 非数值形态 → 0（调用方以 >0 判定有效性，不把缺失伪装成实测 0）。
func jobRowFloat(row map[string]any, key string) float64 {
	switch value := row[key].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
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
	// FastAPI Query(...) 必填：缺失/空 → 422（请求校验体，先于业务分支）。
	if clusterName == "" {
		abortValidationMissing(c, "cluster_name")
		return
	}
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
// services 查询，旧 {status,msg,data} 形态。转发结果经进程缓存（TTL 15s）共享；
// registry 故障时回退最近一次成功列表（stale-while-error），从未成功过才报 500。
func (h *jobHandler) queryServices(c *gin.Context) {
	if _, _, ok := h.currentUsername(c); !ok {
		return
	}
	if data, ok := h.servicesCache.get(); ok {
		writeLegacyServices(c, "200", "success", data)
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
		h.writeServicesFallback(c, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	// registry 非 2xx 时不能把它当成服务列表解码后返回 200；否则依赖故障会被
	// 静默伪装成“没有服务”。有历史成功条目时回退 stale，否则如实报错。
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		slog.Warn("registry services query failed", "status_code", resp.StatusCode)
		h.writeServicesFallback(c, fmt.Errorf("registry temporarily unavailable (status %d)", resp.StatusCode))
		return
	}
	// 对齐 Python json.loads(req.content.decode())：数字保留原始形态（UseNumber）。
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		h.writeServicesFallback(c, err)
		return
	}
	h.servicesCache.remember(data)
	writeLegacyServices(c, "200", "success", data)
}

// writeServicesFallback 在转发失败时回退最近一次成功列表；无历史条目时维持
// 旧 500 错误形态（首次部署/冷启动即故障的场景仍如实暴露依赖故障）。
func (h *jobHandler) writeServicesFallback(c *gin.Context, cause error) {
	if data, ok := h.servicesCache.stale(); ok {
		slog.Warn("registry services query failed; serving last known good list", "error", cause)
		writeLegacyServices(c, "200", "success", data)
		return
	}
	writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", cause), nil)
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

	// admin 代查：归属在用户组计算之后覆盖（对照 Python 顺序）。
	if isAdmin && targetUsername != "" {
		username = targetUsername
	}

	if startTime == "" {
		writeLegacyMonitor(c, monitor.Result{Status: "400", Msg: "start_time is required", Data: nil})
		return
	}

	scope, err := h.service.AuthorizeJob(c.Request.Context(), jobs.JobAccessRequest{ClusterName: clusterName, Username: username, JobID: jobID, Groups: groups, IsAdmin: user != nil && user.IsAdmin})
	if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
		writeLegacyMonitor(c, monitor.Result{
			Status: "403",
			Msg:    fmt.Sprintf("User %s is not authorized to query job %s", username, jobID),
			Data:   nil,
		})
		return
	}
	if err != nil {
		writeLegacyMonitorError(c, err)
		return
	}
	from, to, err := scope.ClampWindow(startTime, stringOrEmpty(body["end_time"]))
	if err != nil {
		writeLegacyMonitor(c, monitor.Result{Status: "400", Msg: err.Error()})
		return
	}
	rc := scope.ResolvedCluster()

	result := h.monitor.GetMonitorData(c.Request.Context(), rc, monitor.Params{
		Authorization:  scope,
		RequestedStart: startTime,
		RequestedEnd:   stringOrEmpty(body["end_time"]),
		JobID:          jobID,
		ClusterName:    clusterName,
		StartTime:      from,
		EndTime:        to,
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
// data 额外透出 first_seen/last_seen（监控首末样本时间），供前端 STOP 作业
// 自适应时间范围；Time 缺失时与 time_diff 同为 null。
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
	scope, err := h.authorizeBody(c, body, false)
	if err != nil {
		if c.IsAborted() {
			return
		}
		if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
			writeLegacyServices(c, "403", "job is not visible", nil)
			return
		}
		writeLegacyCheckMonitoringError(c, err)
		return
	}
	from, to, err := scope.ClampWindow("", "")
	if err != nil {
		writeLegacyCheckMonitoringError(c, err)
		return
	}
	rc := scope.ResolvedCluster()

	result := h.checker.CheckJob(c.Request.Context(), rc, monitor.CheckParams{
		JobID: jobID,
		From:  from, To: to,
	})
	if result.Code != 0 {
		writeLegacyMonitor(c, monitor.Result{
			Status: "200",
			Msg:    "get job monitor",
			Data:   gin.H{"is_monitoring": false, "time_diff": nil, "first_seen": nil, "last_seen": nil, "observed_hosts": []string{}},
		})
		return
	}
	writeLegacyMonitor(c, monitor.Result{
		Status: "200",
		Msg:    "get job monitor",
		Data: gin.H{
			"is_monitoring":  result.Data.Exists,
			"time_diff":      checkDurationOrNil(result.Data),
			"first_seen":     checkFirstSeenOrNil(result.Data),
			"last_seen":      checkLastSeenOrNil(result.Data),
			"observed_hosts": result.Data.ObservedHosts,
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

	scope, err := h.authorizeBody(c, body, true)
	if err != nil {
		if c.IsAborted() {
			return
		}
		if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
			writeLegacyServices(c, "403", "job is not visible", nil)
			return
		}
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	rc := scope.ResolvedCluster()
	from, to, err := scope.ClampWindow("", "")
	if err != nil {
		writeLegacyServices(c, "403", "no authorized time window", nil)
		return
	}
	result := h.collector.TriggerCollect(c.Request.Context(), rc, monitor.CollectParams{
		From: from, To: to,
		ClusterName:    clusterName,
		JobID:          jsonScalarString(jobIDValue),
		RawJobID:       jobIDValue,
		AuthorizedJobs: scope.Jobs(),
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

// batchJobStatusConcurrency 是批量状态查询的作业级并发上限：折中冷缓存首次加载
// 时延与调度器瞬时压力（替代旧前端逐行 6 并发 × 每请求内 tag 串行探测的组合）。
const batchJobStatusConcurrency = 12

// batchJobStatusLimit 是单次批量请求的作业数上限（joblist 每页最多 100 行，留余量）。
const batchJobStatusLimit = 200

// jobsAreMonitoring 是 joblist 页专用的批量版 job_is_monitoring：
//   - 整页作业一次请求，消除前端逐行 N+1 请求与并发单飞；
//   - 不查 ES：本页只需要「作业当前是否可监视」，is_monitoring 取调度器授权结果
//     （授权通过且调度器命中=true；仅历史授权/不可见=false），ES 存在性检查由
//     详情页的 job_is_monitoring 继续承担（time_diff/first_seen/last_seen 仍来自 ES）；
//   - 快照快速路径：页内作业来自 query_job 刚取回的调度器快照，优先用同源
//     jobCache 直接判定（含 grant 推进），零逐作业调度器探测；快照缺席的作业
//     回退逐作业 AuthorizeJob 探测（作业间有界并行，per-tag 走进程内 TTL 缓存）；
//   - 响应为旧 {status,msg,data} 形态，data.statuses 以 jobId 为键，HTTP 恒 200。
func (h *jobHandler) jobsAreMonitoring(c *gin.Context) {
	username, user, ok := h.currentUsername(c)
	if !ok {
		return
	}
	var body map[string]any
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	clusterName := stringOrEmpty(body["cluster_name"])
	if clusterName == "" {
		writeLegacyServices(c, "500", "Err:'cluster_name'", nil)
		return
	}
	rawJobs, _ := body["jobs"].([]any)
	if len(rawJobs) == 0 {
		writeLegacyServices(c, "500", "Err:'jobs'", nil)
		return
	}
	if len(rawJobs) > batchJobStatusLimit {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:jobs exceeds limit %d", batchJobStatusLimit), nil)
		return
	}
	type batchItem struct {
		jobID  string
		groups []string
	}
	items := make([]batchItem, 0, len(rawJobs))
	for _, raw := range rawJobs {
		item, ok := raw.(map[string]any)
		if !ok {
			writeLegacyServices(c, "500", "Err:'jobs' items must be objects", nil)
			return
		}
		jobIDValue, hasJob := item["jobId"]
		if !hasJob {
			writeLegacyServices(c, "500", "Err:'jobs[].jobId'", nil)
			return
		}
		jobID := jsonScalarString(jobIDValue)
		if jobID == "" {
			writeLegacyServices(c, "500", "Err:'jobs[].jobId'", nil)
			return
		}
		items = append(items, batchItem{jobID: jobID, groups: stringListOrNil(item["user_groups"])})
	}

	isAdmin := user != nil && user.IsAdmin
	target := stringOrEmpty(body["target_username"])
	// 远端/会话用户组每请求只解析一次（admin+target 的远端组查询不随作业数放大）；
	// admin 的 per-job 显式组在批内直接采用，与 EffectiveUserGroups 的分支次序一致：
	// 显式组 > 目标远端组 > 会话组；非 admin 的显式组一律忽略（越权防护）。
	baseGroups, err := usergroups.EffectiveUserGroups(h.vizConfig(), usergroups.SessionGroups(user), username, isAdmin, optionalString(target), nil)
	if err != nil {
		writeLegacyServices(c, "500", fmt.Sprintf("Err:%v", err), nil)
		return
	}
	queryUser := username
	if isAdmin && target != "" {
		queryUser = target
	}

	statuses := make(map[string]any, len(items))
	// 快照快速路径：与页面 query_job 同源同键的 jobCache 直接回答页内作业，
	// 零逐作业调度器探测；快照不可用或个别作业缺席时回退旧探测路径。
	snapStatus, snapOK := h.service.SnapshotBatchStatus(
		c.Request.Context(), clusterName, queryUser, isAdmin, baseGroups,
		func() []string {
			ids := make([]string, 0, len(items))
			for _, it := range items {
				ids = append(ids, it.jobID)
			}
			return ids
		}(),
	)
	pending := items
	if snapOK && len(snapStatus) > 0 {
		pending = make([]batchItem, 0, len(items))
		for _, it := range items {
			if st, ok := snapStatus[it.jobID]; ok {
				statuses[it.jobID] = gin.H{"is_monitoring": st.IsMonitoring}
			} else {
				pending = append(pending, it)
			}
		}
	}
	var mu sync.Mutex
	sem := make(chan struct{}, batchJobStatusConcurrency)
	var wg sync.WaitGroup
	for _, it := range pending {
		wg.Add(1)
		go func(it batchItem) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			groups := baseGroups
			if isAdmin && it.groups != nil {
				groups = it.groups
			}
			status := h.batchJobStatus(c.Request.Context(), queryUser, isAdmin, clusterName, it.jobID, groups)
			mu.Lock()
			statuses[it.jobID] = status
			mu.Unlock()
		}(it)
	}
	wg.Wait()
	writeLegacyServices(c, "200", "get jobs monitor", gin.H{"statuses": statuses})
}

// batchJobStatus 计算单个作业的批量监视状态（不做 ES 存在性检查，见 jobsAreMonitoring）：
//   - 授权通过且调度器命中（非历史授权）→ is_monitoring=true；
//   - 仅历史授权（作业已从调度器消失，经存量 grant 放行）或不可见 → is_monitoring=false；
//   - 调度器故障/证据异常 → is_monitoring=false + _error=true（前端展示失败态，
//     与「不可见」的普通 false 区分，避免把依赖故障渲染成可监视）。
func (h *jobHandler) batchJobStatus(ctx context.Context, username string, isAdmin bool, clusterName, jobID string, groups []string) gin.H {
	scope, err := h.service.AuthorizeJob(ctx, jobs.JobAccessRequest{
		ClusterName: clusterName,
		Username:    username,
		JobID:       jobID,
		Groups:      groups,
		IsAdmin:     isAdmin,
	})
	if err != nil {
		if errors.Is(err, jobs.ErrJobNotVisible) || errors.Is(err, jobs.ErrNoSchedulerTags) {
			return gin.H{"is_monitoring": false}
		}
		return gin.H{"is_monitoring": false, "_error": true}
	}
	return gin.H{"is_monitoring": !scope.Historical()}
}

// checkDurationOrNil 返回 duration_sec；Time 缺失时对齐 Python 的 None。
func checkDurationOrNil(data *monitor.CheckData) any {
	if data == nil || data.Time == nil {
		return nil
	}
	return data.Time.DurationSec
}

// checkFirstSeenOrNil 返回监控首样本时间；Time 缺失时与 time_diff 同为 null。
func checkFirstSeenOrNil(data *monitor.CheckData) any {
	if data == nil || data.Time == nil {
		return nil
	}
	return data.Time.FirstSeen
}

// checkLastSeenOrNil 返回监控末样本时间；Time 缺失时与 time_diff 同为 null。
func checkLastSeenOrNil(data *monitor.CheckData) any {
	if data == nil || data.Time == nil {
		return nil
	}
	return data.Time.LastSeen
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

// abortValidationMissing 写出 FastAPI 请求校验失败体（必填 query 缺失）：
// {"detail":[{"type":"missing","loc":["query",field],"msg":"Field required","input":null}]}。
func abortValidationMissing(c *gin.Context, field string) {
	c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
		"detail": []any{
			gin.H{
				"type":  "missing",
				"loc":   []any{"query", field},
				"msg":   "Field required",
				"input": nil,
			},
		},
	})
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
