package jobs

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/joblens/tap/internal/scheduler"
)

// AdminJob 的身份由集群、tag 和作业编号共同确定，不能按 JobID 跨源合并。
// StartedAt 是调度器报告的真实开始时间（Condor JobStartDate / Slurm
// start_time）；omitempty 保证缺失（未开始）时不出现该键（向后兼容）。
type AdminJob struct {
	ClusterName  string   `json:"cluster_name"`
	Tag          string   `json:"tag"`
	ClusterType  string   `json:"cluster_type"`
	JobID        string   `json:"job_id"`
	Owner        string   `json:"owner"`
	Status       string   `json:"status"`
	SubmittedAt  string   `json:"submitted_at"`
	StartedAt    string   `json:"job_start_time,omitempty"`
	Nodes        []string `json:"nodes"`
	Slot         string   `json:"slot,omitempty"`
	HepJobType   string   `json:"hepjob_job_type"`
	HepRealGroup string   `json:"hepjob_real_group"`
	// MemRequestMB 是申请内存（MiB；0 = 未上报，omitempty 缺席）。Condor 取
	// classad RequestMemory；Slurm 带单位字符串归一规则未定暂缺。
	MemRequestMB float64 `json:"mem_request_mb,omitempty"`
	// Groups 是调度器组字段原值快照（scheduler_groups）。指针 + omitempty：
	// 仅有真实调度器来源的作业携带该对象，legacy 构造值不产生 {"scheduler":""}
	// 噪声；仅供展示与聚合，不参与筛选与作业身份。
	Groups *scheduler.JobGroupMetadata `json:"scheduler_groups,omitempty"`
}

type AdminJobFilter = scheduler.AdminJobFilter

// AdminSource 单独报告每个实际调度数据源的状态与完整性。
type AdminSource struct {
	ClusterName string `json:"cluster_name"`
	Tag         string `json:"tag"`
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
	Complete    bool   `json:"complete"`
}

// AdminSchedulerNode 只能注释注册中心已有节点，不能扩充节点全集。
type AdminSchedulerNode struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// AdminClusterSnapshot 不提供局部数据的数值总量承诺。
type AdminClusterSnapshot struct {
	Jobs     []AdminJob
	Nodes    []AdminSchedulerNode
	Sources  []AdminSource
	Complete bool
}

// QueryAdminCluster 绕过用户组和属主筛选，逐一读取集群明确配置的 tag。
func (s *Service) QueryAdminCluster(ctx context.Context, name string, filter AdminJobFilter) (AdminClusterSnapshot, error) {
	if err := filter.Validate(); err != nil {
		return AdminClusterSnapshot{}, err
	}
	rc, err := s.ResolveCluster(name)
	if err != nil {
		return AdminClusterSnapshot{}, err
	}
	tags := adminClusterTags(rc)
	result := AdminClusterSnapshot{Jobs: []AdminJob{}, Nodes: []AdminSchedulerNode{}, Sources: []AdminSource{}, Complete: true}
	if filter.Active() && rc.Type != "condor" {
		// ClassAd 筛选不映射为 Slurm account/name，也不查询不适用的来源。
		result.Sources = append(result.Sources, AdminSource{ClusterName: rc.Name, Status: "not_applicable", Complete: true})
		return result, nil
	}
	if len(tags) == 0 {
		result.Complete = false
		result.Sources = append(result.Sources, AdminSource{ClusterName: rc.Name, Status: "error", Error: "cluster has no configured scheduler tags"})
		return result, nil
	}
	type sourceResult struct {
		snapshot scheduler.AdminSnapshot
		source   AdminSource
	}
	results := make([]sourceResult, len(tags))
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, 8)
	for i, tag := range tags {
		wg.Add(1)
		go func() {
			defer wg.Done()
			entry := &results[i]
			entry.source = AdminSource{ClusterName: rc.Name, Tag: tag, Status: "error"}
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				entry.source.Error = ctx.Err().Error()
				return
			}
			provider, err := s.adminProvider(rc, tags, tag)
			if err != nil {
				entry.source.Error = err.Error()
				return
			}
			entry.snapshot, err = provider.QueryAdmin(ctx, filter)
			if err != nil {
				entry.source.Error = err.Error()
				return
			}
			entry.source.Status, entry.source.Complete, entry.source.Error = entry.snapshot.Status, entry.snapshot.Complete, entry.snapshot.Error
		}()
	}
	wg.Wait()
	nodeStates := map[string]string{}
	nodeRank := map[string]int{"unknown": 0, "idle": 1, "busy": 2, "unavailable": 3}
	for _, entry := range results {
		result.Sources = append(result.Sources, entry.source)
		result.Complete = result.Complete && entry.source.Complete
		for _, job := range entry.snapshot.Jobs {
			result.Jobs = append(result.Jobs, adminScopedJob(rc, entry.source.Tag, job))
		}
		for _, node := range entry.snapshot.Nodes {
			previous, ok := nodeStates[node.Name]
			if !ok || nodeRank[node.State] > nodeRank[previous] {
				nodeStates[node.Name] = node.State
			}
		}
	}
	for name, state := range nodeStates {
		result.Nodes = append(result.Nodes, AdminSchedulerNode{Name: name, State: state})
	}
	sort.Slice(result.Nodes, func(i, j int) bool { return result.Nodes[i].Name < result.Nodes[j].Name })
	sort.Slice(result.Jobs, func(i, j int) bool {
		if result.Jobs[i].Tag != result.Jobs[j].Tag {
			return result.Jobs[i].Tag < result.Jobs[j].Tag
		}
		return result.Jobs[i].JobID < result.Jobs[j].JobID
	})
	return result, nil
}

// LookupAdminJob 每次重新读取精确来源，不使用用户缓存、快照或历史授权。
func (s *Service) LookupAdminJob(ctx context.Context, clusterName, tag, jobID string) (AdminJob, error) {
	rc, err := s.ResolveCluster(clusterName)
	if err != nil {
		return AdminJob{}, err
	}
	tags := adminClusterTags(rc)
	provider, err := s.adminProvider(rc, tags, tag)
	if err != nil {
		return AdminJob{}, err
	}
	job, err := provider.LookupAdminJob(ctx, jobID)
	if err != nil {
		return AdminJob{}, err
	}
	if job == nil || job.JobID != jobID || strings.TrimSpace(job.Owner) == "" {
		return AdminJob{}, scheduler.ErrInvalidJobEvidence
	}
	submitted, err := parseJobTime(job.SubmittedAt)
	if err != nil || submitted.After(s.now()) {
		return AdminJob{}, scheduler.ErrInvalidJobEvidence
	}
	return adminScopedJob(rc, tag, *job), nil
}

// adminSourceFailed 判定单来源是否查询失败。成功判据读真实 scheduler 实现：
// snapshot.Status ∈ {ok, partial, unknown} 均为来源查询成功（partial=截断或
// 仅节点查询失败、unknown=无法验证完整性，作业都已获得）；仅 provider/HTTP
// 失败才被 QueryAdminCluster 折叠为 status "error"。不能以 len(jobs)>0 判断
// 成功——空队列也可以成功。
func adminSourceFailed(source AdminSource) bool {
	return source.Status == "error"
}

// adminAllSourcesFailed 判定 admin 快照是否全部来源失败：此时总览必然是空
// 结果，直接返回会伪装成 200/0 空队列，调用方必须返回可重试上游错误。
func adminAllSourcesFailed(snapshot AdminClusterSnapshot) bool {
	if len(snapshot.Sources) == 0 {
		return false
	}
	for _, source := range snapshot.Sources {
		if !adminSourceFailed(source) {
			return false
		}
	}
	return true
}

func adminClusterTags(rc *ResolvedCluster) []string {
	tags := slices.Clone(rc.Tags)
	if rc.Meta != nil {
		tags = slices.Clone(rc.Meta.Tags)
	}
	sort.Strings(tags)
	return slices.Compact(tags)
}

func (s *Service) adminProvider(rc *ResolvedCluster, tags []string, tag string) (scheduler.AdminProvider, error) {
	if strings.TrimSpace(tag) == "" || !slices.Contains(tags, tag) {
		return nil, fmt.Errorf("admin scheduler tag is not configured for this cluster")
	}
	if rc.Type == "slurm" && s.vizConfig().SlurmBackend == "restd" && !s.slurmSourceBound(rc.Name, tags) {
		return nil, fmt.Errorf("Slurm RESTD source is not uniquely bound to this cluster and tag")
	}
	if err := requirePool(s.vizConfig(), rc, "admin"); err != nil {
		return nil, err
	}
	provider, err := providerForTag(s.vizConfig(), rc.Type, tag, rc.Entry)
	if err != nil {
		return nil, err
	}
	admin, ok := provider.(scheduler.AdminProvider)
	if !ok {
		return nil, fmt.Errorf("scheduler source does not support admin queries")
	}
	return admin, nil
}

func adminScopedJob(rc *ResolvedCluster, tag string, job scheduler.AdminJob) AdminJob {
	scoped := AdminJob{ClusterName: rc.Name, Tag: tag, ClusterType: rc.Type, JobID: job.JobID, Owner: job.Owner, Status: job.Status, SubmittedAt: job.SubmittedAt, StartedAt: job.StartedAt, Nodes: slices.Clone(job.Nodes), Slot: job.Slot, HepJobType: job.HepJobType, HepRealGroup: job.HepRealGroup, MemRequestMB: job.MemRequestMB}
	// scheduler_groups 原样透传（typed 值拷贝），不补值不猜调度器。
	if job.Groups.Scheduler != "" {
		groups := job.Groups
		scoped.Groups = &groups
	}
	return scoped
}
