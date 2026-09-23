package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

func TestBatchPreflightUsesOnlyRegisteredNodesAndNeverExpandsExistingCollectors(t *testing.T) {
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	job := jobs.AdminJob{ClusterName: "c", ClusterType: "condor", Tag: "t", JobID: "1.0", Owner: "alice", Status: "RUNNING", SubmittedAt: now.Add(-time.Hour).Format(time.RFC3339), Nodes: []string{"node1", "node2"}, Slot: "slot1"}
	var mu sync.Mutex
	adds := 0
	registered := false
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/services":
			json.NewEncoder(w).Encode([]any{map[string]any{"service_id": "a", "host": "node1", "base_url": upstream.URL, "status": "healthy", "metadata": map[string]any{"cluster_discovery": []any{map[string]any{"name": "c", "tag": "t", "type": "condor"}}}}})
		case "/joblens/collectors/status":
			w.Write([]byte(`{"status":"ok","collectors":[{"name":"cpumem_collector","scope":"job","period_ms":1000},{"name":"net_collector","scope":"job","period_ms":1000}]}`))
		case "/joblens/jobs":
			if registered {
				w.Write([]byte(`{"status":"ok","jobs":[{"JobID":10,"NativeJobID":"1.0","clusterTag":"t","sub_attr":{"owner":"alice"},"CollectorNames":["cpumem_collector"]}]}`))
			} else {
				w.Write([]byte(`{"status":"ok","jobs":[]}`))
			}
		case "/joblens/condor_job":
			adds++
			w.Write([]byte(`{"status":"success"}`))
		default:
			w.Write([]byte(`{"status":"ok"}`))
		}
	}))
	defer upstream.Close()
	db, e := store.Open(filepath.Join(t.TempDir(), "admin.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	s := New(Dependencies{RegistryURL: upstream.URL, Store: db, Now: func() time.Time { return now }, Clusters: func() []jobs.ClusterInfo { return []jobs.ClusterInfo{{Name: "c", Type: "condor", Tags: []string{"t"}}} }, Lookup: func(context.Context, string, string, string) (jobs.AdminJob, error) { return job, nil }})
	defer s.Close()
	request := BatchRequest{ClusterName: "c", Jobs: []JobRequest{{Tag: "t", JobID: "1.0", SubmittedAt: job.SubmittedAt}}}
	preview, e := s.Preview(context.Background(), request)
	if e != nil {
		t.Fatal(e)
	}
	if len(preview.Items) != 2 || preview.Items[0].Status != "ready" || preview.Items[1].Status != "out_of_scope" {
		t.Fatalf("wrong preflight: %+v", preview.Items)
	}
	mu.Lock()
	registered = true
	mu.Unlock()
	preview, e = s.Preview(context.Background(), request)
	if e != nil {
		t.Fatal(e)
	}
	if preview.Items[0].Status != "config_mismatch" {
		t.Fatalf("duplicate add would silently expand existing: %+v", preview.Items)
	}
	mu.Lock()
	defer mu.Unlock()
	if adds != 0 {
		t.Fatal("preflight performed mutation")
	}
}

func TestBatchRejectsReusedJobIDBeforeDispatch(t *testing.T) {
	s := New(Dependencies{Lookup: func(context.Context, string, string, string) (jobs.AdminJob, error) {
		return jobs.AdminJob{JobID: "1", Status: "RUNNING", SubmittedAt: "2026-09-23T03:00:00Z", Owner: "bob"}, nil
	}})
	defer s.Close()
	_, e := s.Preview(context.Background(), BatchRequest{ClusterName: "c", Jobs: []JobRequest{{Tag: "t", JobID: "1", SubmittedAt: "2026-09-22T03:00:00Z"}}})
	if e == nil {
		t.Fatal("reused ID was accepted")
	}
}

func TestCondorCollectionPayloadPreservesNativeIdentityWithinCoreKeyRange(t *testing.T) {
	s := New(Dependencies{})
	defer s.Close()
	seen := map[uint64]bool{}
	for _, id := range []string{"11.11", "111.1"} {
		p, err := s.collectionPayload(jobs.AdminJob{ClusterName: "c", ClusterType: "condor", Tag: "t", JobID: id, Owner: "alice", Slot: "slot1_2", SubmittedAt: "2026-09-23T03:00:00Z"}, []string{"cpumem"})
		if err != nil {
			t.Fatal(err)
		}
		key := p["JobID"].(uint64)
		if key == 0 || key > uint64(1<<32-1) || seen[key] {
			t.Fatalf("unsafe core key for %s: %d", id, key)
		}
		seen[key] = true
		if p["slot"] != "slot1_2" || p["sub_attr"].(map[string]any)["owner"] != "alice" {
			t.Fatalf("identity lost: %+v", p)
		}
	}
}
