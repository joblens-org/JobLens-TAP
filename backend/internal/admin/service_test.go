package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joblens/tap/internal/viz/jobs"
)

func TestOverviewUsesOnlyRegistryNodesAndDeduplicatesCapacity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(path, []byte(`{"nodes":[{"hostname":"node1","cpu_model":"CPU","physical_cores":32,"memory_bytes":137438953472},{"hostname":"storage-only","cpu_model":"CPU","physical_cores":128,"memory_bytes":549755813888}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/services" {
			json.NewEncoder(w).Encode([]any{
				map[string]any{"service_id": "a", "host": "NODE1", "base_url": upstream.URL, "status": "unhealthy", "metadata": map[string]any{"cluster_discovery": []any{map[string]any{"name": "c", "tag": "t", "type": "condor"}}}},
				map[string]any{"service_id": "b", "host": "node1", "base_url": upstream.URL, "status": "healthy"},
			})
			return
		}
		if r.URL.Path == "/joblens/jobs" {
			w.Write([]byte(`{"status":"ok","jobs":[]}`))
			return
		}
		if r.URL.Path == "/joblens/collectors/status" {
			w.Write([]byte(`{"status":"ok","collectors":[{"name":"cpumem_collector","scope":"job","period_ms":1000,"state":"idle","has_error":false}]}`))
			return
		}
		http.Error(w, "unavailable", 503)
	}))
	defer upstream.Close()
	svc := New(Dependencies{RegistryURL: upstream.URL, InventoryPath: path, Clusters: func() []jobs.ClusterInfo { return []jobs.ClusterInfo{{Name: "c", Type: "condor", Tags: []string{"t"}}} }, Scheduler: func(context.Context, string, jobs.AdminJobFilter) (jobs.AdminClusterSnapshot, error) {
		return jobs.AdminClusterSnapshot{Complete: true, Jobs: []jobs.AdminJob{{ClusterName: "c", ClusterType: "condor", Tag: "t", JobID: "1.0", Owner: "alice", Status: "RUNNING", SubmittedAt: "2026-09-23 10:00:00", Nodes: []string{"node1", "not-deployed"}}}}, nil
	}, Now: func() time.Time { return time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC) }})
	defer svc.Close()
	got, err := svc.Overview(context.Background(), "", jobs.AdminJobFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Nodes) != 1 || got.Summary.RegisteredNodes != 1 {
		t.Fatalf("registry-only nodes: %+v", got.Nodes)
	}
	if got.Summary.MemoryBytes == nil || *got.Summary.MemoryBytes != 137438953472 || got.Summary.PhysicalCores == nil || *got.Summary.PhysicalCores != 32 {
		t.Fatalf("duplicate services or inventory-only equipment inflated resources: %+v", got.Summary)
	}
	if len(got.Jobs) != 1 || len(got.Jobs[0].NodeRefs) != 2 || got.Jobs[0].NodeRefs[1].InScope {
		t.Fatalf("lost out-of-scope instance: %+v", got.Jobs)
	}
	node, _, e := svc.Node(context.Background(), got.Nodes[0].ID, jobs.AdminJobFilter{})
	if e != nil {
		t.Fatal(e)
	}
	if node.Diagnostics.Collectors.Status != "ok" {
		t.Fatalf("idle collector treated as fault: %+v", node.Diagnostics)
	}
}

func TestMetricsDoNotSumCumulativeIOOrInventMissingValues(t *testing.T) {
	m := metricsFromSample("new_io_usage", map[string]any{"job_total": map[string]any{"rchar": float64(999999)}})
	if m.IOBytesPerSecond != nil {
		t.Fatal("cumulative IO treated as throughput")
	}
	m = metricsFromSample("cpumem", map[string]any{"processes": []any{map[string]any{"cpuPercent": float64(150), "mem_rss_kb": float64(10)}, map[string]any{"cpuPercent": float64(50), "mem_rss_kb": float64(20)}}})
	if m.CPUCores == nil || *m.CPUCores != 2 || m.RSSBytes == nil || *m.RSSBytes != 30720 {
		t.Fatalf("bad process aggregation: %+v", m)
	}
}
