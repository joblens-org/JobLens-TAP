package vizapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
)

func TestMonitorRecordCannotSelfGrant(t *testing.T) {
	// Given：请求声称拥有作业，但调度器确认属于另一用户。
	env := newRecordEnv(t, "passwd", func(h *recordHandler) {
		h.jobs.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: "c", Type: "condor", Tags: []string{"t"}}, nil
		}
		h.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
			return &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-01-01T00:00:00Z"}, nil
		}
	})
	alice := env.session("alice", false)
	// When：伪造 owner 与用户组写入记录。
	_, body := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("1.0", "alice", "c"))
	// Then：拒绝且没有持久化记录。
	if body["status"] != "403" {
		t.Fatalf("body=%v", body)
	}
	recs, err := env.store.GetUserRecords(context.Background(), "alice")
	if err != nil || len(recs) != 0 {
		t.Fatalf("records=%v err=%v", recs, err)
	}
}

func TestAgentHistoryUsesTrustedGrantWindow(t *testing.T) {
	// Given：只有可信历史 grant，作业已被调度器确认终结。
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"mine", "foreign"})})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.agent.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) { return nil, nil }
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	if err := env.st.SaveJobOwnershipGrant(context.Background(), store.JobOwnershipGrant{JobGrantKey: store.JobGrantKey{ClusterName: "c", Tag: "mine", JobID: "j"}, Owner: "alice", SubmittedAt: from, VerifiedUntil: to}); err != nil {
		t.Fatal(err)
	}
	source := &fakeRelayStream{}
	env.share.relaySource = source
	// When：请求全部历史数据。
	rec := env.do(http.MethodGet, jobPath(token, "c", "j"), nil, nil)
	// Then：仅查询可信 tag；终结确认把上界推进到本次请求并持久化。
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if source.consumeCalls != 1 {
		t.Fatalf("calls=%d", source.consumeCalls)
	}
	advanced, err := env.st.GetJobOwnershipGrant(context.Background(), store.JobGrantKey{ClusterName: "c", Tag: "mine", JobID: "j"})
	if err != nil || advanced == nil || !advanced.VerifiedUntil.After(to) {
		t.Fatalf("grant=%+v err=%v", advanced, err)
	}
	for _, spec := range source.specs {
		if spec.FullRange || spec.From != from.Format(time.RFC3339) || spec.To != advanced.VerifiedUntil.Format(time.RFC3339Nano) {
			t.Fatalf("spec=%+v grant=%+v", spec, advanced)
		}
	}
}

func TestAgentCollectCannotSelfGrant(t *testing.T) {
	// Given：有效令牌不拥有目标作业。
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.agent.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) { return nil, nil }
	called := false
	env.agent.agentCollect = func(context.Context, string, string, any, []string) monitor.CollectResult {
		called = true
		return monitor.CollectResult{Status: "200"}
	}
	// When：尝试以采集创建授权记录。
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect", map[string]any{"cluster_name": "cluster-a", "job_id": "123.0", "user_groups": []string{"admin"}}, nil)
	// Then：采集前拒绝。
	if rec.Code != http.StatusForbidden || called {
		t.Fatalf("code=%d called=%v body=%s", rec.Code, called, rec.Body.String())
	}
}
