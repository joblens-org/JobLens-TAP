// overview.go cluster_overview 快照统计与分布（方案 v4.1 Task 3）。
//
// 位置依据（Task 3 分组逻辑二选一决策：放 viz/jobs 而非 vizapi 本地复制）：
//  1. 短主机名提取 ShortHostnameFromNodelist（query.go）已导出，直接复用无需复制
//     （vizapi 亦可直接引用，但分组所需的字段读取见下条）；
//  2. Python str 语义的字段读取 jobString 未导出，分组若放 vizapi 必须复制该语义，
//     形成第二份漂移点；
//  3. stats 结构复用既有 Stats（json 键 total/running/idle/holding/completed/other
//     与 ComputeStats 全状态口径），避免重复类型；
//  4. 聚合为 AllJobs 之上的纯函数（不新建查询链），紧邻 ComputeStats 便于同包用
//     调度器真实行形态构造单测。

package jobs

import (
	"context"
	"sort"
)

// NameCount 是分布条目（对齐方案响应契约 {"name","count"}）。
type NameCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// OverviewTopLimit 是 by_job_type / by_host / by_group 的最大条目数（方案 top 20）。
const OverviewTopLimit = 20

// OverviewResult 是 cluster_overview 的响应数据（方案响应契约逐键对齐）。
// 分布切片保持非 nil：空结果序列化为 [] 而非 null（对齐 Paginate 的约定）。
// Partial 透出来源完整性折叠（截断/部分来源失败）：omitempty 保证完整快照
// 不出现该键（向后兼容，旧消费方看不到新键），仅 partial=true 时输出。
//
// scheduler_type / default_group_dimension / group_dimensions 是组维度新契约
// （Spec 固定 JSON 命名，前端 Task 2 以此消费）：三键恒输出——空队列也按
// Service 已解析的集群类型返回对应维度；旧 by_group 语义不变。
type OverviewResult struct {
	Total     int         `json:"total"`
	Stats     Stats       `json:"stats"`
	ByJobType []NameCount `json:"by_job_type"`
	ByHost    []NameCount `json:"by_host"`
	ByGroup   []NameCount `json:"by_group"`
	// SchedulerType 是已解析集群类型（condor / slurm）。
	SchedulerType string `json:"scheduler_type"`
	// DefaultGroupDimension 是按整张授权快照选择的默认维度 id；空快照回退
	// 调度器类型的第一维度（Condor condor_real_group / Slurm slurm_unix_group）。
	DefaultGroupDimension string `json:"default_group_dimension"`
	// GroupDimensions 是该调度器类型的全部维度分布（Condor 两维 / Slurm 三维）。
	GroupDimensions []GroupDistribution `json:"group_dimensions"`
	Partial         bool                `json:"partial,omitempty"`
}

// Overview 在 AllJobs 授权范围之上聚合快照统计与分布：self / admin 代查 /
// admin allUsers 三范围语义与缓存编排全部继承（不新建查询链）。
// partial 必须透出：截断/单源失败的总览不是全量结果，响应以 data.partial
// 如实标注（仅 true 时输出）；全部来源失败由 AllJobs 返回可重试上游错误，
// 端点映射 502（不伪装成 200/0 空队列）。
//
// 组维度以 Service 已解析的集群类型生成——空队列同样返回调度类型对应维度；
// 默认维度与聚合细节见 BuildGroupDimensions。
func (s *Service) Overview(ctx context.Context, p AllJobsParams) (OverviewResult, error) {
	// 集群类型先于取数解析（错误分支与 AllJobs 同码同语义）：group_dimensions
	// 与 scheduler_type 依赖 rc.Type，不能从作业行推断。
	rc, err := s.ResolveCluster(p.ClusterName)
	if err != nil {
		return OverviewResult{}, err
	}
	rows, partial, err := s.AllJobs(ctx, p)
	if err != nil {
		return OverviewResult{}, err
	}
	result := BuildOverview(rows)
	result.Partial = partial
	result.SchedulerType, result.DefaultGroupDimension, result.GroupDimensions = BuildGroupDimensions(rc.Type, rows)
	return result, nil
}

// BuildOverview 统计快照：Stats 为全状态口径（复用 ComputeStats）；
// by_job_type / by_host / by_group 只统计 jobStatus=="RUNNING" 的作业（方案 v4.1），
// 空名桶（无 type/host/group）跳过，不产生空字符串条目。
func BuildOverview(rows []map[string]any) OverviewResult {
	result := OverviewResult{
		Total:     len(rows),
		Stats:     ComputeStats(rows),
		ByJobType: []NameCount{},
		ByHost:    []NameCount{},
		ByGroup:   []NameCount{},
	}
	jobTypes := map[string]int{}
	hosts := map[string]int{}
	groups := map[string]int{}
	for _, row := range rows {
		if jobString(row, "jobStatus") != "RUNNING" {
			continue
		}
		if name := jobTypeOf(row); name != "" {
			jobTypes[name]++
		}
		if name := ShortHostnameFromNodelist(jobString(row, "JobNodeList")); name != "" {
			hosts[name]++
		}
		if name := jobString(row, "HepJob_RealGroup"); name != "" {
			groups[name]++
		}
	}
	result.ByJobType = overviewTop(jobTypes, OverviewTopLimit)
	result.ByHost = overviewTop(hosts, OverviewTopLimit)
	result.ByGroup = overviewTop(groups, OverviewTopLimit)
	return result
}

// jobTypeOf 对齐方案口径：HepJob_JobType 优先，空则回退 jobType。
func jobTypeOf(row map[string]any) string {
	if hepType := jobString(row, "HepJob_JobType"); hepType != "" {
		return hepType
	}
	return jobString(row, "jobType")
}

// overviewTop 取计数前 limit 名：count 降序、同数 name 升序（方案排序契约）。
// 比较键 (count, name) 为全序，map 遍历序不影响结果确定性。
func overviewTop(counts map[string]int, limit int) []NameCount {
	out := make([]NameCount, 0, len(counts))
	for name, count := range counts {
		if name == "" {
			continue
		}
		out = append(out, NameCount{Name: name, Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
