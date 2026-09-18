// agent_test.go 移植 legacy/backend/tests/test_agent_endpoints.py 的断言。
package vizapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/joblens/tap/internal/viz/monitor"
	"github.com/joblens/tap/internal/viz/records"
)

// collectCall 记录 fake collect 的入参。
type collectCall struct {
	clusterName string
	jobID       string
	groups      []string
}

// makeAgentToken 建一个 Agent Token（默认 dev-user / dev-group）。
func makeAgentToken(env *shareFaceEnv, ttlHours int) string {
	env.t.Helper()
	row, err := env.st.UpsertAgentToken(context.Background(), "dev-user", []string{"dev-group"}, ttlHours)
	if err != nil {
		env.t.Fatalf("UpsertAgentToken: %v", err)
	}
	return row.Token
}

// stubCollect 注入固定采集结果并捕获入参。
func (e *shareFaceEnv) stubCollect(result monitor.CollectResult) *collectCall {
	call := &collectCall{}
	e.agent.agentCollect = func(_ context.Context, clusterName, jobID string, _ any, groups []string) monitor.CollectResult {
		call.clusterName = clusterName
		call.jobID = jobID
		call.groups = groups
		return result
	}
	return call
}

// TestCollectAcceptedAndUsesTokenSnapshotGroups 对齐
// test_collect_accepted_and_uses_token_snapshot_groups。
func TestCollectAcceptedAndUsesTokenSnapshotGroups(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	call := env.stubCollect(monitor.CollectResult{Status: "200", Msg: "collection triggered (1/1)"})

	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0", "user_groups": []string{"EVIL"}}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSONBody(t, rec)
	if body["status"] != "accepted" || body["note"] != "data may take seconds to appear; poll the share URL" {
		t.Fatalf("body=%v", body)
	}
	if call.clusterName != "ihep_condor" || call.jobID != "172.0" {
		t.Fatalf("call=%+v", call)
	}
	// user_groups 取 token 快照，忽略请求体 EVIL。
	if len(call.groups) != 1 || call.groups[0] != "dev-group" {
		t.Fatalf("groups=%v want [dev-group]", call.groups)
	}
}

// TestCollectWritesIdempotentMonitorRecord 对齐
// test_collect_success_writes_idempotent_monitor_record。
func TestCollectWritesIdempotentMonitorRecord(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	env.stubCollect(monitor.CollectResult{Status: "200", Msg: "collection triggered (1/1)"})

	first := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if first.Code != http.StatusOK || decodeJSONBody(t, first)["recorded"] != true {
		t.Fatalf("first status=%d body=%v", first.Code, decodeJSONBody(t, first))
	}
	recs, err := env.st.GetUserRecords(context.Background(), "dev-user")
	if err != nil || len(recs) != 1 {
		t.Fatalf("records=%d err=%v", len(recs), err)
	}
	if recs[0].Owner != "dev-user" || !recs[0].MonitorStartTime.Valid || recs[0].MonitorStartTime.String == "" {
		t.Fatalf("record=%+v", recs[0])
	}

	second := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if decodeJSONBody(t, second)["recorded"] != true {
		t.Fatalf("second body=%v", decodeJSONBody(t, second))
	}
	recs, _ = env.st.GetUserRecords(context.Background(), "dev-user")
	if len(recs) != 1 {
		t.Fatalf("records=%d want=1（幂等）", len(recs))
	}
}

// TestCollectAlreadyMonitoringStillEnsuresRecord 对齐
// test_collect_already_monitoring_still_ensures_record。
func TestCollectAlreadyMonitoringStillEnsuresRecord(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	env.stubCollect(monitor.CollectResult{
		Status: "200", Msg: "already monitoring, collection not re-triggered",
		Data: map[string]any{"already_monitoring": true},
	})

	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if rec.Code != http.StatusOK || decodeJSONBody(t, rec)["recorded"] != true {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
	recs, _ := env.st.GetUserRecords(context.Background(), "dev-user")
	if len(recs) != 1 {
		t.Fatalf("records=%d want=1", len(recs))
	}
}

// TestCollectMonitorRecordFailureDoesNotFailCollect 对齐
// test_collect_monitor_record_failure_does_not_fail_collect。
func TestCollectMonitorRecordFailureDoesNotFailCollect(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	env.stubCollect(monitor.CollectResult{Status: "200", Msg: "ok"})
	env.agent.addMonitorRecord = func(context.Context, records.AddParams) (records.AddResult, error) {
		return records.AddResult{}, errors.New("db down")
	}

	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if rec.Code != http.StatusOK || decodeJSONBody(t, rec)["recorded"] != false {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestCollectUpstreamFailure502 对齐 test_collect_upstream_failure_returns_502。
func TestCollectUpstreamFailure502(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	env.stubCollect(monitor.CollectResult{Status: "J02", Msg: "collection failed: no node"})

	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d", rec.Code)
	}
	body := decodeJSONBody(t, rec)
	if body["error"] != "collection failed" || body["message"] != "collection failed: no node" {
		t.Fatalf("body=%v", body)
	}
}

// TestCollectMissingFields400 对齐 test_collect_missing_fields_returns_400。
func TestCollectMissingFields400(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect", map[string]any{"cluster_name": "c"}, nil)
	if rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["error"] != "cluster_name and job_id are required" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestShareCreatesLinkAndIsIdempotentWithCookieEndpoint 对齐
// test_share_creates_link_and_is_idempotent_with_cookie_endpoint。
func TestShareCreatesLinkAndIsIdempotentWithCookieEndpoint(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)

	agentRec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/share",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if agentRec.Code != http.StatusOK {
		t.Fatalf("agent share status=%d body=%s", agentRec.Code, agentRec.Body.String())
	}
	agentBody := decodeJSONBody(t, agentRec)
	url, _ := agentBody["url"].(string)
	if !strings.HasPrefix(url, "https://public.example/api/v2/share/") {
		t.Fatalf("url=%q", url)
	}
	if expires, _ := agentBody["expires_at"].(string); expires == "" {
		t.Fatalf("expires_at=%v", agentBody["expires_at"])
	}
	// agent share 只回传 5 个公开键，不含 token。
	if _, ok := agentBody["token"]; ok {
		t.Fatalf("agent share 泄露 token: %v", agentBody)
	}

	cookieRec := env.do(http.MethodPost, "/api/v2/joblens/share",
		map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0", "user_groups": []string{"dev-group"}}, nil)
	if mustData(t, cookieRec)["url"] != url {
		t.Fatalf("cookie url=%v vs agent url=%s", mustData(t, cookieRec)["url"], url)
	}
}

// TestUnknownAgentToken404 对齐 test_unknown_agent_token_returns_404。
func TestUnknownAgentToken404(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	rec := env.do(http.MethodPost, "/api/v2/agent/does-not-exist/collect",
		map[string]any{"cluster_name": "c", "job_id": "1.0"}, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestRevokedAgentToken410 对齐 test_revoked_agent_token_returns_410。
func TestRevokedAgentToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	if err := env.st.RevokeAgentToken(context.Background(), "dev-user"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "c", "job_id": "1.0"}, nil)
	if rec.Code != http.StatusGone || decodeJSONBody(t, rec)["error"] != "agent token expired or revoked" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestExpiredAgentToken410 对齐 test_expired_agent_token_returns_410。
func TestExpiredAgentToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, -1)
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/share",
		map[string]any{"cluster_name": "c", "job_id": "1.0"}, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("status=%d", rec.Code)
	}
}

// TestRotateInvalidatesPreviousAgentToken 对齐
// test_rotate_invalidates_previous_agent_token。
func TestRotateInvalidatesPreviousAgentToken(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	oldToken := makeAgentToken(env, 720)
	newToken := makeAgentToken(env, 720)
	if oldToken == newToken {
		t.Fatal("rotate 未生成新 token")
	}
	env.stubCollect(monitor.CollectResult{Status: "200", Msg: "ok"})

	oldRec := env.do(http.MethodPost, "/api/v2/agent/"+oldToken+"/collect",
		map[string]any{"cluster_name": "c", "job_id": "1.0"}, nil)
	newRec := env.do(http.MethodPost, "/api/v2/agent/"+newToken+"/collect",
		map[string]any{"cluster_name": "c", "job_id": "1.0"}, nil)
	if oldRec.Code != http.StatusNotFound || newRec.Code != http.StatusOK {
		t.Fatalf("old=%d new=%d", oldRec.Code, newRec.Code)
	}
}

// TestGuideReturnsTokenEmbeddedDocument 对齐 test_guide_returns_token_embedded_document。
func TestGuideReturnsTokenEmbeddedDocument(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	rec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/guide", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("content-type=%q", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control=%q", rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		token,
		"/agent/" + token + "/collect",
		"/agent/" + token + "/share",
		"/api/v2/share/",
		"/api/v2/docs/data-intro",
		"/api/v2/docs/data-intro/version",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("guide 缺少 %q", want)
		}
	}
}

// TestGuideUnknownToken404 对齐 test_guide_unknown_token_returns_404。
func TestGuideUnknownToken404(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	rec := env.do(http.MethodGet, "/api/v2/agent/does-not-exist/guide", nil, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestGuideRevokedToken410 对齐 test_guide_revoked_token_returns_410。
func TestGuideRevokedToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	if err := env.st.RevokeAgentToken(context.Background(), "dev-user"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	rec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/guide", nil, nil)
	if rec.Code != http.StatusGone || decodeJSONBody(t, rec)["error"] != "agent token expired or revoked" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestCollectGateBoundsConcurrency：同 (cluster, job) 去重 + 全局上限（legacy collect_limit=2）。
func TestCollectGateBoundsConcurrency(t *testing.T) {
	gate := newCollectGate(2)
	if !gate.enter("c1", "j1") {
		t.Fatal("first enter 被拒绝")
	}
	if gate.enter("c1", "j1") {
		t.Fatal("重复键应被拒绝")
	}
	if !gate.enter("c2", "j2") {
		t.Fatal("second distinct enter 被拒绝")
	}
	if gate.enter("c3", "j3") {
		t.Fatal("超过全局上限应被拒绝")
	}
	gate.leave("c1", "j1")
	if !gate.enter("c3", "j3") {
		t.Fatal("释放后应可进入")
	}
}
