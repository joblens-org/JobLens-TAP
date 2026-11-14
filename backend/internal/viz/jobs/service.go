// Package jobs 前端面作业查询编排：集群解析 + 进程内缓存 + 多 schedd 并行 +
// 服务端筛选/排序/分页/统计 + 作业可见性判定。
//
// 移植权威：legacy/backend/services/job_service.py 与 job_query.py。
// 集群配置 / ResolveTags / scheduler.Provider 全部复用 Phase 1 单例，不重复实现。
//
// # 元数据收口评估（Phase 3 Task 2 / 计划 Step 2.5）
//
// 结论：**本阶段不合并**，维持 internal/cluster（viz YAML mappings + Manager 元数据）
// 与 TAP 集群元数据为同一 *cluster.Manager 实例、但不与 mappings 结构合并；collector
// FIELDS 维持 Go 内嵌、与 collector-registry.json 各司其职。理由与漂移风险如下：
//
//   - (a) cluster 合并：TAP 的 cluster.Manager 负责「管理 API → 启用集群元数据」
//     （Name/Type/Tags/Alias/ESURL，惰性拉取 + TTL），viz 的 cluster.MappingEntry 负责
//     「本地补充配置」（pool/group_schedd_map/fallback_schedd/slurm_conf）。两者生命周期
//     与来源不同（远端权威 vs 本地运维配置），强行合并会让 YAML mappings 的启动期校验
//     （Mappings.Validate）与热更新语义耦合进 TAP 数据面。当前已由 T2 统一为「同一
//     Manager 实例 + 同一 Mappings 加载入口」，不存在同一管理 API 两次拉取：viz 侧不再
//     自建 scheme 缓存（Go 版无 legacy _fetch_cluster_schemes 的 30s 缓存），隐藏集群过滤
//     在 viz 消费点完成。漂移风险：mappings 的 cluster_name 与 Manager 的 Name/Alias
//     若拼写不一致，仅表现为启动期 Validate 报错或运行时 fallback tags，可观测。
//   - (b) collector FIELDS 统一：collector-registry.json 是 TAP 的 ES 别名/索引/聚合
//     元数据（可 SIGHUP 热重载），Go 内嵌 collectors.Registry 的 Outputs/Fields 是 viz
//     详情管线的 Transform 插件契约（编译期确定、与 ES 别名无一一映射）。二者维度不同
//     （查询别名 vs 取值/变换），统一会迫使插件定义外部化并削弱类型安全。漂移风险：
//     新增采集器需同时登记注册文件与插件；缺少一致性测试自动比对。建议 Phase 4 增加
//     一份「registry 采集器名 ⊆ collectors.Registry」的启动期一致性校验，而非本轮合并。
//
// T2 明确不修改 internal/cluster 与 internal/collectors；以上评估仅作决策记录。
package jobs

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/store"
)

// ClusterNotFoundError 对齐 legacy resolver.ClusterNotFoundError：集群不存在、
// 被隐藏或已禁用（对调用方不可查）。端点据此返回 404 软状态。
type ClusterNotFoundError struct {
	Name string
}

// Error 实现 error；文案与 legacy 的 not found 分支保持同族。
func (e *ClusterNotFoundError) Error() string {
	return fmt.Sprintf("Cluster '%s' not found in API", e.Name)
}

// ClusterInfo 是 query_clusters 列表元素（对齐 list_logical_clusters 的键与顺序，
// 用 struct 保序：name/display_name/type/tags）。
type ClusterInfo struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Type        string   `json:"type"`
	Tags        []string `json:"tags"`
}

// QueryParams 是 QueryJobs 的输入参数（对齐 legacy query_jobs 关键字参数）。
type QueryParams struct {
	ClusterName  string
	Username     string
	Groups       []string
	Page         int
	Limit        int
	SortBy       string
	SortOrder    string
	Filters      Filters
	ForceRefresh bool
}

// QueryResult 对齐 query_jobs 返回的 {"joblist","total","stats","partial"?}；
// partial 仅在 true 时输出（omitempty，对齐 Python 条件写入）。
type QueryResult struct {
	JobList []map[string]any `json:"joblist"`
	Total   int              `json:"total"`
	Stats   Stats            `json:"stats"`
	Partial bool             `json:"partial,omitempty"`
}

// UserJobsFunc 是跨 tag 查询作业的接缝，生产默认 queryUserJobsAcrossTags；
// 测试可替换以隔离调度器。
type UserJobsFunc func(ctx context.Context, rc *ResolvedCluster, username string, groups []string) ([]map[string]any, bool, error)

// JobExistsFunc 是跨 tag 判定作业存在的接缝，生产默认 jobExistsAcrossTags。
type JobExistsFunc func(ctx context.Context, rc *ResolvedCluster, username, jobid string, groups []string) (bool, error)

// FindJobsFunc 是跨 tag 查询指定作业条目的接缝，生产默认 findJobsAcrossTags。
type FindJobsFunc func(ctx context.Context, rc *ResolvedCluster, username, jobid string, groups []string) ([]map[string]any, error)

// Service 作业查询服务：持有配置、集群管理器、映射、存储与两类缓存。
type Service struct {
	cfg         *config.Config
	clusters    *cluster.Manager
	mappings    *cluster.Mappings
	store       *store.Store
	jobCache    *JobQueryCache
	visibility  *VisibilityCache
	lookupCache *JobLookupCache
	probeSem    chan struct{}
	grantMu     sync.Mutex
	grantSaves  map[string]grantSaveEntry
	now         func() time.Time

	// 可替换接缝（生产由 NewService 设定默认实现；测试可替换以隔离上游）。
	QueryUserJobs UserJobsFunc
	JobExistsFunc JobExistsFunc
	FindJobsFunc  FindJobsFunc
	LookupJobFunc LookupJobFunc
	ResolveFunc   func(name string) (*ResolvedCluster, error)
}

// NewService 构造作业查询服务：加载 CLUSTER_MAPPINGS，并按配置初始化三类缓存
// （JobQueryCacheTTL / VisibilityCacheTTL / LookupJob 正结果沿用 VisibilityCacheTTL，
// <=0 分别禁用/不缓存）。
func NewService(cfg *config.Config, clusters *cluster.Manager, st *store.Store) *Service {
	jobTTL := 0
	visTTL := 0
	if cfg != nil {
		jobTTL = cfg.Viz.JobQueryCacheTTL
		visTTL = cfg.Viz.VisibilityCacheTTL
	}
	svc := &Service{
		cfg:         cfg,
		clusters:    clusters,
		mappings:    LoadClusterMappings(cfg),
		store:       st,
		jobCache:    NewJobQueryCache(jobTTL),
		visibility:  NewVisibilityCache(visTTL),
		lookupCache: NewJobLookupCache(visTTL),
		probeSem:    make(chan struct{}, maxConcurrentProbes),
		grantSaves:  make(map[string]grantSaveEntry),
		now:         time.Now,
	}
	svc.QueryUserJobs = func(ctx context.Context, rc *ResolvedCluster, username string, groups []string) ([]map[string]any, bool, error) {
		return queryUserJobsAcrossTags(ctx, svc.vizConfig(), rc, username, groups)
	}
	svc.JobExistsFunc = func(ctx context.Context, rc *ResolvedCluster, username, jobid string, groups []string) (bool, error) {
		return jobExistsAcrossTags(ctx, svc.vizConfig(), rc, username, jobid, groups)
	}
	svc.FindJobsFunc = func(ctx context.Context, rc *ResolvedCluster, username, jobid string, groups []string) ([]map[string]any, error) {
		return findJobsAcrossTags(ctx, svc.vizConfig(), rc, username, jobid, groups)
	}
	svc.LookupJobFunc = svc.lookupJob
	return svc
}

// LoadClusterMappings 从 VizConfig 加载 CLUSTER_MAPPINGS（file 优先于 inline）；
// 未配置/加载失败返回 nil（退化为 meta.Tags，不阻断查询）。
func LoadClusterMappings(cfg *config.Config) *cluster.Mappings {
	if cfg == nil {
		return nil
	}
	viz := cfg.Viz
	if viz.ClusterMappingsFile != "" {
		mappings, err := cluster.LoadMappings(viz.ClusterMappingsFile)
		if err != nil {
			return nil
		}
		return mappings
	}
	inline := strings.TrimSpace(viz.ClusterMappings)
	if inline != "" && inline != "{}" {
		mappings, err := cluster.LoadMappingsFromBytes([]byte(inline))
		if err != nil {
			return nil
		}
		return mappings
	}
	return nil
}

// vizConfig 返回 VizConfig（cfg 缺失时给零值，避免 nil 解引用）。
func (s *Service) vizConfig() *config.VizConfig {
	if s.cfg == nil {
		return &config.VizConfig{}
	}
	return &s.cfg.Viz
}

// ResolveCluster 解析逻辑集群：ResolveFunc 注入优先，否则走 Manager 实现。
func (s *Service) ResolveCluster(name string) (*ResolvedCluster, error) {
	if s.ResolveFunc != nil {
		return s.ResolveFunc(name)
	}
	return s.resolveFromManager(name)
}

// resolveFromManager 解析逻辑集群：Manager 命中（含 alias）→ 隐藏过滤 → 类型校验 →
// 合并 CLUSTER_MAPPINGS 补充配置。不满足时返回 *ClusterNotFoundError 或类型错误。
func (s *Service) resolveFromManager(name string) (*ResolvedCluster, error) {
	if s.clusters == nil {
		return nil, &ClusterNotFoundError{Name: name}
	}
	meta, ok := s.clusters.Get(name)
	if !ok || meta == nil || s.isHidden(meta) {
		return nil, &ClusterNotFoundError{Name: name}
	}
	if meta.Type != "condor" && meta.Type != "slurm" {
		return nil, fmt.Errorf("集群 '%s' 的 API cluster_type '%s' 无效，期望 condor 或 slurm", meta.Name, meta.Type)
	}
	var entry cluster.MappingEntry
	if s.mappings != nil {
		if e, ok := s.mappings.Entry(meta.Name); ok {
			entry = e
		}
	}
	return &ResolvedCluster{
		Meta:        meta,
		Entry:       entry,
		Name:        meta.Name,
		DisplayName: displayName(meta),
		Type:        meta.Type,
		Tags:        append([]string(nil), meta.Tags...),
	}, nil
}

// isHidden 判断集群是否在 JOBLENS_HIDDEN_CLUSTERS 中（同时匹配 name 与 alias）。
func (s *Service) isHidden(meta *model.ClusterMeta) bool {
	if s.cfg == nil || meta == nil {
		return false
	}
	for _, hidden := range s.cfg.Viz.HiddenClusters {
		if hidden == meta.Name || (meta.Alias != "" && hidden == meta.Alias) {
			return true
		}
	}
	return false
}

// ListClusters 对齐 list_logical_clusters：返回启用且未隐藏集群的
// {name,display_name,type,tags}。Go 侧 Manager 为 map 无插入序，故按 name 排序
// 保证输出确定（见报告偏差）。
func (s *Service) ListClusters() []ClusterInfo {
	result := []ClusterInfo{}
	if s.clusters == nil {
		return result
	}
	for _, meta := range s.clusters.GetAll() {
		if meta == nil || s.isHidden(meta) {
			continue
		}
		result = append(result, ClusterInfo{
			Name:        meta.Name,
			DisplayName: displayName(meta),
			Type:        meta.Type,
			Tags:        append([]string(nil), meta.Tags...),
		})
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// AllJobsParams 是 AllJobs 的输入参数（方案 v4.1 Task 1 接口契约）。
// 范围由 IsAdmin 与 TargetUsername 组合决定：自查（self）/ admin 代查
// （proxy:<target>）/ admin 全量（all）。
type AllJobsParams struct {
	ClusterName string
	Username    string
	Groups      []string
	// ForceRefresh 当前仅作为参数结构保留：公开 AllJobs 恒以 false 调 helper
	//（方案 v4.1「AllJobs 恒 false」，总览面板 30s 轮询无需强制刷新），
	// 强制刷新语义仅 QueryJobs 路径保留。
	ForceRefresh   bool
	IsAdmin        bool
	TargetUsername string
}

// AllJobs 返回授权范围内的全量作业列表（不筛选/排序/分页），每条作业携带
// `_cluster_tag`（来源 tag）。范围语义（Task 0 分支 a 落地）：
//   - allUsers = IsAdmin && TargetUsername == ""：全部可信 tags + 无 Owner 过滤，
//     编排在既有 QueryAdminCluster 之上（不新建查询链）；
//   - 否则 ResolveTags(groups) + Owner 过滤；代查（IsAdmin && TargetUsername != ""）
//     时属主取 TargetUsername（目标用户 + 其有效组的普通用户路径）。
func (s *Service) AllJobs(ctx context.Context, p AllJobsParams) ([]map[string]any, bool, error) {
	return s.allJobs(ctx, p, false)
}

// allJobs 是 QueryJobs 与 AllJobs 共享的取数与缓存编排：forceRefresh 只绕过读，
// 取数后仍回写缓存（对齐既有 QueryJobs 行为）。缓存键在 BuildCacheKey 之外并入
// 范围维度（all / self / proxy:<target>），三分支缓存互不命中。
func (s *Service) allJobs(ctx context.Context, p AllJobsParams, forceRefresh bool) ([]map[string]any, bool, error) {
	rc, err := s.ResolveCluster(p.ClusterName)
	if err != nil {
		return nil, false, err
	}
	allUsers := p.IsAdmin && p.TargetUsername == ""
	// scopeUser：allUsers 无属主语义取空串，代查取 TargetUsername，自查取 Username。
	scope, scopeUser := "self", p.Username
	if allUsers {
		scope, scopeUser = "all", ""
	} else if p.IsAdmin {
		scope, scopeUser = "proxy:"+p.TargetUsername, p.TargetUsername
	}
	cacheKey := scope + "|" + BuildCacheKey(rc.Name, scopeUser, p.Groups)

	var (
		jobs    []map[string]any
		partial bool
		hit     bool
	)
	if !forceRefresh {
		if cached, ok := s.jobCache.Get(cacheKey); ok {
			jobs, partial, hit = cached.Jobs, cached.Partial, true
		}
	}
	if !hit {
		if allUsers {
			snapshot, adminErr := s.QueryAdminCluster(ctx, p.ClusterName, AdminJobFilter{})
			if adminErr != nil {
				return nil, false, adminErr
			}
			// 全部来源作业查询失败：空结果会伪装成 200/0 空队列，必须返回
			// 可重试上游错误（cluster_overview 等端点映射 502）；部分失败或
			// 截断仍按 partial 折叠，保留已获得的作业。
			if adminAllSourcesFailed(snapshot) {
				errs := make([]error, 0, len(snapshot.Sources))
				for _, source := range snapshot.Sources {
					errs = append(errs, fmt.Errorf("tag %q: %s", source.Tag, source.Error))
				}
				return nil, false, fmt.Errorf("%w: %d of %d tags failed: %w", ErrSchedulerUnavailable, len(errs), len(snapshot.Sources), errors.Join(errs...))
			}
			jobs = make([]map[string]any, 0, len(snapshot.Jobs))
			for _, adminJob := range snapshot.Jobs {
				jobs = append(jobs, adminJobRow(adminJob))
			}
			// 来源完整性折叠进 partial：截断/单源失败的总览不是全量结果。
			partial = !snapshot.Complete
		} else {
			fetched, partialResult, queryErr := s.QueryUserJobs(ctx, rc, scopeUser, p.Groups)
			if queryErr != nil {
				return nil, false, queryErr
			}
			jobs, partial = fetched, partialResult
		}
		s.jobCache.Set(cacheKey, jobs, partial)
	}
	return jobs, partial, nil
}

// adminJobRow 将 admin 快照条目映射为与用户路径同构的作业行（键名对齐
// mapCondorClassad 的 Raw 消费面 + _cluster_tag），cluster_overview /
// running_jobs_live 等消费方对 admin 全量与用户路径按同一组键统一读取。
// 来源 tag 注入点（Task 1 二选一依据）：admin 链路返回 AdminJob 结构而非 Raw
// map，QueryAdminCluster 的逐 tag 循环已经 adminScopedJob 把路由 tag 写入
// AdminJob.Tag，故直接取该字段、无需 Raw["schedd"] 映射（Task 0 已核实二者
// 同值域）。jobStartTime 取调度器报告的真实开始时间（Condor JobStartDate /
// Slurm start_time）；未开始/未上报的作业诚实输出空串，不把提交时间冒充
// 开始时间，也不制造时间。
func adminJobRow(job AdminJob) map[string]any {
	row := map[string]any{
		"jobId":            job.JobID,
		"jobType":          job.HepJobType,
		"jobSubmitTime":    job.SubmittedAt,
		"jobStatus":        job.Status,
		"jobStartTime":     job.StartedAt,
		"JobNodeList":      strings.Join(job.Nodes, ","),
		"owner":            job.Owner,
		"HepJob_RealGroup": job.HepRealGroup,
		"HepJob_JobType":   job.HepJobType,
		"_cluster_tag":     job.Tag,
	}
	// scheduler_groups 与用户路径 Raw 同键同构（typed 值），聚合与 live 行共用
	// GroupMetadataFromRow 读取；legacy 构造值不写入该键。
	if job.Groups != nil && job.Groups.Scheduler != "" {
		row["scheduler_groups"] = *job.Groups
	}
	// 申请内存与用户路径 Raw 同键同构（MiB，>0 才落键）。
	if job.MemRequestMB > 0 {
		row["mem_request_mb"] = job.MemRequestMB
	}
	return row
}

// QueryJobs 对齐 job_service.query_jobs：取数与缓存编排委托 allJobs helper
// （self 范围，保留 ForceRefresh 绕过），再服务端筛选/统计/排序/分页。
// 集群非法返回 *ClusterNotFoundError。
func (s *Service) QueryJobs(ctx context.Context, p QueryParams) (QueryResult, error) {
	jobs, partial, err := s.allJobs(ctx, AllJobsParams{
		ClusterName:  p.ClusterName,
		Username:     p.Username,
		Groups:       p.Groups,
		ForceRefresh: p.ForceRefresh,
	}, p.ForceRefresh)
	if err != nil {
		return QueryResult{}, err
	}

	page, total, stats := FilterSortPage(jobs, PageQuery{
		Filters:   p.Filters,
		SortBy:    p.SortBy,
		SortOrder: p.SortOrder,
		Page:      p.Page,
		Limit:     p.Limit,
	})
	return QueryResult{JobList: page, Total: total, Stats: stats, Partial: partial}, nil
}

// JobVisibleToUser 保留旧签名，只委托可信授权，不缓存所有权判定。
func (s *Service) JobVisibleToUser(ctx context.Context, clusterName, username, jobid string, groups []string, groupsStr *string) (bool, error) {
	_, err := s.AuthorizeJob(ctx, JobAccessRequest{ClusterName: clusterName, Username: username, JobID: jobid, Groups: groups})
	if errors.Is(err, ErrJobNotVisible) || errors.Is(err, ErrNoSchedulerTags) {
		return false, nil
	}
	return err == nil, err
}

// JobExists 对齐 job_service.job_exists：委托跨 tag 判定。
func (s *Service) JobExists(ctx context.Context, clusterName, username, jobid string, groups []string) (bool, error) {
	rc, err := s.ResolveCluster(clusterName)
	if err != nil {
		return false, err
	}
	return s.JobExistsFunc(ctx, rc, username, jobid, groups)
}

// FindJobs 对齐 job_service.job_exists 的原始返回：命中作业的调度器条目列表
// （跨 tag 聚合；空列表表示作业不存在）。
func (s *Service) FindJobs(ctx context.Context, clusterName, username, jobid string, groups []string) ([]map[string]any, error) {
	rc, err := s.ResolveCluster(clusterName)
	if err != nil {
		return nil, err
	}
	return s.FindJobsFunc(ctx, rc, username, jobid, groups)
}
