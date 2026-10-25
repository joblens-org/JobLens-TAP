package vizapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/admin"
	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/viz/jobs"
)

// 通过真实认证路由、异步执行器、SQLite 和 ES 客户端验证完整批次链路；外部服务使用 HTTP 夹具。
func TestAdminBatchEndToEndMultiNodeWithElasticsearch(t *testing.T) {
	env := newMiddlewareEnv(t, "passwd", nil)
	var mu sync.Mutex
	adds := map[string]int{}
	registrations := map[string]map[string]any{}
	sampledHosts := []string{}
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `{"version":{"number":"8.17.0"}}`)
			return
		case "/api/clusters/scheme":
			json.NewEncoder(w).Encode(map[string]any{"clusters": []any{map[string]any{"cluster_name": "c", "cluster_type": "condor", "tags": []string{"t"}, "enabled": true, "extra": map[string]any{"es_url": upstream.URL}}}, "total": 1})
			return
		case "/services":
			services := []any{}
			for _, host := range []string{"node1", "node2"} {
				services = append(services, map[string]any{"service_id": host, "host": host, "base_url": upstream.URL + "/" + host, "status": "healthy", "metadata": map[string]any{"cluster_discovery": []any{map[string]any{"type": "condor", "tag": "t", "name": "c"}}}})
			}
			json.NewEncoder(w).Encode(services)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/_search") {
			buckets := []any{}
			if strings.Contains(r.URL.Path, "cpumem_collector_") {
				for _, host := range sampledHosts {
					buckets = append(buckets, map[string]any{"key": map[string]any{"tag": "t", "job": "1.0", "host": host, "step": nil}, "doc_count": 1, "latest": map[string]any{"hits": map[string]any{"hits": []any{map[string]any{"_source": map[string]any{"@timestamp": time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), "hostname": host, "job_info": map[string]any{"NativeJobID": "1.0", "cluster_name": "c", "clusterTag": "t", "sub_attr": map[string]any{"owner": "alice"}}, "data": map[string]any{"summary": map[string]any{"cpuPercent": 100, "mem_rss_kb": 1024}}}}}}}})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"timed_out": false, "_shards": map[string]any{"failed": 0}, "hits": map[string]any{"hits": []any{}}, "aggregations": map[string]any{"instances": map[string]any{"buckets": buckets}}})
			return
		}
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		host, path := parts[0], parts[1]
		switch path {
		case "joblens/collectors/status":
			fmt.Fprint(w, `{"status":"ok","collectors":[{"name":"cpumem_collector","scope":"job","period_ms":1000,"state":"idle"}]}`)
		case "joblens/capabilities":
			fmt.Fprint(w, `{"inventory_version":1,"collection_control_version":1,"native_identity_selectors":true}`)
		case "joblens/jobs":
			list := []any{}
			if registration := registrations[host]; registration != nil {
				list = append(list, registration)
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "jobs": list})
		case "joblens/collection":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			selector, _ := body["selector"].(map[string]any)
			// 端到端链路只允许原生选择器，命名空间与原生 ID 必须原样到达 Agent。
			if selector["native_job_id"] != "1.0" || selector["cluster_name"] != "c" || selector["cluster_tag"] != "t" {
				t.Errorf("native selector lost: %+v", body)
			}
			if _, ok := body["JobID"]; ok {
				t.Errorf("fabricated internal ID dispatched: %+v", body)
			}
			adds[host]++
			registrations[host] = map[string]any{"JobID": 11, "NativeJobID": "1.0", "clusterTag": "t", "subtype": "condor", "sub_attr": map[string]any{"owner": "alice"}, "CollectorNames": body["collectors"]}
			fmt.Fprint(w, `{"status":"accepted"}`)
		default:
			fmt.Fprint(w, `{"status":"ok"}`)
		}
	}))
	defer upstream.Close()
	manager := cluster.NewManager(upstream.URL, time.Hour)
	job := jobs.AdminJob{ClusterName: "c", ClusterType: "condor", Tag: "t", JobID: "1.0", Owner: "alice", Status: "RUNNING", SubmittedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), Nodes: []string{"node1", "node2", "outside"}, Slot: "slot1_2"}
	svc := admin.New(admin.Dependencies{RegistryURL: upstream.URL, Store: env.store,
		Clusters:    func() []jobs.ClusterInfo { return []jobs.ClusterInfo{{Name: "c", Type: "condor", Tags: []string{"t"}}} },
		Lookup:      func(context.Context, string, string, string) (jobs.AdminJob, error) { return job, nil },
		ReadSamples: admin.NewSampleReader(env.cfg, repository.NewClientManager(manager), manager),
	})
	defer svc.Close()
	RegisterAdminRoutes(env.engine.Group("/api/v2/joblens/admin"), AdminDeps{Service: svc, Config: env.cfg, Auth: env.authStore, Store: env.store})
	client := env.newClient()
	env.sessionCookie(client, auth.User{Username: "operator", IsAdmin: true})
	headers := map[string]string{"X-CSRF-Token": fetchCSRF(t, client)}
	request := map[string]any{"cluster_name": "c", "jobs": []any{map[string]any{"tag": "t", "job_id": "1.0", "submitted_at": job.SubmittedAt}}, "idempotency_key": "traceable-multinode-batch"}
	base := "/api/v2/joblens/admin/collection-batches"
	rec := client.request(http.MethodPost, base+"/preview", request, headers)
	requireStatus(t, rec, http.StatusOK)
	mu.Lock()
	if len(adds) != 0 {
		t.Fatal("preview performed a write")
	}
	mu.Unlock()
	rec = client.request(http.MethodPost, base, request, headers)
	requireStatus(t, rec, http.StatusAccepted)
	var envelope struct {
		Data admin.Batch `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	id := envelope.Data.ID
	if id == "" {
		t.Fatalf("missing batch ID: %s", rec.Body.String())
	}
	read := func() admin.Batch {
		rec := client.request(http.MethodGet, base+"/"+id, nil, nil)
		requireStatus(t, rec, http.StatusOK)
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	wait := func(condition func(admin.Batch) bool) admin.Batch {
		until := time.Now().Add(25 * time.Second)
		for time.Now().Before(until) {
			b := read()
			if condition(b) {
				return b
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("batch transition timed out: %+v", read())
		return admin.Batch{}
	}
	b := wait(func(b admin.Batch) bool { return b.Status == "waiting_samples" })
	if len(b.Items) != 3 || b.Items[2].Status != "out_of_scope" {
		t.Fatalf("scope lost: %+v", b)
	}
	t.Logf("batch=%s actor=%s: node1+node2 registered, outside skipped", id, b.Actor)
	mu.Lock()
	sampledHosts = []string{"node1"}
	mu.Unlock()
	b = wait(func(b admin.Batch) bool { return b.Items[0].Status == "sampled" })
	if b.Items[1].Status != "waiting_samples" || b.Status != "waiting_samples" {
		t.Fatalf("partial evidence completed whole batch: %+v", b)
	}
	t.Logf("batch=%s: Elasticsearch confirmed node1; node2 still waiting", id)
	mu.Lock()
	sampledHosts = []string{"node1", "node2"}
	mu.Unlock()
	b = wait(func(b admin.Batch) bool { return b.Status == "completed" })
	if b.Items[1].Status != "sampled" {
		t.Fatalf("second node not sampled: %+v", b)
	}
	rec = client.request(http.MethodPost, base, request, headers)
	requireStatus(t, rec, http.StatusAccepted)
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || envelope.Data.ID != id {
		t.Fatal("idempotent retry changed batch")
	}
	stored, err := env.store.GetAdminBatch(context.Background(), id)
	if err != nil || stored == nil || stored.Actor != "operator" || stored.Status != "completed" {
		t.Fatalf("durable trace missing: %+v %v", stored, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if adds["node1"] != 1 || adds["node2"] != 1 || adds["outside"] != 0 {
		t.Fatalf("unexpected writes: %v", adds)
	}
	t.Logf("batch=%s completed: persisted actor, per-node sample timestamps and idempotent retry; adds=%v", id, adds)
}
