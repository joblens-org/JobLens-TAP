package vizapi

// history_tail_test.go 回归运行中作业的尾段样本：实例终结确认后，
// 原本落在旧上界之外的窗口可读，早于提交时间的窗口仍拒绝。

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

func TestAgentTailWindowReadableAfterInstanceGone(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"mine"})})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.agent.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) { return nil, nil }
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	lastConfirmed := from.Add(time.Hour)
	if err := env.st.SaveJobOwnershipGrant(context.Background(), store.JobOwnershipGrant{JobGrantKey: store.JobGrantKey{ClusterName: "c", Tag: "mine", JobID: "j"}, Owner: "alice", SubmittedAt: from, VerifiedUntil: lastConfirmed}); err != nil {
		t.Fatal(err)
	}
	source := &fakeRelayStream{}
	env.share.relaySource = source
	tailFrom := lastConfirmed.Add(time.Minute)
	tailTo := lastConfirmed.Add(5 * time.Minute)
	path := jobPath(token, "c", "j") + "?from=" + url.QueryEscape(tailFrom.Format(time.RFC3339)) + "&to=" + url.QueryEscape(tailTo.Format(time.RFC3339))
	rec := env.do(http.MethodGet, path, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tail status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(source.specs) == 0 {
		t.Fatal("尾段窗口未到达数据源")
	}
	for _, spec := range source.specs {
		if spec.From != tailFrom.Format(time.RFC3339) || spec.To != tailTo.Format(time.RFC3339) {
			t.Fatalf("spec=%+v", spec)
		}
	}
	early := jobPath(token, "c", "j") + "?from=" + url.QueryEscape(from.Add(-2*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(from.Add(-time.Hour).Format(time.RFC3339))
	if rec := env.do(http.MethodGet, early, nil, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("early status=%d body=%s", rec.Code, rec.Body.String())
	}
}
