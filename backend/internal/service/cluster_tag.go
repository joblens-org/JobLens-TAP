package service

// cluster_tag.go 采集 tag 过滤兼容层。
//
// 背景：可视化按「逻辑集群 + 调度器 tag（scheduler@scheddXX）」隔离查询。手工触发
// 采集（job_opt → 节点 agent）的 Condor/Slurm 作业，agent 若无法从作业 ad 解析出
// scheduler_name，会把 `job_info.clusterTag` 写成空串；此时精确 tag 过滤会命中 0 条，
// 表现为详情页与 job_is_monitoring 全部无数据。
//
// 兼容策略：过滤改为「命中精确 tag 或空 tag」。空 tag 分支仍与 cluster_name、JobID
// 及授权时间窗组合，不扩大作业粒度的授权边界（同一逻辑集群内 NativeJobID 唯一）。
// TODO: 采集端回填 clusterTag 后，可收敛为精确 term。

// clusterTagField 是 ES 中作业所属调度器 tag 的字段。
const clusterTagField = "job_info.clusterTag.keyword"

// ClusterTagFilter 构造单个授权 tag 的过滤子句（精确 tag 或空 tag）。
func ClusterTagFilter(tag string) map[string]any {
	return clusterTagFilter([]string{tag})
}

// ClusterTagTermsFilter 构造多个授权 tag 的过滤子句（命中任一 tag 或空 tag）。
func ClusterTagTermsFilter(tags []string) map[string]any {
	return clusterTagFilter(tags)
}

func clusterTagFilter(tags []string) map[string]any {
	should := make([]any, 0, len(tags)+1)
	for _, tag := range tags {
		should = append(should, map[string]any{"term": map[string]any{clusterTagField: tag}})
	}
	// 采集端未回填 tag 的样本（空串）。
	should = append(should, map[string]any{"term": map[string]any{clusterTagField: ""}})
	return map[string]any{
		"bool": map[string]any{
			"should":               should,
			"minimum_should_match": 1,
		},
	}
}
