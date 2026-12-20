// agent_admin_test.go Agent 面管理员令牌（is_admin 快照）的跨属主可见性集成测试。
package vizapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

// TestAgentAdminTokenCrossOwnerLifecycle：管理员令牌可触发采集并读取他人作业；
// 普通令牌对同一作业全链路仍 403。
func TestAgentAdminTokenCrossOwnerLifecycle(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"mine"})})
	admin := env.createAgentTokenAs("ops-admin", []string{"ops"}, 168, true)
	mallory := env.createAgentTokenAs("mallory", []string{"ops"}, 168, false)
	var mu sync.Mutex
	var triggers []string
	env.agent.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: id, Owner: "bob", QueueTime: "2026-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": "bob"}}, nil
	}
	env.agent.monitor.SetCollectTrigger(func(_ context.Context, cluster, tag, id, collectors string) (*model.TriggerCollectionResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		triggers = append(triggers, cluster+":"+tag+":"+id)
		return &model.TriggerCollectionResponse{Status: "success"}, nil
	})
	source := &scopedCycleSource{}
	env.share.relaySource = source
	server := httptest.NewServer(env.engine)
	defer server.Close()
	request := func(method, path, body string, want int) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		payload, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, resp.StatusCode, want, payload)
		}
	}

	request(http.MethodPost, "/api/v2/agent/"+admin+"/collect", `{"cluster_name":"c","job_id":"bjob"}`, http.StatusOK)
	request(http.MethodGet, "/api/v2/agent/"+admin+"/jobs/c/bjob", "", http.StatusOK)
	request(http.MethodPost, "/api/v2/agent/"+mallory+"/collect", `{"cluster_name":"c","job_id":"bjob"}`, http.StatusForbidden)
	request(http.MethodGet, "/api/v2/agent/"+mallory+"/jobs/c/bjob", "", http.StatusForbidden)

	mu.Lock()
	defer mu.Unlock()
	if len(triggers) != 1 || triggers[0] != "c:mine:bjob" {
		t.Fatalf("triggers=%v", triggers)
	}
}

// TestAgentAdminTokenForeignAvailability：管理员令牌查看他人作业 availability 放行。
func TestAgentAdminTokenForeignAvailability(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"t1"})})
	admin := env.createAgentTokenAs("ops-admin", []string{"grp"}, 168, true)
	env.share.availabilityCounter = &fakeAvailabilityCounter{counts: map[string]int{"cpumem": 7}}

	rec := env.do(http.MethodGet, jobPath(admin, "c", "j")+"/availability", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSONBody(t, rec)
	if body["exists"] != true || numberValue(body["count"]) != 7 {
		t.Fatalf("body=%v", body)
	}
}
