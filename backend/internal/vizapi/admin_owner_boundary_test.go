package vizapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

func TestAdminCollectRecordsEveryVerifiedOwner(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"a", "b"})})
	row, err := env.st.UpsertAgentToken(context.Background(), "admin", nil, 24, true)
	if err != nil {
		t.Fatal(err)
	}
	env.agent.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: id, Owner: tag, QueueTime: "2026-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": tag}}, nil
	}
	env.agent.monitor.SetCollectTrigger(func(_ context.Context, _, _, _, _ string) (*model.TriggerCollectionResponse, error) {
		return &model.TriggerCollectionResponse{Status: "success"}, nil
	})
	res := env.do(http.MethodPost, "/api/v2/agent/"+row.Token+"/collect", map[string]string{"cluster_name": "c", "job_id": "j"}, nil)
	requireStatus(t, res, http.StatusOK)
	for _, owner := range []string{"a", "b"} {
		record, err := env.st.GetRecordByJobID(context.Background(), "j", store.RecordQuery{Owner: owner})
		if err != nil || record == nil {
			t.Fatalf("owner=%s 未写入真实记录: %v", owner, err)
		}
	}
	record, err := env.st.GetRecordByJobID(context.Background(), "j", store.RecordQuery{Owner: "admin"})
	if err != nil || record != nil {
		t.Fatal("监控记录错误归属管理员")
	}
}
