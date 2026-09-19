package vizapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

// 所有数据入口都必须在查询数据前，以令牌身份验证作业可见性。
func TestAgentJobVisibility(t *testing.T) {
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, ""},
		{http.MethodGet, "/stream"},
		{http.MethodPost, "/stream"},
		{http.MethodGet, "/availability"},
	} {
		for _, scenario := range []struct {
			name    string
			visible bool
			err     error
			status  int
		}{
			{"hidden", false, nil, http.StatusForbidden},
			{"unavailable", false, errors.New("scheduler unavailable"), http.StatusInternalServerError},
		} {
			t.Run(route.method+route.suffix+"/"+scenario.name, func(t *testing.T) {
				// Given：有效令牌，但目标作业不可见或授权上游失败。
				env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
				token := env.createAgentToken([]string{"ops"}, 168)
				checked := false
				env.agent.jobs.LookupJobFunc = func(_ context.Context, rc *jobs.ResolvedCluster, tag, jobID string) (*scheduler.Job, error) {
					checked = true
					if rc.Name != "cluster-a" || jobID != "123.0" || tag != "tag" {
						t.Fatalf("unexpected identity: %s %s %s", rc.Name, jobID, tag)
					}
					return nil, scenario.err
				}
				source := &fakeRelayStream{}
				counter := &fakeAvailabilityCounter{}
				env.share.relaySource = source
				env.share.availabilityCounter = counter
				// When：请求任一作业数据入口。
				rec := env.do(route.method, jobPath(token, "cluster-a", "123.0")+route.suffix, nil, nil)
				// Then：授权失败关闭，数据查询绝不开始。
				if rec.Code != scenario.status || !checked {
					t.Fatalf("status=%d checked=%v body=%s", rec.Code, checked, rec.Body.String())
				}
				if source.consumeCalls != 0 || len(counter.calls) != 0 {
					t.Fatal("unauthorized request reached data source")
				}
			})
		}
	}
}

func TestAgentJobVisibilityHistoricalOwner(t *testing.T) {
	for _, owner := range []string{"alice", "bob"} {
		t.Run(owner, func(t *testing.T) {
			env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
			token := env.createAgentToken([]string{"ops"}, 168)
			env.agent.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
				return nil, nil
			}
			_, err := env.st.AddRecord(context.Background(), store.Record{
				Owner: owner, JobID: "123.0",
				ClusterName: sql.NullString{String: "cluster-a", Valid: true},
				UserGroups:  sql.NullString{String: "ops", Valid: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			source := &fakeRelayStream{}
			env.share.relaySource = source
			rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "123.0")+"?target_username=bob&user_groups=admin", nil, nil)
			want := http.StatusForbidden
			if rec.Code != want {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if owner == "bob" && source.consumeCalls != 0 {
				t.Fatal("foreign history reached data source")
			}
		})
	}
}

func TestAgentJobVisibilityCheckedBeforeCachedResponse(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	source := &fakeRelayStream{}
	env.share.relaySource = source
	path := jobPath(token, "cluster-a", "123.0")
	if rec := env.do(http.MethodGet, path, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("warm status=%d", rec.Code)
	}
	env.agent.jobs = jobs.NewService(env.cfg, env.agent.deps.Cluster, env.st)
	env.agent.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: "123.0", Owner: "bob", QueueTime: "2020-01-01T00:00:00Z"}, nil
	}
	if rec := env.do(http.MethodGet, path, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cached status=%d", rec.Code)
	}
	if source.consumeCalls != 1 {
		t.Fatalf("calls=%d", source.consumeCalls)
	}
}
