package share

import "context"

// CollectorCoverage 是单个采集器在授权窗口内的数据覆盖区间。
// From/To 为窗口内该采集器最早/最晚一条记录的时间（ES min/max 聚合值）；
// 无数据时为 nil。
type CollectorCoverage struct {
	From  *string `json:"from"`
	To    *string `json:"to"`
	Count int     `json:"count"`
}

// CoverageWindow 是本次查询实际使用的授权时间窗（供 Agent 解读结果，
// 避免把 availability/coverage 误当"作业是否在运行"）。
type CoverageWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// CoverageResult 是 coverage 端点的响应体：作业有采集数据的时间段。
//
// 语义：在授权时间窗内做一次 ES min/max 聚合，返回最早/最晚记录时间与计数；
// exists=false 只表示该窗口内没有命中记录，不代表作业从未产生数据（作业可能
// 运行在授权窗之外，此时应改用覆盖运行区间的 from/to 重查）。
type CoverageResult struct {
	Exists      bool                         `json:"exists"`
	From        *string                      `json:"from"`
	To          *string                      `json:"to"`
	Count       int                          `json:"count"`
	Collectors  map[string]CollectorCoverage `json:"collectors"`
	JobID       string                       `json:"job_id"`
	ClusterName string                       `json:"cluster_name"`
	// AuthorizedWindow 是服务端实际查询用的授权窗口（请求 from/to 与授权区间取交集）。
	AuthorizedWindow CoverageWindow `json:"authorized_window"`
}

// CoverageCounter 是单 tag 的单次 ES min/max 聚合接缝。
//
// CoverageByCollector 对单个 clusterRef（集群名或 `name:tag`）执行**一次**聚合，
// 返回「采集器 → 覆盖区间」；未出现在 map 中的采集器表示窗口内无数据。
type CoverageCounter interface {
	CoverageByCollector(ctx context.Context, clusterRef, job, from, to string, collectors []string) (map[string]CollectorCoverage, error)
}
