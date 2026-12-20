package service

// 过渡期 ES 身份键双拼写（升级计划阶段 A2，2026-11-21）。
//
// 背景：JobLens feature/collector-output-refactor 分支起，采集端写入 ES 的
// job_info 身份键由 cluster_name/NativeJobID 改为 clusterName/JobNativeID。
// 集群经 puppet 分批升级，约十余小时窗口内新旧两种 worker 并存，
// ES 中两种拼写的文档混杂。
//
// 本文件是唯一的过渡实体：查询侧用双键 OR 覆盖混布文档。
// 收敛条件：全量升级完成且 ES 索引保留期（一个月）滚过升级日之后，
// 删除本文件并将调用点回退到单一新键（升级计划阶段 E）。
//
// 键位事实（写入端 include/core/collector_type.h job_to_json）：
//   新键：job_info.clusterName / job_info.JobNativeID
//   旧键：job_info.cluster_name / job_info.NativeJobID（升级前文档）
//   不变：job_info.clusterTag / hostname / @timestamp / data.*

// ClusterNameFilterClause 返回集群名过滤子句：新旧两种键位取或。
func ClusterNameFilterClause(clusterName string) map[string]any {
	return map[string]any{"bool": map[string]any{
		"minimum_should_match": 1,
		"should": []any{
			map[string]any{"term": map[string]any{"job_info.clusterName.keyword": clusterName}},
			map[string]any{"term": map[string]any{"job_info.cluster_name.keyword": clusterName}},
		},
	}}
}

// NativeJobIDFilterClause 返回调度器原生作业 ID 过滤子句：新旧两种键位取或。
func NativeJobIDFilterClause(jobID string) map[string]any {
	return map[string]any{"bool": map[string]any{
		"minimum_should_match": 1,
		"should": []any{
			map[string]any{"term": map[string]any{"job_info.JobNativeID.keyword": jobID}},
			map[string]any{"term": map[string]any{"job_info.NativeJobID.keyword": jobID}},
		},
	}}
}
