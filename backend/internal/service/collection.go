package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
)

// CollectionService 采集服务（协调层）
type CollectionService struct {
	cfg         *config.Config
	clusterMgr  *cluster.Manager
	scriptSvc   *ClusterScriptService
	registrySvc *ServiceRegistryClient
	agentClient *AgentClient
}

// NewCollectionService 创建采集服务
func NewCollectionService(cfg *config.Config, clusterMgr *cluster.Manager) *CollectionService {
	return &CollectionService{
		cfg:        cfg,
		clusterMgr: clusterMgr,
		scriptSvc:  NewClusterScriptService(clusterMgr),
		registrySvc: NewServiceRegistryClient(
			cfg.ServiceRegistryURL,
			cfg.ServiceRegistryTimeout,
		),
		agentClient: NewAgentClient(
			cfg.AgentRetryInitialDelay,
			cfg.AgentRetryMaxAttempts,
			cfg.AgentRetryMultiplier,
		),
	}
}

// TriggerCollection 触发作业采集
func (s *CollectionService) TriggerCollection(ctx context.Context, clusterName string, clusterTag string, jobID string, collector string) (*model.TriggerCollectionResponse, error) {
	slog.Debug("[TriggerCollection] entry",
		"cluster_name", clusterName,
		"cluster_tag", clusterTag,
		"job_id", jobID,
		"collector", collector,
	)

	cluster, ok := s.clusterMgr.Get(clusterName)
	if !ok {
		slog.Warn("[TriggerCollection] cluster not found", "cluster_name", clusterName)
		return &model.TriggerCollectionResponse{
			Status:      "failed",
			ClusterName: clusterName,
			JobID:       jobID,
			ClusterTag:  clusterTag,
			Message:     fmt.Sprintf("cluster not found: %s", clusterName),
		}, nil
	}

	scriptOutput, err := s.scriptSvc.ExecuteScript(clusterName, clusterTag, jobID)
	if err != nil {
		slog.Warn("[TriggerCollection] script failed",
			"cluster_name", clusterName,
			"job_id", jobID,
			"error", err,
		)
		return &model.TriggerCollectionResponse{
			Status:      "failed",
			ClusterName: clusterName,
			JobID:       jobID,
			ClusterTag:  clusterTag,
			NodeType:    cluster.Type,
			Message:     fmt.Sprintf("script execution failed: %s", err.Error()),
		}, nil
	}

	nodeList := scriptOutput.Nodes
	var primaryNode string
	if len(nodeList) > 0 {
		primaryNode = nodeList[0]
	}

	if len(nodeList) == 0 {
		slog.Warn("[TriggerCollection] no nodes found",
			"cluster_name", clusterName,
			"job_id", jobID,
		)
		return &model.TriggerCollectionResponse{
			Status:      "failed",
			ClusterName: clusterName,
			JobID:       jobID,
			ClusterTag:  clusterTag,
			NodeType:    cluster.Type,
			Message:     "no nodes found for job",
		}, nil
	}

	var jobInfo any
	switch cluster.Type {
	case "condor":
		if scriptOutput.JobInfo != nil {
			jobInfo = scriptOutput.JobInfo
		} else {
			jobInfo = &model.HTCondorJobInfo{
				ClusterID: clusterName,
				JobID:     jobID,
				NodeName:  primaryNode,
				Slot:      scriptOutput.Slot,
			}
		}
	case "slurm":
		if scriptOutput.JobInfo != nil {
			jobInfo = scriptOutput.JobInfo
			if jobInfoMap, ok := jobInfo.(map[string]any); ok {
				if _, exists := jobInfoMap["node_list"]; !exists {
					jobInfoMap["node_list"] = strings.Join(nodeList, ",")
				}
			}
		} else {
			jobInfo = &model.SlurmJobInfo{
				ClusterID: clusterName,
				JobID:     jobID,
				NodeName:  primaryNode,
				NodeList:  strings.Join(nodeList, ","),
			}
		}
	}

	slog.Debug("[TriggerCollection] dispatching to agents",
		"cluster_name", clusterName,
		"job_id", jobID,
		"node_count", len(nodeList),
		"nodes", nodeList,
	)

	// 解析逗号分隔的采集器列表，并通过注册中心映射为节点侧实例名（agent_name）
	rawCollectors := strings.Split(collector, ",")
	collectors := make([]string, 0, len(rawCollectors))
	for _, c := range rawCollectors {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		agentName := s.cfg.Registry.GetAgentName(c)
		if agentName == c && !s.cfg.Registry.HasCollector(c) {
			slog.Warn("[TriggerCollection] collector not in registry, passing through as-is",
				"collector", c,
			)
		}
		collectors = append(collectors, agentName)
	}

	var (
		agentResponses []map[string]any
		failures       []string
		notes          []string
		successes      int
		alreadyCount   int
		changed        bool
	)

	for _, nodeName := range nodeList {
		nodeBaseURL, err := s.registrySvc.GetNodeURLWithFallback(nodeName, cluster.DefaultNodePort)
		if err != nil {
			slog.Warn("[TriggerCollection] resolve node URL failed",
				"node", nodeName,
				"error", err,
			)
			failures = append(failures, fmt.Sprintf("node %s: %s", nodeName, err.Error()))
			continue
		}

		agentResp, err := s.agentClient.TriggerAgentCollection(
			ctx,
			nodeBaseURL,
			clusterName,
			cluster.Type,
			clusterTag,
			jobID,
			scriptOutput.Slot,
			collectors,
			cluster.TriggerToken,
		)
		if err != nil {
			slog.Warn("[TriggerCollection] agent request failed",
				"node", nodeName,
				"job_id", jobID,
				"error", err,
			)
			failures = append(failures, fmt.Sprintf("node %s: %s", nodeName, agentFailureReason(err)))
			continue
		}
		outcome := classifyAgentCollectionReply(agentResp)
		if !outcome.Accepted {
			reason := strings.Join(outcome.Reasons, "; ")
			if reason == "" {
				reason = "agent did not accept the collection command"
			}
			slog.Warn("[TriggerCollection] agent rejected command",
				"node", nodeName,
				"job_id", jobID,
				"reason", reason,
			)
			failures = append(failures, fmt.Sprintf("node %s: %s", nodeName, reason))
			continue
		}
		successes++
		if agentResp != nil {
			agentResp["node_name"] = nodeName
			agentResponses = append(agentResponses, agentResp)
		}
		if outcome.Already {
			alreadyCount++
		}
		if outcome.Changed {
			changed = true
		}
		if len(outcome.Reasons) > 0 {
			notes = append(notes, fmt.Sprintf("node %s: %s", nodeName, strings.Join(outcome.Reasons, "; ")))
		}
	}

	response := &model.TriggerCollectionResponse{
		ClusterName:       clusterName,
		JobID:             jobID,
		ClusterTag:        clusterTag,
		NodeType:          cluster.Type,
		NodeName:          primaryNode,
		Slot:              scriptOutput.Slot,
		JobInfo:           jobInfo,
		AlreadyMonitoring: successes == len(nodeList) && alreadyCount == len(nodeList) && !changed && len(notes) == 0,
		Changed:           changed,
		Warnings:          append(append([]string(nil), failures...), notes...),
	}
	switch {
	case successes == len(nodeList):
		response.Status = "success"
		if response.AlreadyMonitoring {
			response.Message = "already monitoring, collection not re-triggered"
		} else {
			response.Message = fmt.Sprintf("collection triggered successfully on %d node(s)", len(nodeList))
		}
	case successes > 0:
		response.Status = "partial_success"
		response.Message = fmt.Sprintf("collection triggered on %d/%d node(s)", successes, len(nodeList))
	default:
		response.Status = "failed"
		response.Message = fmt.Sprintf("collection failed on all %d node(s): %s", len(nodeList), strings.Join(failures, "; "))
	}
	if len(failures) > 0 && response.Status != "failed" {
		response.Message += "; " + strings.Join(failures, "; ")
	}
	if len(notes) > 0 {
		response.Message += "; " + strings.Join(notes, "; ")
	}
	if len(nodeList) == 1 && len(agentResponses) == 1 {
		response.AgentResp = agentResponses[0]
	} else {
		response.AgentResp = agentResponses
	}

	slog.Info("[TriggerCollection] completed",
		"cluster_name", clusterName,
		"cluster_tag", clusterTag,
		"job_id", jobID,
		"status", response.Status,
		"success_count", successes,
		"already_count", alreadyCount,
		"total_nodes", len(nodeList),
	)

	return response, nil
}

// TriggerDirectCollection 直接触发采集（跳过脚本查询，调用方提供节点信息）。
// 单节点（Condor、单节点 Slurm）与多节点（Slurm hostlist 展开）共用同一入口：
// 按节点逐个下发，响应按节点成功数聚合（success / partial_success / failed）。
func (s *CollectionService) TriggerDirectCollection(ctx context.Context, req *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error) {
	nodes := directTargetNodes(req)
	if len(nodes) == 0 {
		return &model.TriggerCollectionResponse{
			Status:      "failed",
			ClusterName: req.ClusterName,
			JobID:       req.JobID,
			ClusterTag:  req.ClusterTag,
			Message:     "no nodes provided",
		}, nil
	}
	primaryNode := nodes[0]

	slog.Debug("[TriggerDirectCollection] entry",
		"cluster_name", req.ClusterName,
		"cluster_tag", req.ClusterTag,
		"job_id", req.JobID,
		"collector", req.Collector,
		"node", primaryNode,
		"node_count", len(nodes),
		"slot", req.Slot,
	)

	cluster, ok := s.clusterMgr.Get(req.ClusterName)
	if !ok {
		slog.Warn("[TriggerDirectCollection] cluster not found",
			"cluster_name", req.ClusterName,
		)
		return &model.TriggerCollectionResponse{
			Status:      "failed",
			ClusterName: req.ClusterName,
			JobID:       req.JobID,
			ClusterTag:  req.ClusterTag,
			Message:     fmt.Sprintf("cluster not found: %s", req.ClusterName),
		}, nil
	}

	if cluster.Type == "condor" && req.Slot == "" {
		return nil, fmt.Errorf("slot is required for condor cluster")
	}

	var jobInfo any
	switch cluster.Type {
	case "condor":
		jobInfo = &model.HTCondorJobInfo{
			ClusterID: req.ClusterName,
			JobID:     req.JobID,
			NodeName:  primaryNode,
			Slot:      req.Slot,
		}
	case "slurm":
		jobInfo = &model.SlurmJobInfo{
			ClusterID: req.ClusterName,
			JobID:     req.JobID,
			NodeName:  primaryNode,
			NodeList:  strings.Join(nodes, ","),
		}
	}

	// 解析逗号分隔的采集器列表，并通过注册中心映射为节点侧实例名（agent_name）
	rawCollectors := strings.Split(req.Collector, ",")
	collectors := make([]string, 0, len(rawCollectors))
	for _, c := range rawCollectors {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		agentName := s.cfg.Registry.GetAgentName(c)
		if agentName == c && !s.cfg.Registry.HasCollector(c) {
			slog.Warn("[TriggerDirectCollection] collector not in registry, passing through as-is",
				"collector", c,
			)
		}
		collectors = append(collectors, agentName)
	}

	var (
		agentResponses []map[string]any
		failures       []string
		notes          []string
		successes      int
		alreadyCount   int
		changed        bool
	)
	for _, node := range nodes {
		nodeBaseURL, err := s.registrySvc.GetNodeURLWithFallback(node, cluster.DefaultNodePort)
		if err != nil {
			slog.Warn("[TriggerDirectCollection] resolve node URL failed",
				"node", node,
				"error", err,
			)
			failures = append(failures, fmt.Sprintf("node %s: %s", node, err.Error()))
			continue
		}

		agentResp, err := s.agentClient.TriggerAgentCollection(
			ctx,
			nodeBaseURL,
			req.ClusterName,
			cluster.Type,
			req.ClusterTag,
			req.JobID,
			req.Slot,
			collectors,
			cluster.TriggerToken,
		)
		if err != nil {
			slog.Warn("[TriggerDirectCollection] agent request failed",
				"node", node,
				"job_id", req.JobID,
				"error", err,
			)
			failures = append(failures, fmt.Sprintf("node %s: %s", node, agentFailureReason(err)))
			continue
		}
		outcome := classifyAgentCollectionReply(agentResp)
		if !outcome.Accepted {
			reason := strings.Join(outcome.Reasons, "; ")
			if reason == "" {
				reason = "agent did not accept the collection command"
			}
			slog.Warn("[TriggerDirectCollection] agent rejected command",
				"node", node,
				"job_id", req.JobID,
				"reason", reason,
			)
			failures = append(failures, fmt.Sprintf("node %s: %s", node, reason))
			continue
		}
		successes++
		if agentResp != nil {
			agentResp["node_name"] = node
			agentResponses = append(agentResponses, agentResp)
		}
		if outcome.Already {
			alreadyCount++
		}
		if outcome.Changed {
			changed = true
		}
		if len(outcome.Reasons) > 0 {
			notes = append(notes, fmt.Sprintf("node %s: %s", node, strings.Join(outcome.Reasons, "; ")))
		}
	}

	response := &model.TriggerCollectionResponse{
		ClusterName:       req.ClusterName,
		JobID:             req.JobID,
		ClusterTag:        req.ClusterTag,
		NodeType:          cluster.Type,
		NodeName:          primaryNode,
		Slot:              req.Slot,
		JobInfo:           jobInfo,
		AlreadyMonitoring: successes == len(nodes) && alreadyCount == len(nodes) && !changed && len(notes) == 0,
		Changed:           changed,
		Warnings:          append(append([]string(nil), failures...), notes...),
	}
	switch {
	case successes == len(nodes):
		response.Status = "success"
		if len(nodes) == 1 {
			if len(agentResponses) > 0 {
				response.AgentResp = agentResponses[0]
			}
			if response.AlreadyMonitoring {
				response.Message = "already monitoring, collection not re-triggered"
			} else {
				response.Message = "collection triggered successfully"
			}
		} else {
			response.AgentResp = agentResponses
			if response.AlreadyMonitoring {
				response.Message = "already monitoring, collection not re-triggered"
			} else {
				response.Message = fmt.Sprintf("collection triggered successfully on %d node(s)", len(nodes))
			}
		}
	case successes > 0:
		response.Status = "partial_success"
		response.AgentResp = agentResponses
		response.Message = fmt.Sprintf("collection triggered on %d/%d node(s)", successes, len(nodes))
	default:
		response.Status = "failed"
		response.Message = fmt.Sprintf("collection failed on all %d node(s): %s", len(nodes), strings.Join(failures, "; "))
	}
	if len(failures) > 0 && response.Status != "failed" {
		response.Message += "; " + strings.Join(failures, "; ")
	}
	if len(notes) > 0 {
		response.Message += "; " + strings.Join(notes, "; ")
	}

	slog.Info("[TriggerDirectCollection] completed",
		"cluster_name", req.ClusterName,
		"cluster_tag", req.ClusterTag,
		"job_id", req.JobID,
		"node", primaryNode,
		"node_count", len(nodes),
		"status", response.Status,
		"success_count", successes,
		"already_count", alreadyCount,
	)

	return response, nil
}

// directTargetNodes 归一直接采集的节点列表：优先使用显式 Nodes（多节点），
// 否则回退 Node；去空白、按首次出现去重，保持顺序。
func directTargetNodes(req *model.DirectTriggerCollectionRequest) []string {
	if req == nil {
		return nil
	}
	raw := req.Nodes
	if len(raw) == 0 {
		if strings.TrimSpace(req.Node) == "" {
			return nil
		}
		raw = []string{req.Node}
	}
	seen := make(map[string]struct{}, len(raw))
	nodes := make([]string, 0, len(raw))
	for _, item := range raw {
		node := strings.TrimSpace(item)
		if node == "" {
			continue
		}
		if _, ok := seen[node]; ok {
			continue
		}
		seen[node] = struct{}{}
		nodes = append(nodes, node)
	}
	return nodes
}
