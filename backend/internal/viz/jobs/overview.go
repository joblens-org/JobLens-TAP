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
type OverviewResult struct {
	Total     int         `json:"total"`
	Stats     Stats       `json:"stats"`
	ByJobType []NameCount `json:"by_job_type"`
	ByHost    []NameCount `json:"by_host"`
	ByGroup   []NameCount `json:"by_group"`
}

// Overview 在 AllJobs 授权范围之上聚合快照统计与分布：self / admin 代查 /
// admin allUsers 三范围语义与缓存编排全部继承（不新建查询链）。
// partial 有意不透出：cluster_overview 响应契约未定义该字段，总览 30s 轮询
// 下次自愈；截断/单源失败不在此处伪装成全量承诺。
func (s *Service) Overview(ctx context.Context, p AllJobsParams) (OverviewResult, error) {
	rows, _, err := s.AllJobs(ctx, p)
	if err != nil {
		return OverviewResult{}, err
	}
	return BuildOverview(rows), nil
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
