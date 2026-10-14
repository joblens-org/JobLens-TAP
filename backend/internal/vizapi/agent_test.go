// agent_test.go 移植 legacy/backend/tests/test_agent_endpoints.py 的断言。
package vizapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/version"
	"github.com/joblens/tap/internal/viz/jobs"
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
	row, err := env.st.UpsertAgentToken(context.Background(), "dev-user", []string{"dev-group"}, ttlHours, false)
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
	if body["status"] != "accepted" || body["note"] != "data may take seconds to appear; re-query the job data link" {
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

func TestCollectStoresVerifiedStartAndNode(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	env.agent.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: id, Owner: "dev-user", QueueTime: "2026-09-20T10:00:00Z", Raw: map[string]any{
			"jobId": id, "owner": "dev-user", "jobStartTime": "2026-09-20 18:05:00", "JobNodeList": "slot1@node01.example",
		}}, nil
	}
	env.stubCollect(monitor.CollectResult{Status: "200"})
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect", map[string]any{"cluster_name": "ihep_condor", "job_id": "172.0"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("collect: %s", rec.Body.String())
	}
	rows, err := env.st.GetUserRecords(context.Background(), "dev-user")
	if err != nil || len(rows) != 1 || rows[0].StartTime.String != "2026-09-20 18:05:00" || rows[0].NodeIP.String != "node01.example" {
		t.Fatalf("rows=%+v err=%v", rows, err)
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

// TestExpiredAgentToken410 对齐 test_expired_agent_token_returns_410。
func TestExpiredAgentToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, -1)
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect",
		map[string]any{"cluster_name": "c", "job_id": "1.0"}, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("status=%d", rec.Code)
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
		"/agent/" + token + "/jobs/",
		"/agent/" + token + "/data-intro",
		"/agent/" + token + "/data-intro/version",
		"/agent/" + token + "/skill",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("guide 缺少 %q", want)
		}
	}
}

// TestGuideETagRevalidation：guide 返回内容 ETag；带 If-None-Match 且命中时 304
// 无正文（no-store 下客户端仍可自行保存正文做重验证）。
func TestGuideETagRevalidation(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	path := "/api/v2/agent/" + token + "/guide"
	first := env.do(http.MethodGet, path, nil, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("status=%d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("guide 缺少 ETag")
	}
	if strings.Contains(etag, token) {
		t.Fatalf("ETag 不得包含令牌: %q", etag)
	}
	revalidated := env.do(http.MethodGet, path, nil, map[string]string{"If-None-Match": etag})
	if revalidated.Code != http.StatusNotModified || revalidated.Body.Len() != 0 {
		t.Fatalf("304 status=%d body=%q", revalidated.Code, revalidated.Body.String())
	}
	mismatched := env.do(http.MethodGet, path, nil, map[string]string{"If-None-Match": `"stale"`})
	if mismatched.Code != http.StatusOK || mismatched.Body.Len() == 0 {
		t.Fatalf("mismatch status=%d", mismatched.Code)
	}
}

// TestSkillReturnsManualWithToken 验证 /skill 返回与代码同源的 TAP 手册，
// 并内嵌令牌（故 no-store）。
func TestSkillReturnsManualWithToken(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	rec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/skill", nil, nil)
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
	for _, want := range []string{token, "/data/timeseries", "/availability", "/stream", "/data-intro", version.Baseline} {
		if !strings.Contains(body, want) {
			t.Fatalf("skill 手册缺少 %q", want)
		}
	}
	if strings.Contains(body, "[BASELINE]") || strings.Contains(body, "[BASE_URL]") {
		t.Fatal("skill 手册残留未渲染占位符")
	}
	if strings.Contains(body, "/data/raw") || strings.Contains(body, "/data/summary") ||
		strings.Contains(body, "/data/check-job") || strings.Contains(body, "/schema") {
		t.Fatalf("skill 手册引用了已删除端点：%s", body)
	}
}

// TestDataIntroRequiresToken 验证字段释义文档迁入访问令牌面后须凭证访问。
func TestDataIntroRequiresToken(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	rec := env.do(http.MethodGet, "/api/v2/agent/does-not-exist/data-intro", nil, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}

	token := makeAgentToken(env, 720)
	okRec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/data-intro", nil, nil)
	if okRec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	if cc := okRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("cache-control=%q want private, no-store", cc)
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

// 裸 ClusterId 代表一整个 Condor 簇，Agent 必须拒绝后提示具体 ProcId。
func TestAgentRejectsBareCondorJobIDBeforeSchedulerLookup(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("IHEPCondor", []string{"t"})})
	token := makeAgentToken(env, 720)
	called := false
	env.agent.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
		called = true
		return nil, errors.New("should not query scheduler")
	}
	for _, methodPath := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPost, "/api/v2/agent/" + token + "/collect", map[string]any{"cluster_name": "IHEPCondor", "job_id": "9848641"}},
		{http.MethodGet, jobPath(token, "IHEPCondor", "9848641") + "/coverage", nil},
		{http.MethodPost, "/api/v2/agent/" + token + "/collect", map[string]any{"cluster_name": "IHEPCondor", "job_id": "999999999999999999999999999999999"}},
	} {
		rec := env.do(methodPath.method, methodPath.path, methodPath.body, nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(decodeJSONBody(t, rec)["detail"].(string), "<Cluster>.<Proc>") || called {
			t.Fatalf("%s %s: status=%d body=%s lookup=%v", methodPath.method, methodPath.path, rec.Code, rec.Body.String(), called)
		}
	}
}

// Slurm 原生数字 ID 与 Condor 裸簇号的语义不同，不可按 Condor 格式拒绝。
func TestAgentAcceptsNumericSlurmJobID(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("slurm_cluster_2")})
	token := makeAgentToken(env, 720)
	env.agent.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: id, Owner: "dev-user", QueueTime: "2026-09-20T00:00:00Z", Raw: map[string]any{"jobId": id}}, nil
	}
	env.stubCollect(monitor.CollectResult{Status: "200", Msg: "collection triggered"})
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect", map[string]any{"cluster_name": "slurm_cluster_2", "job_id": "9848641"}, nil)
	if rec.Code == http.StatusBadRequest {
		t.Fatalf("Slurm numeric ID rejected: %s", rec.Body.String())
	}
}
