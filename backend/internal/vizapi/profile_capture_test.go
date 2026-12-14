package vizapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/viz/jobs"
)

func TestOnlineCapture(t *testing.T) {
	const path = "/api/v2/joblens/profiles/capture?cluster=pilot&job_id=525.0&preset=on-cpu&duration_ms=1500"
	const id = "0123456789abcdef0123456789abcdef"
	exec := strings.Repeat("e", 64)
	receipt := map[string]any{"JobID": "1", "id": id, "execution_id": exec, "preset": "on-cpu"}
	var starts, stops atomic.Int32
	var badMeta atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-JobLens-Token") != "node-test" || r.Header.Get("Cookie") != "" {
			t.Error("incorrect upstream credentials")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /joblens/v2/jobs":
			w.Write([]byte(`{"records":[{"JobNativeID":"525.0","JobID":"1","scheduler_type":"condor"}]}`))
		case "GET /joblens/v2/jobs/1":
			json.NewEncoder(w).Encode(map[string]any{"JobID": "1", "JobNativeID": "525.0", "scheduler_type": "condor", "clusterTag": "schedd-a", "clusterName": "pilot", "execution_id": exec, "attributes": map[string]string{"owner": "alice"}})
		case "POST /joblens/v2/captures":
			starts.Add(1)
			var params map[string]any
			if json.NewDecoder(r.Body).Decode(&params) != nil || len(params) != 5 || params["duration_ms"] != float64(1500) || params["JobID"] != "1" || params["execution_id"] != exec || params["preset"] != "on-cpu" || params["request_id"] == "" {
				t.Error("wrong capture target")
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "capture": receipt})
		case "GET /joblens/v2/captures/" + id + "/stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			cid := id
			if badMeta.Load() {
				cid = "other"
			}
			json.NewEncoder(w).Encode(map[string]any{"type": "meta", "version": 1, "after_seq": "0", "capture_id": cid, "capture": receipt})
			w.Write([]byte("{\"type\":\"record\",\"marker\":true}\n"))
		case "DELETE /joblens/v2/captures/" + id:
			stops.Add(1)
			w.Write([]byte(`{"status":"ok"}`))
		default:
			t.Errorf("unexpected node call: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := newMiddlewareEnv(t, "passwd", nil)
	env.cfg.Viz.ProfileAgentURL = ""
	env.cfg.Viz.ProfileTriggerToken = "node-test"
	seen := jobs.JobAccessRequest{}
	RegisterProfileStreamRoutes(env.engine.Group("/api/v2"), ProfileStreamDeps{Config: env.cfg, Auth: env.authStore, Jobs: &fakeAuthorizer{seen: &seen}})
	c := env.newClient()
	_, csrf := env.sessionCookie(c, auth.User{Username: "alice", IsAdmin: true, Permissions: []string{"joblens:user"}})
	h := map[string]string{"X-CSRF-Token": csrf}
	requireStatus(t, c.request("POST", path, nil, h), 503)
	env.cfg.Viz.ProfileAgentURL = srv.URL
	requireStatus(t, c.request("POST", path, nil, nil), 403)
	requireStatus(t, c.request("POST", path+"&preset=file-io", nil, h), 400)
	requireStatus(t, c.request("POST", strings.Replace(path, "on-cpu", "arbitrary", 1), nil, h), 400)
	if starts.Load() != 0 {
		t.Fatal("invalid request started a probe")
	}
	rec := c.request("POST", path, nil, h)
	requireStatus(t, rec, 200)
	if seen.IsAdmin || !strings.Contains(rec.Body.String(), "marker") || rec.Header().Get("X-JobLens-Capture-Id") != id || stops.Load() != 1 {
		t.Fatal("expected owner authorization, follow and cleanup")
	}
	badMeta.Store(true)
	rec = c.request("POST", path, nil, h)
	requireStatus(t, rec, 502)
	if strings.Contains(rec.Body.String(), "marker") || stops.Load() != 2 {
		t.Fatal("mismatched stream leaked or capture not stopped")
	}
}
