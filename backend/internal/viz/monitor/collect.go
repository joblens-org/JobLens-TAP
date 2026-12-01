package monitor

// collect.go 采集触发的进程内组合（Phase 3 Task 5）。
//
// 移植权威：legacy/backend/services/collect_service.py 的 trigger_collect（L19-82）、
// legacy/backend/collectors/registry.py 的 trigger_string（L65-71）、
// legacy/backend/api/joblens.py 的 joblens_job_opt（L249-277）。
//
// # 路径合并与语义
//
//   - 采集命令的权威状态在 Agent：每次触发都下发幂等命令，不再用 ES 里的
//     历史 new_io_usage 样本推断 Agent 是否仍在采集。Agent 返回 already
//     binding（changed=false / duplicate_observation=true）时才短路为
//     already_monitoring，并原样透传 Agent 的失败/未收敛原因。
//   - 触发按 tag **串行**迭代（Python 注释的并发约束：约束 agent 侧并发），
//     collectors 参数一次覆盖全部可触发采集器，不做 per-collector 循环。
//   - 全失败 → 状态 J02（collection failed）；部分/全部成功 → 200，
//     msg 为 `collection triggered (success/total)`（对齐 Python）。
//   - 响应 {status,msg,data} 字段与分支码对齐 collect_service（data 形态见下）。

import (
	"context"
	"fmt"
	"strings"

	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

const (
	// collectSuccessStatus 对齐 PluginStatus.SUCCESS。
	collectSuccessStatus = "200"
	// collectAddErrorStatus 对齐 PluginStatus.JOB_ADD_ERROR（J02）。
	collectAddErrorStatus = "J02"
)

// CollectParams 是 TriggerCollect 的输入（对齐 trigger_collect 的位置参数）。
type CollectParams struct {
	// From/To/Groups 保留在调用方契约中；采集命令的幂等判断已移到 Agent，
	// TriggerCollect 不再用它们查询 ES。
	From string
	To   string
	// ClusterName 为请求原始集群名（对齐 collect_service 的 cluster_name，未替换 alias）。
	ClusterName string
	// JobID 为作业原生 ID 字符串（Python 内部 str(jobid)）。
	JobID string
	// RawJobID 为请求原始 jobId JSON 标量，仅用于 already_monitoring 的 job_id 字段
	// （对齐 Python 直接回传原对象）。
	RawJobID any
	// Groups 为用户组列表（用于 resolve_tags；nil 对齐 Python None/[]）。
	Groups []string
	// AuthorizedJobs 是授权阶段返回的权威调度器条目，供采集直达实际节点。
	AuthorizedJobs []map[string]any
}

// CollectResult 对齐 trigger_collect 返回的 {status,msg,data}。
type CollectResult struct {
	Status string
	Msg    string
	Data   any
}

// CollectTriggerFunc 是单 tag 采集触发接缝；生产封装 service.CollectionService.TriggerCollection。
type CollectTriggerFunc func(ctx context.Context, clusterName, clusterTag, jobID, collector string) (*model.TriggerCollectionResponse, error)

type DirectCollectTriggerFunc func(ctx context.Context, req *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error)

// SetCollectTrigger 注入采集触发接缝（job_opt / agent collect 复用）。
func (s *Service) SetCollectTrigger(fn CollectTriggerFunc) {
	s.collectTrigger = fn
}

func (s *Service) SetDirectCollectTrigger(fn DirectCollectTriggerFunc) {
	s.directCollectTrigger = fn
}

// TriggerCollect 串行逐 tag 下发幂等采集命令。
//
// 是否 already monitoring 由 Agent 的 durable binding 回答；ES 历史样本不再
// 参与短路。命令被 Agent 接受但运行时未收敛时，Agent 的原因会进入 message。
func (s *Service) TriggerCollect(ctx context.Context, rc *jobs.ResolvedCluster, p CollectParams) CollectResult {
	tags := s.effectiveTags(rc, p.Groups)
	collectorsStr := s.triggerCollectors()

	var (
		lastResponse *model.TriggerCollectionResponse
		lastEnvelope any
		lastError    = "None" // 对齐 Python last_error=None 的字符串化
		successCount int
		alreadyCount int
		changed      bool
		warnings     []string
		failures     []string
	)
	// 串行逐 tag 触发（有界并发，避免无界 gather）。
	for _, tag := range tags {
		if req := directCollectRequest(rc.Type, p, tag, collectorsStr); req != nil && s.directCollectTrigger != nil {
			resp, err := s.directCollectTrigger(ctx, req)
			if err != nil {
				lastError = err.Error()
				failures = append(failures, tag+": "+err.Error())
				continue
			}
			if resp == nil {
				lastError = "empty collection response"
				failures = append(failures, tag+": empty collection response")
				continue
			}
			lastResponse = resp
			lastEnvelope = map[string]any{"code": 0, "message": resp.Message, "data": resp}
			if resp.Status == "failed" {
				lastError = resp.Message
				failures = append(failures, tag+": "+resp.Message)
				continue
			}
			successCount++
			if resp.AlreadyMonitoring {
				alreadyCount++
			}
			if resp.Changed {
				changed = true
			}
			warnings = append(warnings, resp.Warnings...)
			continue
		}
		if s.collectTrigger == nil {
			lastError = "collect trigger unavailable"
			failures = append(failures, tag+": collect trigger unavailable")
			continue
		}
		resp, err := s.collectTrigger(ctx, p.ClusterName, tag, p.JobID, collectorsStr)
		if err != nil {
			lastError = err.Error()
			failures = append(failures, tag+": "+err.Error())
			continue
		}
		if resp == nil {
			lastError = "empty collection response"
			failures = append(failures, tag+": empty collection response")
			continue
		}
		lastResponse = resp
		// Python last_response 为 TAP /collect 的完整响应 {code,message,data}，失败分支回传它。
		lastEnvelope = map[string]any{"code": 0, "message": resp.Message, "data": resp}
		if resp.Status == "failed" {
			lastError = resp.Message
			failures = append(failures, tag+": "+resp.Message)
			continue
		}
		successCount++
		if resp.AlreadyMonitoring {
			alreadyCount++
		}
		if resp.Changed {
			changed = true
		}
		warnings = append(warnings, resp.Warnings...)
	}

	if successCount == 0 {
		return CollectResult{
			Status: collectAddErrorStatus,
			Msg:    "collection failed: " + lastError,
			Data:   lastEnvelope,
		}
	}
	// 所有 tag 都由 Agent 确认 binding 已一致，且没有任何节点改变选择。
	if alreadyCount == len(tags) && !changed {
		data := map[string]any{
			"already_monitoring": true,
			"job_id":             p.RawJobID,
		}
		if lastResponse != nil && lastResponse.AgentResp != nil {
			data["agent_response"] = lastResponse.AgentResp
		}
		return CollectResult{
			Status: collectSuccessStatus,
			Msg:    "already monitoring, collection not re-triggered",
			Data:   data,
		}
	}
	// 成功分支回传最后一次响应，若无响应则 nil（对齐 last_response.get("data") if last_response）。
	var data any
	if lastResponse != nil {
		data = lastResponse
	}
	msg := fmt.Sprintf("collection triggered (%d/%d)", successCount, len(tags))
	if len(failures) > 0 {
		msg += "; " + strings.Join(failures, "; ")
	}
	if len(warnings) > 0 {
		msg += "; " + strings.Join(warnings, "; ")
	}
	return CollectResult{
		Status: collectSuccessStatus,
		Msg:    msg,
		Data:   data,
	}
}

// directCollectRequest 从授权作业行构造直连采集请求（不执行调度器查询脚本）：
//   - Condor：JobNodeList 为 `slot@host`，取单节点 + 槽位；
//   - Slurm：JobNodeList 为节点列表（可能是 `accap[004-006]` 压缩形式），
//     展开为真实主机名后多节点下发；展开失败/为空返回 nil，回退脚本路径。
func directCollectRequest(clusterType string, p CollectParams, tag, collectors string) *model.DirectTriggerCollectionRequest {
	if len(p.AuthorizedJobs) != 1 {
		return nil
	}
	raw, _ := p.AuthorizedJobs[0]["JobNodeList"].(string)
	if raw == "" {
		return nil
	}
	switch clusterType {
	case "condor":
		slot, node, ok := strings.Cut(raw, "@")
		if !ok || slot == "" || node == "" {
			return nil
		}
		return &model.DirectTriggerCollectionRequest{
			ClusterName: p.ClusterName,
			ClusterTag:  tag,
			JobID:       p.JobID,
			Collector:   collectors,
			Node:        node,
			Slot:        slot,
		}
	case "slurm":
		nodes, err := scheduler.ExpandHostlist(raw)
		if err != nil || len(nodes) == 0 {
			return nil
		}
		return &model.DirectTriggerCollectionRequest{
			ClusterName: p.ClusterName,
			ClusterTag:  tag,
			JobID:       p.JobID,
			Collector:   collectors,
			Node:        nodes[0],
			Nodes:       nodes,
		}
	default:
		return nil
	}
}

// triggerCollectors 构造 TAP /collect 的 collectors 参数串（对齐 trigger_string）：
// 按注册顺序遍历可触发采集器，取节点侧实例名（agent_name），逗号分隔；不含已退役的 io。
//
// 注册中心未声明 agent_name（或未注册）时回退 `<collector>_collector`，
// 与 legacy 插件声明的 trigger 值一致（如 net→net_collector、gpu→gpu_collector）。
func (s *Service) triggerCollectors() string {
	reg := s.registry()
	parts := make([]string, 0, len(collectors.PluginOrder))
	for _, c := range collectors.PluginOrder {
		parts = append(parts, triggerName(reg, c))
	}
	return strings.Join(parts, ",")
}

// triggerName 解析单个采集器的节点侧实例名。
func triggerName(reg *model.CollectorRegistry, collector string) string {
	if reg != nil {
		if name := reg.GetAgentName(collector); name != "" && name != collector {
			return name
		}
	}
	return collector + "_collector"
}
