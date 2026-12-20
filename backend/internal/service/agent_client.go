package service

import (
	"context"
	"log/slog"
	"time"
)

// AgentClient Agent 客户端：普通采集触发对采集控制下发器的薄封装。
// 身份、能力协商与载荷构造统一由 ControlDispatcher 负责，本类型不再做任何
// 原生 ID 到内部 ID 的转换。
type AgentClient struct {
	control *ControlDispatcher
}

// NewAgentClient 创建 Agent 客户端
func NewAgentClient(initialDelay time.Duration, maxAttempts int, retryMultiplier float64) *AgentClient {
	return &AgentClient{control: NewControlDispatcher(ControlOptions{
		RetryInitialDelay: initialDelay,
		RetryMaxAttempts:  maxAttempts,
		RetryMultiplier:   retryMultiplier,
	})}
}

// TriggerAgentCollection 向节点 Agent 下发采集控制（按能力协商选择契约）。
// 采集器名称必须是已映射后的节点侧实例名。
// triggerToken 为集群 scheme 的 extra.trigger_token，空串不注入。
func (c *AgentClient) TriggerAgentCollection(ctx context.Context, nodeBaseURL, clusterName, clusterType, clusterTag, jobID, slot string, collectors []string, triggerToken string) (map[string]any, error) {
	slog.Debug("[TriggerAgentCollection] entry",
		"node_base_url", nodeBaseURL,
		"cluster_name", clusterName,
		"cluster_type", clusterType,
		"cluster_tag", clusterTag,
		"native_job_id", jobID,
		"slot", slot,
		"collectors", collectors,
	)
	result, err := c.control.Dispatch(ctx, ControlTarget{
		Endpoint:      nodeBaseURL,
		SchedulerType: clusterType,
		ClusterName:   clusterName,
		ClusterTag:    clusterTag,
		NativeJobID:   jobID,
		Slot:          slot,
		Collectors:    collectors,
		Operation:     CollectionOperationSet,
		TriggerToken:  triggerToken,
	})
	if err != nil {
		slog.Warn("[TriggerAgentCollection] dispatch failed",
			"node_base_url", nodeBaseURL,
			"native_job_id", jobID,
			"error", err,
		)
		return nil, err
	}
	slog.Debug("[TriggerAgentCollection] success",
		"node_base_url", nodeBaseURL,
		"native_job_id", jobID,
		"contract", result.Contract,
		"status", result.Status,
	)
	return result.Body, nil
}
