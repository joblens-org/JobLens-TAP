package vizapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/share"
)

type disjointReader struct{ calls atomic.Int32 }

func (d *disjointReader) check(ref, from, to string) error {
	lower, err := time.Parse(time.RFC3339Nano, from)
	if err != nil {
		return err
	}
	upper, err := time.Parse(time.RFC3339Nano, to)
	if err != nil {
		return err
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Now().Add(time.Minute)
	switch ref {
	case "c:history":
		// 历史实例已终结：下界不早于提交时间，上界为终结确认时刻。
		if lower.Before(start) || upper.After(now) {
			return fmt.Errorf("history window widened")
		}
	case "c:live":
		if lower.Before(start.Add(3*time.Hour)) || upper.After(now) {
			return fmt.Errorf("live window widened")
		}
	default:
		return fmt.Errorf("unexpected ref")
	}
	d.calls.Add(1)
	return nil
}

func (d *disjointReader) Consume(_ context.Context, ref string, specs []service.BranchSpec, sink func([]model.Record) error) error {
	for _, spec := range specs {
		if spec.FullRange {
			return fmt.Errorf("unbounded query")
		}
		if err := d.check(ref, spec.From, spec.To); err != nil {
			return err
		}
	}
	return sink([]model.Record{{Cluster: ref}})
}

func (d *disjointReader) CountByCollector(context.Context, string, string, []string) (map[string]int, error) {
	return nil, fmt.Errorf("unbounded query")
}

func (d *disjointReader) CountWindow(_ context.Context, window availabilityWindow) (map[string]int, error) {
	if err := d.check(window.ClusterRef, window.From, window.To); err != nil {
		return nil, err
	}
	return map[string]int{"cpumem": 1}, nil
}

func (d *disjointReader) CoverageByCollector(_ context.Context, ref, _, from, to string, _ []string) (map[string]share.CollectorCoverage, error) {
	if err := d.check(ref, from, to); err != nil {
		return nil, err
	}
	return map[string]share.CollectorCoverage{"cpumem": {From: &from, To: &to, Count: 1}}, nil
}

func TestAdminDisjointLiveHistoryHTTP(t *testing.T) {
	// 前置：同 ID 的历史与实时作业分属不同 tag、不同属主及不相交生命周期。
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"history", "live"})})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	err := env.st.SaveJobOwnershipGrant(context.Background(), store.JobOwnershipGrant{JobGrantKey: store.JobGrantKey{ClusterName: "c", Tag: "history", JobID: "j"}, Owner: "alice", SubmittedAt: start, VerifiedUntil: start.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	env.agent.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		if tag == "history" {
			return nil, nil
		}
		return &scheduler.Job{JobID: id, Owner: "bob", QueueTime: start.Add(3 * time.Hour).Format(time.RFC3339), Raw: map[string]any{"owner": "bob", "jobId": id}}, nil
	}
	row, err := env.st.UpsertAgentToken(context.Background(), "admin", nil, 24, true)
	if err != nil {
		t.Fatal(err)
	}
	reader := &disjointReader{}
	env.share.relaySource = reader
	env.share.availabilityCounter = reader
	env.share.coverageCounter = reader
	server := httptest.NewServer(env.engine)
	t.Cleanup(server.Close)
	base := server.URL + "/api/v2/agent/" + row.Token + "/jobs/c/j"
	// 操作及结果：四条真实 HTTP 路径都只读取各自授权窗；早于提交时间的请求拒绝且不访问数据源。
	for _, suffix := range []string{"", "/stream", "/availability", "/coverage"} {
		resp, err := server.Client().Get(base + suffix)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d body=%s err=%v", suffix, resp.StatusCode, body, err)
		}
		if suffix == "" || suffix == "/stream" {
			if !strings.Contains(string(body), "c:history") || !strings.Contains(string(body), "c:live") {
				t.Fatalf("缺少独立 tag 数据: %s", body)
			}
		}
	}
	before := reader.calls.Load()
	query := "?from=" + url.QueryEscape(start.Add(-2*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(start.Add(-time.Hour).Format(time.RFC3339))
	for _, suffix := range []string{"", "/stream", "/coverage"} {
		resp, err := server.Client().Get(base + suffix + query)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s outside status=%d", suffix, resp.StatusCode)
		}
	}
	if reader.calls.Load() != before {
		t.Fatal("拒绝请求访问了数据源")
	}
}
