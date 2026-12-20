package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

type batchHarness struct {
	mu            sync.Mutex
	now           time.Time
	job           jobs.AdminJob
	nodes         []string
	registrations map[string][]map[string]any
	adds          map[string]int
	legacyAdds    map[string]int
	probes        map[string]int
	capProbes     map[string]int
	capabilities  string
	clusterType   string
	response      string
	moveOnProbe   bool
	samples       []Sample
	server        *httptest.Server
	db            *store.Store
	svc           *Service
	beforeAdd     func()
	lastBody      map[string]any
	lastToken     string
	lastLegacyToken string
}

func newBatchHarness(t *testing.T) *batchHarness {
	t.Helper()
	h := &batchHarness{now: time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC), nodes: []string{"node1", "node2"}, registrations: map[string][]map[string]any{}, adds: map[string]int{}, legacyAdds: map[string]int{}, probes: map[string]int{}, capProbes: map[string]int{}, capabilities: "new", clusterType: "condor", response: "ok"}
	h.job = jobs.AdminJob{ClusterName: "c", ClusterType: "condor", Tag: "t", JobID: "1.0", Owner: "alice", Status: "RUNNING", SubmittedAt: h.now.Add(-time.Hour).Format(time.RFC3339), Nodes: []string{"node1", "node2", "outside"}, Slot: "slot1_2"}
	h.server = httptest.NewServer(http.HandlerFunc(h.serve))
	var err error
	h.db, err = store.Open(filepath.Join(t.TempDir(), "batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	h.svc = New(h.dependencies())
	t.Cleanup(func() { h.svc.Close(); h.server.Close(); h.db.Close() })
	return h
}

func (h *batchHarness) dependencies() Dependencies {
	return Dependencies{RegistryURL: h.server.URL, Store: h.db,
		ClusterTokens: func(string) string { return "tok-admin" },
		Now:           func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now },
		Clusters: func() []jobs.ClusterInfo {
			return []jobs.ClusterInfo{{Name: "c", Type: h.clusterType, Tags: []string{"t"}}}
		},
		Lookup: func(context.Context, string, string, string) (jobs.AdminJob, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.job, nil
		},
		Scheduler: func(context.Context, string, jobs.AdminJobFilter) (jobs.AdminClusterSnapshot, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return jobs.AdminClusterSnapshot{Complete: true, Jobs: []jobs.AdminJob{h.job}}, nil
		},
		ReadSamples: func(context.Context, string, []jobs.AdminJob, time.Time) ([]Sample, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return append([]Sample{}, h.samples...), nil
		},
	}
}

func (h *batchHarness) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/joblens/collection") && h.beforeAdd != nil {
		h.beforeAdd()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/services" {
		services := []any{}
		for _, host := range h.nodes {
			services = append(services, map[string]any{"service_id": host, "host": host, "base_url": h.server.URL + "/" + host, "status": "healthy", "metadata": map[string]any{"cluster_discovery": []any{map[string]any{"name": "c", "type": h.clusterType, "tag": "t"}}}})
		}
		json.NewEncoder(w).Encode(services)
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	host, path := parts[0], parts[1]
	switch path {
	case "joblens/capabilities":
		h.capProbes[host]++
		switch h.capabilities {
		case "new":
			w.Write([]byte(`{"inventory_version":1,"collection_control_version":1,"native_identity_selectors":true}`))
		case "broken":
			http.Error(w, "capabilities unavailable", 503)
		default:
			http.Error(w, "no such route", 404)
		}
	case "joblens/collectors/status":
		w.Write([]byte(`{"status":"ok","collectors":[{"name":"cpumem_collector","scope":"job","period_ms":1000,"state":"idle"}]}`))
	case "joblens/jobs":
		h.probes[host]++
		if h.moveOnProbe {
			h.job.Slot = "slot9_1"
			h.moveOnProbe = false
		}
		list := h.registrations[host]
		if list == nil {
			list = []map[string]any{}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "ok", "jobs": list})
	case "joblens/collection":
		h.adds[host]++
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		h.lastBody = body
		h.lastToken = r.Header.Get("X-JobLens-Token")
		selector, _ := body["selector"].(map[string]any)
		native, _ := selector["JobNativeID"].(string)
		lens, _ := body["collectors"].([]any)
		collectors := make([]string, 0, len(lens))
		for _, c := range lens {
			if name, ok := c.(string); ok {
				collectors = append(collectors, name)
			}
		}
		if h.response != "empty" {
			h.registrations[host] = []map[string]any{{"JobID": 11, "NativeJobID": native, "clusterTag": "t", "subtype": "condor", "sub_attr": map[string]any{"owner": "alice"}, "CollectorNames": collectors}}
		}
		if h.response == "uncertain" {
			http.Error(w, "response lost", 503)
			return
		}
		if h.response == "empty" {
			w.Write([]byte(`{}`))
			return
		}
		w.Write([]byte(`{"status":"accepted","targets":[]}`))
	case "joblens/condor_job":
		h.legacyAdds[host]++
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		h.lastBody = body
		h.lastLegacyToken = r.Header.Get("X-JobLens-Token")
		w.Write([]byte(`{"status":"ok"}`))
	default:
		w.Write([]byte(`{"status":"ok"}`))
	}
}

func TestBatchDispatchesTwoNodesConcurrently(t *testing.T) {
	h := newBatchHarness(t)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	h.beforeAdd = func() {
		started <- struct{}{}
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
	}
	b, err := h.svc.CreateBatch(context.Background(), "admin", h.request())
	if err != nil {
		t.Fatal(err)
	}
	defer close(release)
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatalf("batch %s serialized independent nodes", b.ID)
		}
	}
}

func TestNodeObservationRespectsDeadlineWhileWaitingForLock(t *testing.T) {
	s := New(Dependencies{})
	defer s.Close()
	n := Node{ID: "busy"}
	lock := s.nodeLock(n.ID)
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { s.observeNode(ctx, &n, true); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("observation ignored deadline while waiting for node lock")
	}
	if n.registrationStatus != "unknown" {
		t.Fatalf("busy node accepted stale registration: %+v", n)
	}
}

func TestBatchPreviewProbesEachAgentOnceForFiftyJobs(t *testing.T) {
	h := newBatchHarness(t)
	h.svc.deps.Lookup = func(_ context.Context, _ string, _ string, id string) (jobs.AdminJob, error) {
		j := h.job
		j.JobID = id
		return j, nil
	}
	req := h.request()
	req.Jobs = nil
	for i := 0; i < 50; i++ {
		req.Jobs = append(req.Jobs, JobRequest{Tag: "t", JobID: fmt.Sprintf("%d.0", i+1), SubmittedAt: h.job.SubmittedAt})
	}
	p, err := h.svc.Preview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 150 {
		t.Fatalf("lost job nodes: %d", len(p.Items))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.probes["node1"] != 1 || h.probes["node2"] != 1 {
		t.Fatalf("repeated Agent probes for one preview: %+v", h.probes)
	}
}

func (h *batchHarness) request() BatchRequest {
	return BatchRequest{ClusterName: "c", IdempotencyKey: "test-request-123", Jobs: []JobRequest{{Tag: "t", JobID: "1.0", SubmittedAt: h.job.SubmittedAt}}}
}

func (h *batchHarness) requestFor(j jobs.AdminJob) BatchRequest {
	return BatchRequest{ClusterName: "c", IdempotencyKey: "test-request-123", Jobs: []JobRequest{{Tag: j.Tag, JobID: j.JobID, SubmittedAt: j.SubmittedAt}}}
}

func awaitBatch(t *testing.T, s *Service, id, status string) Batch {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := s.GetBatch(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Status == status {
			return b
		}
		time.Sleep(5 * time.Millisecond)
	}
	b, _ := s.GetBatch(context.Background(), id)
	t.Fatalf("batch never reached %s: %+v", status, b)
	return b
}

func TestBatchWorkerMultiNodeIdempotencyAndPartialSamples(t *testing.T) {
	h := newBatchHarness(t)
	req := h.request()
	b, err := h.svc.CreateBatch(context.Background(), "admin", req)
	if err != nil {
		t.Fatal(err)
	}
	b = awaitBatch(t, h.svc, b.ID, "waiting_samples")
	if len(b.Items) != 3 || b.Items[2].Status != "out_of_scope" {
		t.Fatalf("scope lost: %+v", b)
	}
	again, err := h.svc.CreateBatch(context.Background(), "admin", req)
	if err != nil || again.ID != b.ID {
		t.Fatalf("idempotency: %+v %v", again, err)
	}
	h.mu.Lock()
	if h.adds["node1"] != 1 || h.adds["node2"] != 1 || h.adds["outside"] != 0 {
		t.Fatalf("dispatch counts: %+v", h.adds)
	}
	h.now = h.now.Add(time.Second)
	h.samples = []Sample{{ClusterName: "c", Tag: "t", JobID: "1.0", Host: "node1", Owner: "alice", Collector: "cpumem", At: h.now}}
	h.mu.Unlock()
	h.svc.observeBatches()
	b, _ = h.svc.GetBatch(context.Background(), b.ID)
	if b.Items[0].Status != "sampled" || b.Items[1].Status != "waiting_samples" || b.Status != "waiting_samples" {
		t.Fatalf("partial samples marked whole job complete: %+v", b)
	}
	h.mu.Lock()
	h.now = h.now.Add(31 * time.Second)
	h.samples = append(h.samples, Sample{ClusterName: "c", Tag: "t", JobID: "1.0", Host: "node2", Owner: "alice", Collector: "cpumem", At: h.now})
	h.mu.Unlock()
	h.svc.observeBatches()
	b, _ = h.svc.GetBatch(context.Background(), b.ID)
	if b.Status != "completed" || b.Items[1].Status != "sampled" {
		t.Fatalf("arrival not persisted: %+v", b)
	}
}

func TestBatchRechecksSlotAfterAgentProbe(t *testing.T) {
	h := newBatchHarness(t)
	p, err := h.svc.Preview(context.Background(), h.request())
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.moveOnProbe = true
	h.mu.Unlock()
	item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.adds["node1"] != 0 || item.Status != "failed" {
		t.Fatalf("slot changed during probe yet dispatched: %+v adds=%v", item, h.adds)
	}
}

func TestBatchUncertainAddReadsRegistrationWithoutRetry(t *testing.T) {
	for _, response := range []string{"uncertain", "empty"} {
		t.Run(response, func(t *testing.T) {
			h := newBatchHarness(t)
			h.mu.Lock()
			h.response = response
			h.mu.Unlock()
			p, err := h.svc.Preview(context.Background(), h.request())
			if err != nil {
				t.Fatal(err)
			}
			item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])
			want := "waiting_samples"
			if response == "empty" {
				want = "unknown"
			}
			if item.Status != want {
				t.Fatalf("response=%s: %+v", response, item)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.adds["node1"] != 1 {
				t.Fatalf("add repeated: %v", h.adds)
			}
		})
	}
}

func TestBatchPreflightClearsVanishedRegistration(t *testing.T) {
	h := newBatchHarness(t)
	h.mu.Lock()
	h.registrations["node1"] = []map[string]any{{"JobID": 11, "NativeJobID": "1.0", "clusterTag": "t", "subtype": "condor", "sub_attr": map[string]any{"owner": "alice"}, "CollectorNames": []string{"cpumem_collector"}}}
	h.mu.Unlock()
	p, err := h.svc.Preview(context.Background(), h.request())
	if err != nil {
		t.Fatal(err)
	}
	if p.Items[0].RegisteredAt == "" {
		t.Fatal("fixture is not registered")
	}
	h.mu.Lock()
	delete(h.registrations, "node1")
	h.mu.Unlock()
	item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])
	h.mu.Lock()
	defer h.mu.Unlock()
	if item.Status != "waiting_samples" || h.adds["node1"] != 1 || len(item.Collectors) != 1 {
		t.Fatalf("stale preflight reused: %+v adds=%v", item, h.adds)
	}
}

func persistBatch(t *testing.T, h *batchHarness, b Batch) {
	t.Helper()
	payload, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = h.db.CreateAdminBatch(context.Background(), store.AdminBatchRecord{ID: b.ID, Actor: "admin", IdempotencyKey: b.ID, RequestHash: b.ID, ClusterName: b.ClusterName, Status: b.Status, CreatedAt: h.now, UpdatedAt: h.now, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBatchRestartContinuesObservationWithoutReplayingUnknownWrites(t *testing.T) {
	h := newBatchHarness(t)
	p, err := h.svc.Preview(context.Background(), h.request())
	if err != nil {
		t.Fatal(err)
	}
	p.Items[0].Status = "waiting_samples"
	p.Items[0].RegisteredAt = h.now.Format(time.RFC3339Nano)
	p.Items[1].Status = "dispatching"
	b := Batch{ID: "recover-batch", ClusterName: "c", Status: "running", Items: p.Items}
	persistBatch(t, h, b)
	h.svc.Close()
	h.svc = New(h.dependencies())
	got, err := h.svc.GetBatch(context.Background(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "waiting_samples" || got.Items[1].Status != "interrupted" {
		t.Fatalf("bad restart recovery: %+v", got)
	}
	h.mu.Lock()
	h.now = h.now.Add(time.Second)
	h.samples = []Sample{{ClusterName: "c", Tag: "t", JobID: "1.0", Host: "node1", Owner: "alice", Collector: "cpumem", At: h.now}}
	// 已完成作业离开调度队列，批次仍能查询已保存身份的新样本。
	h.job = jobs.AdminJob{}
	h.mu.Unlock()
	h.svc.observeBatches()
	got, _ = h.svc.GetBatch(context.Background(), b.ID)
	if got.Items[0].Status != "sampled" || got.Status != "interrupted" {
		t.Fatalf("observation lost on restart: %+v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.adds) != 0 {
		t.Fatalf("restart replayed an unknown write: %v", h.adds)
	}
}

func TestBatchSlurmConfirmationRequiresMatchingStep(t *testing.T) {
	h := newBatchHarness(t)
	persistBatch(t, h, Batch{ID: "slurm-batch", ClusterName: "c", Status: "waiting_samples", Items: []BatchItem{{JobID: "42", ClusterType: "slurm", Tag: "t", Owner: "alice", SubmittedAt: h.job.SubmittedAt, Hostname: "node1", NodeID: identity("node1"), StepID: "0", Collectors: []string{"cpumem"}, RegisteredAt: h.now.Format(time.RFC3339Nano), Deadline: h.now.Add(15 * time.Minute).Format(time.RFC3339), Status: "waiting_samples"}}})
	h.svc.ensureWorkers()
	h.mu.Lock()
	h.now = h.now.Add(time.Second)
	h.samples = []Sample{{ClusterName: "c", Tag: "t", JobID: "42", Host: "node1", Step: "1", Owner: "alice", Collector: "cpumem", At: h.now}}
	h.mu.Unlock()
	h.svc.observeBatches()
	b, _ := h.svc.GetBatch(context.Background(), "slurm-batch")
	if b.Items[0].Status != "waiting_samples" {
		t.Fatalf("step1 confirmed step0: %+v", b)
	}
	h.mu.Lock()
	h.samples[0].Step = "0"
	h.mu.Unlock()
	h.svc.observeBatches()
	b, _ = h.svc.GetBatch(context.Background(), "slurm-batch")
	if b.Items[0].Status != "sampled" {
		t.Fatalf("matching step not confirmed: %+v", b)
	}
}

func TestBatchConcurrentRequestsSerializeAtOneAgent(t *testing.T) {
	h := newBatchHarness(t)
	h.mu.Lock()
	h.job.Nodes = []string{"node1"}
	h.mu.Unlock()
	requests := []BatchRequest{h.request(), h.request()}
	requests[1].IdempotencyKey = "test-request-456"
	var wg sync.WaitGroup
	results := make([]Batch, 2)
	errs := make([]error, 2)
	for i := range requests {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = h.svc.CreateBatch(context.Background(), "admin", requests[i])
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
		awaitBatch(t, h.svc, results[i].ID, "waiting_samples")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.adds["node1"] != 1 {
		t.Fatalf("duplicate add race: %v", h.adds)
	}
}
