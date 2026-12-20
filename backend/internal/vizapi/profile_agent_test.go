package vizapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

type attemptAuthorizer struct {
	fakeAuthorizer
	starts atomic.Int64
}

func (a *attemptAuthorizer) AuthorizeProfileAttempt(_ context.Context, r jobs.JobAccessRequest) (string, scheduler.CondorAttempt, error) {
	if r.IsAdmin || r.Username != "alice" {
		return "", scheduler.CondorAttempt{}, jobs.ErrJobNotVisible
	}
	return "schedd-a", scheduler.CondorAttempt{GlobalID: "schedd-a#525.0#77", Starts: a.starts.Load(), StartedAt: 99, RemoteHost: "slot1@node"}, nil
}

func TestProfileMCPAgentTokenBinding(t *testing.T) {
	authz := &attemptAuthorizer{}
	var starts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-JobLens-Token") != "node-test" {
			t.Error("wrong node credential")
		}
		switch r.URL.Path {
		case "/joblens/v2/jobs":
			w.Write([]byte(`{"records":[{"JobNativeID":"525.0","JobID":"1","scheduler_type":"condor"}]}`))
		case "/joblens/v2/jobs/1":
			json.NewEncoder(w).Encode(map[string]any{"JobID": "1", "JobNativeID": "525.0", "state": "active", "clusterName": "pilot", "scheduler_type": "condor", "clusterTag": "schedd-a", "execution_id": strings.Repeat("e", 64), "attributes": map[string]string{"owner": "alice"}, "attempt_witness": map[string]any{"global_job_id": "schedd-a#525.0#77", "num_job_starts": authz.starts.Load(), "job_current_start_date": 99, "remote_host": "slot1@node"}})
		case "/joblens/v2/captures/presets":
			w.Write([]byte(`{"status":"ok","presets":["on-cpu","unknown"]}`))
		case "/joblens/v2/captures/capabilities":
			w.Write([]byte(`{"status":"ok","protocol_version":1,"capture_protocol_version":1,"limits":{"max_active":4,"max_slots":16,"max_records":64,"max_record_bytes":65536,"retention_seconds":300},"follow_supported":true,"follow_max_readers":2}`))
		default:
			starts.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := newMiddlewareEnv(t, "passwd", nil)
	env.cfg.Viz.ProfileAgentURL = srv.URL
	env.cfg.Viz.ProfileTriggerToken = "node-test"
	RegisterProfileStreamRoutes(env.engine.Group("/api/v2"), ProfileStreamDeps{Config: env.cfg, Auth: env.authStore, Store: env.store, Jobs: authz})
	owner := env.newClient()
	env.sessionCookie(owner, auth.User{Username: "alice", Permissions: []string{"joblens:user"}})
	const endpoint = "/api/v2/joblens/mcp"
	form := map[string]any{"cluster": "pilot", "job_id": "525.0"}
	requireStatus(t, owner.request("POST", endpoint, form, nil), 401)
	requireStatus(t, owner.request("POST", "/api/v2/joblens/mcp-grants", form, nil), 404)
	issue := func(name string) string {
		row, err := env.store.UpsertAgentToken(context.Background(), name, []string{"research"}, 1, true)
		if err != nil {
			t.Fatal(err)
		}
		return row.Token
	}
	token, another := issue("alice"), issue("bob")
	call := func(token string, tool string, args any, code int) map[string]any {
		rec := env.newClient().request("POST", endpoint, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}}, map[string]string{"Authorization": "Bearer " + token, "Accept": "application/json, text/event-stream"})
		requireStatus(t, rec, code)
		if code != 200 {
			return nil
		}
		result, ok := decodeJSONBody(t, rec)["result"].(map[string]any)
		if !ok {
			t.Fatalf("tool response: %s", rec.Body.String())
		}
		return result
	}
	result := call(token, "attach_job", form, 200)
	fields, ok := result["structuredContent"].(map[string]any)
	if !ok || fields["attach_id"] == nil {
		t.Fatalf("attach: %#v", result)
	}
	args := map[string]any{"attach_id": fields["attach_id"]}
	if call(another, "list_profile_capabilities", args, 200)["isError"] != true {
		t.Fatal("cross-user attachment accepted")
	}
	res := call(token, "list_profile_capabilities", args, 200)
	if !strings.Contains(toJSONForProfileTest(res), "on-cpu") || strings.Contains(toJSONForProfileTest(res), "unknown") {
		t.Fatalf("presets: %v", res)
	}
	authz.starts.Store(1)
	if call(token, "list_profile_capabilities", args, 200)["isError"] != true {
		t.Fatal("old attachment followed requeue")
	}
	fresh := call(token, "attach_job", form, 200)["structuredContent"].(map[string]any)
	if fresh["attach_id"] == fields["attach_id"] {
		t.Fatal("reattach reused the old execution")
	}
	rotated := issue("alice")
	if call(rotated, "list_profile_capabilities", map[string]any{"attach_id": fresh["attach_id"]}, 200)["isError"] != true {
		t.Fatal("rotated token inherited old handle")
	}
	if err := env.store.RevokeAgentToken(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
	call(rotated, "attach_job", form, 401)
	call(token, "attach_job", form, 401)
	if starts.Load() != 0 {
		t.Fatal("discovery started a capture")
	}
}
func toJSONForProfileTest(v any) string { b, _ := json.Marshal(v); return string(b) }
