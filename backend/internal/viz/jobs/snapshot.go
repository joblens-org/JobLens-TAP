package jobs

// snapshot.go 批量状态的快照快速路径：用与 QueryJobs 同源同键的 jobCache 快照
// 直接回答「作业当前是否被调度器确认存活」，替代逐作业 AuthorizeJob → 逐 tag
// LookupJob 的调度器探测（joblist 一页作业原本要付出 N×tag 次 condor_q/RESTD
// 往返，而 query_job 刚刚取回的快照里就有同样的答案）。
//
// 语义对齐 batchJobStatus：
//   - 快照命中且属主匹配（admin 放行）→ is_monitoring=true，同时按 AuthorizeJob
//     live 分支同语义推进 grant（含去重窗口与 stale 处理），不丢失 joblist
//     轮询期间 VerifiedUntil 持续前进的既有行为；
//   - 属主不匹配且请求方非 admin → is_monitoring=false（无探测）；
//   - 快照不可用 / 作业不在快照 / 证据不足（无 tag、无属主、提交时间非法、
//     落库失败）→ 不给结论，由调用方回退逐作业探测，保持旧路径全部语义
//     （含 _error 与历史授权判定）。

import (
	"context"

	"github.com/joblens/tap/internal/store"
)

// BatchSnapshotStatus 是单个作业的快照判定结果（Err 恒 false：快照路径不产生
// 故障态，故障由回退探测路径负责）。
type BatchSnapshotStatus struct {
	IsMonitoring bool
}

// SnapshotBatchStatus 用（与 QueryJobs 共享 jobCache 的）调度器快照判定批量状态。
//
// username/groups 必须与页面 query_job 的取数口径一致（非 admin 为 session 组、
// admin 代查为目标用户远端组），从而直接命中 query_job 写入的缓存条目；键不匹配
// 时最多触发一次按 tag 并行的快照取数（与一次 query_job 同价），仍远低于逐作业
// 探测。返回 ok=false 表示快照整体不可用（集群解析/上游失败），调用方应整批回退。
// 结果 map 中缺席的作业 = 快照无结论，逐作业回退。
func (s *Service) SnapshotBatchStatus(ctx context.Context, clusterName, username string, isAdmin bool, groups []string, jobIDs []string) (map[string]BatchSnapshotStatus, bool) {
	rc, err := s.ResolveCluster(clusterName)
	if err != nil {
		return nil, false
	}
	// grant 键的集群名与 AuthorizeJob 同口径：优先 Meta.Name（规范名）。
	name := rc.Name
	if rc.Meta != nil && rc.Meta.Name != "" {
		name = rc.Meta.Name
	}
	rows, _, err := s.allJobs(ctx, AllJobsParams{
		ClusterName: clusterName,
		Username:    username,
		Groups:      groups,
	}, false)
	if err != nil {
		return nil, false
	}
	byID := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		if id := jobString(row, "jobId"); id != "" {
			byID[id] = row
		}
	}
	out := make(map[string]BatchSnapshotStatus, len(jobIDs))
	for _, jobID := range jobIDs {
		row, ok := byID[jobID]
		if !ok {
			continue
		}
		owner := jobString(row, "owner")
		if owner == "" {
			continue
		}
		if owner != username && !isAdmin {
			out[jobID] = BatchSnapshotStatus{IsMonitoring: false}
			continue
		}
		// grant 证据：来源 tag 由 queryUserJobsAcrossTags 注入（_cluster_tag），
		// 提交时间与 AuthorizeJob 的 job.QueueTime 同源同串（mapCondorClassad）。
		tag := jobString(row, "_cluster_tag")
		if tag == "" {
			continue
		}
		key := store.JobGrantKey{ClusterName: name, Tag: tag, JobID: jobID}
		if _, err := s.recordLiveGrant(ctx, key, jobID, jobString(row, "jobSubmitTime"), owner, s.now().UTC()); err != nil {
			// 证据异常/落库失败不兜底猜答案：回退探测由 AuthorizeJob 给出
			// 与旧路径一致的结果（含 _error 语义）。
			continue
		}
		out[jobID] = BatchSnapshotStatus{IsMonitoring: true}
	}
	return out, true
}
