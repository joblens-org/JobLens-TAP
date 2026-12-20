package service

import (
	"strings"
	"testing"
)

// TestClassifyAgentCollectionReply 覆盖 Agent 两种采集响应形态的判定：
// 原生 targets[].changed/errors 与 legacy duplicate_observation/errors。
func TestClassifyAgentCollectionReply(t *testing.T) {
	tests := []struct {
		name         string
		body         map[string]any
		wantAccepted bool
		wantAlready  bool
		wantChanged  bool
		wantReason   string
	}{
		{
			name: "native unchanged",
			body: map[string]any{
				"status": "accepted",
				"targets": []any{map[string]any{
					"changed": false,
					"errors":  []any{},
				}},
			},
			wantAccepted: true,
			wantAlready:  true,
		},
		{
			name: "native changed",
			body: map[string]any{
				"status": "accepted",
				"targets": []any{map[string]any{
					"changed": true,
					"errors":  []any{},
				}},
			},
			wantAccepted: true,
			wantChanged:  true,
		},
		{
			name: "native not converged",
			body: map[string]any{
				"status": "accepted",
				"targets": []any{map[string]any{
					"changed": false,
					"errors": []any{map[string]any{
						"code":    "not_converged",
						"message": "runtime has not applied the desired set yet",
					}},
				}},
			},
			wantAccepted: true,
			wantReason:   "not_converged: runtime has not applied the desired set yet",
		},
		{
			name: "native error",
			body: map[string]any{
				"status":  "error",
				"code":    "not_found",
				"message": "no active instance",
			},
			wantAccepted: false,
			wantReason:   "not_found: no active instance",
		},
		{
			name: "legacy duplicate",
			body: map[string]any{
				"status":                "success",
				"duplicate_observation": true,
			},
			wantAccepted: true,
			wantAlready:  true,
		},
		{
			name: "legacy changed",
			body: map[string]any{
				"status":                "success",
				"duplicate_observation": false,
			},
			wantAccepted: true,
			wantChanged:  true,
		},
		{
			name: "legacy duplicate not converged",
			body: map[string]any{
				"status":                "success",
				"duplicate_observation": true,
				"desired_collectors":    []any{"cpumem_collector"},
				"applied_collectors":    []any{},
			},
			wantAccepted: true,
			wantReason:   "not_converged: runtime has not applied the desired collector set",
		},
		{
			name: "legacy apply failed",
			body: map[string]any{
				"status":                "success",
				"duplicate_observation": false,
				"errors": []any{map[string]any{
					"code":    "apply_failed",
					"message": "collector attach failed",
				}},
			},
			wantAccepted: true,
			wantChanged:  true,
			wantReason:   "apply_failed: collector attach failed",
		},
		{
			name:         "empty response",
			body:         nil,
			wantAccepted: false,
			wantReason:   "agent returned an empty response",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyAgentCollectionReply(tt.body)
			if got.Accepted != tt.wantAccepted || got.Already != tt.wantAlready || got.Changed != tt.wantChanged {
				t.Fatalf("outcome=%+v want accepted=%v already=%v changed=%v",
					got, tt.wantAccepted, tt.wantAlready, tt.wantChanged)
			}
			if tt.wantReason != "" && !strings.Contains(strings.Join(got.Reasons, "; "), tt.wantReason) {
				t.Fatalf("reasons=%v want contains %q", got.Reasons, tt.wantReason)
			}
		})
	}
}

// TestAgentFailureReasonUsesAgentMessage 确认 HTTP 非 2xx 时优先取 Agent
// 响应体里的 code/message，而不是只回传整段 Error()。
func TestAgentFailureReasonUsesAgentMessage(t *testing.T) {
	err := &AgentResponseError{
		StatusCode: 400,
		Path:       AgentCollectionPath,
		Body:       `{"status":"error","code":"invalid_request","message":"collectors must not be empty"}`,
	}
	got := agentFailureReason(err)
	if got != "invalid_request: collectors must not be empty" {
		t.Fatalf("reason=%q", got)
	}

	// Trigger 的 abort 错误体可能只有 message/description，没有 status/code。
	err = &AgentResponseError{StatusCode: 500, Path: AgentCollectionPath, Body: `{"description":"upstream timeout"}`}
	if got := agentFailureReason(err); got != "upstream timeout" {
		t.Fatalf("reason=%q", got)
	}
}
