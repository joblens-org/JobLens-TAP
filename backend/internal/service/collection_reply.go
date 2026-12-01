package service

// collection_reply.go 解析 Agent 采集命令的返回值。
//
// 采集命令的权威状态在 Agent：`jobs/collection/set` 的 durable selection
// 与运行时实际挂载是两件事，`accepted` 不等于正在采集。Spectra 只负责把
// 命令下发下去，并按 Agent 的 `changed` / `duplicate_observation` / `errors`
// 解释结果；不再用 ES 里有没有历史样本推断 Agent 是否在采。

import (
	"encoding/json"
	"errors"
	"strings"
)

// agentCollectionOutcome 是单个 Agent 响应的分类结果。
type agentCollectionOutcome struct {
	// Accepted 表示 Agent 接受了命令（不等于运行时已经挂载）。
	Accepted bool
	// Already 表示 Agent 的 durable binding 已经与请求一致，命令没有改变选择，
	// 且没有需要报告的错误。
	Already bool
	// Changed 表示本次命令改变了 Agent 的 durable 选择。
	Changed bool
	// Reasons 是 Agent 返回的错误/未收敛原因，原样保留用于向上透传。
	Reasons []string
}

// classifyAgentCollectionReply 兼容两种响应形态：
//   - 原生 `jobs/collection/set`：targets[] 内每个目标带 changed / errors；
//   - legacy `jobs/upsert`：扁平响应带 duplicate_observation / errors。
func classifyAgentCollectionReply(body map[string]any) agentCollectionOutcome {
	if body == nil {
		return agentCollectionOutcome{Reasons: []string{"agent returned an empty response"}}
	}
	status := strings.ToLower(strings.TrimSpace(stringValue(body["status"])))
	if status == "error" || status == "failed" {
		reasons := replyReasons(body)
		if len(reasons) == 0 {
			reasons = []string{"agent returned status " + status}
		}
		return agentCollectionOutcome{Reasons: reasons}
	}

	outcome := agentCollectionOutcome{Accepted: true}
	if targets, ok := body["targets"].([]any); ok && len(targets) > 0 {
		allUnchanged := true
		for _, raw := range targets {
			target, ok := raw.(map[string]any)
			if !ok {
				allUnchanged = false
				continue
			}
			reasons := errorDetails(target)
			changed, hasChanged := boolValue(target["changed"])
			if !hasChanged || changed {
				allUnchanged = false
			}
			if changed {
				outcome.Changed = true
			}
			// changed=false 只说明 durable selection 没变；还要确认运行时
			// 实际挂载与期望一致，否则不能宣称 already monitoring。
			if !changed {
				if checked, match := collectorSetsMatch(target); checked && !match {
					reasons = append(reasons, "not_converged: runtime has not applied the desired collector set")
				}
			}
			outcome.Reasons = append(outcome.Reasons, reasons...)
		}
		outcome.Already = allUnchanged && !outcome.Changed && len(outcome.Reasons) == 0
		return outcome
	}

	wasAlready := false
	if changed, ok := boolValue(body["changed"]); ok {
		outcome.Changed = changed
		wasAlready = !changed
	} else if duplicate, ok := boolValue(body["duplicate_observation"]); ok {
		// legacy add：duplicate_observation=false 表示这次 add 确实改变了选择。
		outcome.Changed = !duplicate
		wasAlready = duplicate
	}
	outcome.Reasons = append(outcome.Reasons, replyReasons(body)...)
	if wasAlready {
		if checked, match := collectorSetsMatch(body); checked && !match {
			outcome.Reasons = append(outcome.Reasons, "not_converged: runtime has not applied the desired collector set")
		}
	}
	outcome.Already = wasAlready && len(outcome.Reasons) == 0
	return outcome
}

// collectorSetsMatch 比较 desired_collectors 与 applied_collectors（按集合，
// 顺序不敏感）。checked=false 表示响应没有同时给出这两个字段，无法判断。
func collectorSetsMatch(body map[string]any) (checked, match bool) {
	desired, okDesired := stringList(body["desired_collectors"])
	applied, okApplied := stringList(body["applied_collectors"])
	if !okDesired || !okApplied {
		return false, false
	}
	if len(desired) != len(applied) {
		return true, false
	}
	counts := make(map[string]int, len(desired))
	for _, name := range desired {
		counts[name]++
	}
	for _, name := range applied {
		counts[name]--
	}
	for _, count := range counts {
		if count != 0 {
			return true, false
		}
	}
	return true, true
}

func stringList(value any) ([]string, bool) {
	raw, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, text)
	}
	return out, true
}

// replyReasons 提取响应级错误原因：errors[] 优先，status=error/failed 时
// 再补 message/msg/code。成功响应的 message 是成功文案，不作为错误原因。
func replyReasons(body map[string]any) []string {
	reasons := errorDetails(body)
	status := strings.ToLower(strings.TrimSpace(stringValue(body["status"])))
	if status != "error" && status != "failed" {
		return reasons
	}
	message := strings.TrimSpace(stringValue(body["message"]))
	if message == "" {
		message = strings.TrimSpace(stringValue(body["msg"]))
	}
	code := strings.TrimSpace(stringValue(body["code"]))
	switch {
	case code != "" && message != "":
		reasons = append(reasons, code+": "+message)
	case message != "":
		reasons = append(reasons, message)
	case code != "":
		reasons = append(reasons, code)
	}
	return reasons
}

// errorDetails 只提取 errors[]，供 target 级和响应级共用。
func errorDetails(body map[string]any) []string {
	rawErrors, ok := body["errors"].([]any)
	if !ok {
		return nil
	}
	reasons := make([]string, 0, len(rawErrors))
	for _, raw := range rawErrors {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		code := strings.TrimSpace(stringValue(entry["code"]))
		message := strings.TrimSpace(stringValue(entry["message"]))
		switch {
		case code != "" && message != "":
			reasons = append(reasons, code+": "+message)
		case message != "":
			reasons = append(reasons, message)
		case code != "":
			reasons = append(reasons, code)
		}
	}
	return reasons
}

// agentFailureReason 把 AgentClient 的错误整理成可透传的原因：
// HTTP 非 2xx 时优先取响应体里的 code/message，避免只回传整段 Error()。
func agentFailureReason(err error) string {
	if err == nil {
		return ""
	}
	var responseErr *AgentResponseError
	if errors.As(err, &responseErr) {
		if reason := reasonFromJSON(responseErr.Body); reason != "" {
			return reason
		}
	}
	return err.Error()
}

func reasonFromJSON(raw string) string {
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return ""
	}
	reasons := replyReasons(body)
	if len(reasons) == 0 {
		// HTTP 非 2xx 的错误体不一定带 status=error；只要进入这里就是失败，
		// 可以安全地把 message/msg/error/description 当作原因。
		message := strings.TrimSpace(stringValue(body["message"]))
		if message == "" {
			message = strings.TrimSpace(stringValue(body["msg"]))
		}
		if message == "" {
			message = strings.TrimSpace(stringValue(body["error"]))
		}
		if message == "" {
			message = strings.TrimSpace(stringValue(body["description"]))
		}
		code := strings.TrimSpace(stringValue(body["code"]))
		switch {
		case code != "" && message != "":
			reasons = append(reasons, code+": "+message)
		case message != "":
			reasons = append(reasons, message)
		case code != "":
			reasons = append(reasons, code)
		}
	}
	return strings.Join(reasons, "; ")
}
