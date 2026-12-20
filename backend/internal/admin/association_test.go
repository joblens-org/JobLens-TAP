package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/viz/jobs"
)

func registryFixture(t *testing.T, raw string) []registryService {
	t.Helper()
	var services []registryService
	if err := json.Unmarshal([]byte(raw), &services); err != nil {
		t.Fatal(err)
	}
	return services
}

func TestHostIndexRequiresExactQualifiedName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		nodes []Node
		host  string
		want  int
	}{
		{"different domain", []Node{{Hostname: "node.a.example"}}, "node.b.example", -1},
		{"qualified cannot resolve short", []Node{{Hostname: "node"}}, "node.a.example", -1},
		{"unique short", []Node{{Hostname: "node.a.example"}}, "NODE", 0},
		{"short exact still ambiguous", []Node{{Hostname: "node"}, {Hostname: "node.a.example"}}, "node", -1},
		{"ambiguous short", []Node{{Hostname: "node.a.example"}, {Hostname: "node.b.example"}}, "node", -1},
		{"qualified exact", []Node{{Hostname: "node.a.example"}, {Hostname: "node.b.example"}}, "NODE.B.EXAMPLE.", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostIndex(tc.nodes, tc.host); got != tc.want {
				t.Fatalf("host match=%d want=%d", got, tc.want)
			}
		})
	}
}

func TestRegistryMembershipRequiresUniqueTypeAndTag(t *testing.T) {
	services := registryFixture(t, `[{"service_id":"a","host":"node","base_url":"http://agent","status":"healthy","metadata":{"cluster_discovery":[{"name":"slurm-c","tag":"shared","type":"condor"}]}}]`)
	svc := New(Dependencies{Clusters: func() []jobs.ClusterInfo {
		return []jobs.ClusterInfo{{Name: "condor-c", Type: "condor", Tags: []string{"shared"}}, {Name: "slurm-c", Type: "slurm", Tags: []string{"shared"}}}
	}})
	defer svc.Close()
	nodes := svc.registryNodes(services)
	if len(nodes) != 1 || len(nodes[0].ClusterNames) != 1 || nodes[0].ClusterNames[0] != "condor-c" {
		t.Fatalf("cross-type membership: %+v", nodes)
	}
	svc.deps.Clusters = func() []jobs.ClusterInfo {
		return []jobs.ClusterInfo{{Name: "condor-c", Type: "condor", Tags: []string{"shared"}}, {Name: "other", Type: "condor", Tags: []string{"shared"}}}
	}
	nodes = svc.registryNodes(services)
	if len(nodes[0].ClusterNames) != 0 {
		t.Fatalf("ambiguous tag assigned: %+v", nodes[0])
	}
}

func slurmAssociationFixture(t *testing.T) (*Service, Overview) {
	t.Helper()
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	svc := New(Dependencies{Now: func() time.Time { return now }, Clusters: func() []jobs.ClusterInfo { return []jobs.ClusterInfo{{Name: "c", Type: "slurm", Tags: []string{"t"}}} }})
	t.Cleanup(svc.Close)
	nodes := svc.registryNodes(registryFixture(t, `[{"service_id":"a","host":"node","base_url":"http://agent","status":"healthy","metadata":{"cluster_discovery":[{"name":"c","tag":"t","type":"slurm"}]}}]`))
	nodes[0].registrationStatus = "ok"
	nodes[0].Diagnostics.Collectors = Diagnostic{Status: "ok", Data: map[string]any{"collectors": []any{map[string]any{"name": "cpumem_collector", "scope": "job", "period_ms": float64(5000)}}}}
	nodes[0].registrations = []map[string]any{
		{"JobID": float64(101), "NativeJobID": "42", "clusterTag": "t", "sub_attr": map[string]any{"user": "alice", "step_id": float64(1)}, "CollectorNames": []string{"cpumem_collector"}},
		{"JobID": float64(102), "NativeJobID": "42", "clusterTag": "t", "sub_attr": map[string]any{"user": "alice", "step_id": float64(2)}, "CollectorNames": []string{"cpumem_collector"}},
	}
	job := jobs.AdminJob{ClusterName: "c", ClusterType: "slurm", Tag: "t", JobID: "42", Owner: "alice", Status: "RUNNING", SubmittedAt: now.Add(-time.Hour).Format(time.RFC3339), Nodes: []string{"node"}}
	return svc, Overview{Nodes: nodes, Jobs: []Job{{AdminJob: job}}, Sources: []jobs.AdminSource{{ClusterName: "c", Tag: "samples", Complete: true, Status: "ok"}}}
}

func TestAssociationKeepsStepCoverageSeparate(t *testing.T) {
	svc, o := slurmAssociationFixture(t)
	svc.associate(&o, []Sample{{ClusterName: "c", Tag: "t", JobID: "42", Host: "node", Step: "1", Collector: "cpumem", At: svc.now(), PeriodMS: 5000}})
	ref := o.Jobs[0].NodeRefs[0]
	if ref.Collectors["cpumem"].SampleStatus == "fresh" {
		t.Fatal("one fresh step falsely confirms every registered step")
	}
	raw, _ := json.Marshal(ref)
	var wire map[string]any
	json.Unmarshal(raw, &wire)
	steps, ok := wire["steps"].([]any)
	if !ok || len(steps) != 2 {
		t.Fatalf("lost individual steps: %s", raw)
	}
	first := steps[0].(map[string]any)
	second := steps[1].(map[string]any)
	if first["step_id"] != "1" || second["step_id"] != "2" {
		t.Fatalf("unstable step identity: %s", raw)
	}
	if first["collectors"].(map[string]any)["cpumem"].(map[string]any)["sample_status"] != "fresh" || second["collectors"].(map[string]any)["cpumem"].(map[string]any)["sample_status"] != "no_samples" {
		t.Fatalf("step evidence: %s", raw)
	}
	if got := summarize(o.Nodes, o.Jobs, true); got.SampledInstances != 0 {
		t.Fatalf("partial steps counted covered: %+v", got)
	}
}

func TestUnknownSlurmStepCannotConfirmRegistration(t *testing.T) {
	svc, o := slurmAssociationFixture(t)
	delete(o.Nodes[0].registrations[0]["sub_attr"].(map[string]any), "step_id")
	o.Nodes[0].registrations = o.Nodes[0].registrations[:1]
	_, ambiguous := matchingRegistrations(o.Nodes[0], o.Jobs[0].AdminJob)
	if !ambiguous {
		t.Fatal("registration without explicit step treated as confirmed")
	}
	svc.associate(&o, nil)
	if o.Jobs[0].NodeRefs[0].Collectors["cpumem"].Registration != "unknown" {
		t.Fatal("unknown step registration displayed as confirmed")
	}
}

func TestFailedSampleSourceIsUnknown(t *testing.T) {
	svc, o := slurmAssociationFixture(t)
	o.Sources[0].Complete = false
	o.Sources[0].Status = "partial"
	svc.associate(&o, nil)
	if got := o.Jobs[0].NodeRefs[0].Collectors["cpumem"].SampleStatus; got != "unknown" {
		t.Fatalf("failed query became %s", got)
	}
}

func TestSummaryKeepsInstalledAndSystemMemorySeparate(t *testing.T) {
	installed, system := int64(128), int64(120)
	got := summarize([]Node{{Hardware: Hardware{MemoryBytes: &installed, SystemMemoryBytes: &system}}}, nil, true)
	raw, _ := json.Marshal(got)
	var wire map[string]any
	json.Unmarshal(raw, &wire)
	if wire["memory_bytes"] != float64(128) || wire["system_memory_bytes"] != float64(120) {
		t.Fatalf("memory capacities conflated or omitted: %s", raw)
	}
}

type associationTransport func(*http.Request) (*http.Response, error)

func (f associationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func associationResponse(raw string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw))}
}

func TestNamespaceRouteAndObservationCacheUseSelectedEndpoint(t *testing.T) {
	calls := map[string]int{}
	var missingToken []string
	svc := New(Dependencies{Clusters: func() []jobs.ClusterInfo {
		return []jobs.ClusterInfo{{Name: "condor", Type: "condor", Tags: []string{"shared"}}, {Name: "slurm", Type: "slurm", Tags: []string{"shared"}}}
	}, ClusterTokens: func(string) string { return "tok-admin" }, HTTPClient: &http.Client{Transport: associationTransport(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("X-JobLens-Token"); got != "tok-admin" {
			missingToken = append(missingToken, r.URL.Host+r.URL.Path)
		}
		if r.URL.Path == "/joblens/jobs" {
			calls[r.URL.Host]++
			return associationResponse(`{"status":"ok","jobs":[{"NativeJobID":"` + r.URL.Host + `"}]}`), nil
		}
		return associationResponse(`{"status":"ok"}`), nil
	})}})
	defer svc.Close()
	services := registryFixture(t, `[
 {"service_id":"a","host":"node","base_url":"http://condor-agent","status":"healthy","metadata":{"cluster_discovery":[{"type":"condor","tag":"shared"}]}},
 {"service_id":"b","host":"node","base_url":"http://slurm-unhealthy","status":"unhealthy","metadata":{"cluster_discovery":[{"type":"slurm","tag":"shared"}]}},
 {"service_id":"c","host":"node","base_url":"http://slurm-agent","status":"healthy","metadata":{"cluster_discovery":[{"type":"slurm","tag":"shared"}]}}
 ]`)
	nodes := svc.registryNodes(services)
	condor, ok := nodeForJob(nodes[0], jobs.AdminJob{ClusterName: "condor", ClusterType: "condor", Tag: "shared"})
	if !ok {
		t.Fatal("missing Condor endpoint")
	}
	svc.observeNode(context.Background(), &condor, false)
	nodes[0].registrations = condor.registrations
	nodes[0].registrationStatus = condor.registrationStatus
	slurm, ok := nodeForJob(nodes[0], jobs.AdminJob{ClusterName: "slurm", ClusterType: "slurm", Tag: "shared"})
	if !ok || serviceURL(slurm, "") != "http://slurm-agent" {
		t.Fatalf("wrong namespace route: %+v", slurm)
	}
	if slurm.registrationStatus != "unknown" || len(slurm.registrations) != 0 {
		t.Fatal("old endpoint evidence survived route change")
	}
	svc.observeNode(context.Background(), &slurm, false)
	if len(slurm.registrations) != 1 || slurm.registrations[0]["NativeJobID"] != "slurm-agent" || calls["slurm-agent"] != 1 || calls["condor-agent"] != 1 {
		t.Fatalf("cross-endpoint cache leakage: %+v calls=%v", slurm.registrations, calls)
	}
	if len(missingToken) != 0 {
		t.Fatalf("diagnostic/registry requests missing X-JobLens-Token: %v", missingToken)
	}
	if _, ok := nodeForJob(nodes[0], jobs.AdminJob{ClusterName: "other", ClusterType: "slurm", Tag: "shared"}); ok {
		t.Fatal("foreign managed namespace routed")
	}
}

func TestSelectedOverviewKeepsRegisteredHostInScopeWithoutNamespace(t *testing.T) {
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	svc := New(Dependencies{RegistryURL: "http://registry", Now: func() time.Time { return now }, Clusters: func() []jobs.ClusterInfo { return []jobs.ClusterInfo{{Name: "c", Type: "condor", Tags: []string{"t"}}} }, Scheduler: func(context.Context, string, jobs.AdminJobFilter) (jobs.AdminClusterSnapshot, error) {
		return jobs.AdminClusterSnapshot{Complete: true, Jobs: []jobs.AdminJob{{ClusterName: "c", ClusterType: "condor", Tag: "t", JobID: "1.0", Owner: "alice", Status: "RUNNING", SubmittedAt: now.Add(-time.Hour).Format(time.RFC3339), Nodes: []string{"node"}}}}, nil
	}, HTTPClient: &http.Client{Transport: associationTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/services" {
			return associationResponse(`[{"service_id":"a","host":"node","base_url":"http://agent","status":"healthy"}]`), nil
		}
		if r.URL.Path == "/joblens/jobs" {
			return associationResponse(`{"status":"ok","jobs":[]}`), nil
		}
		return associationResponse(`{"status":"ok"}`), nil
	})}})
	defer svc.Close()
	overview, err := svc.Overview(context.Background(), "c", jobs.AdminJobFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(overview.Nodes) != 1 || len(overview.Jobs) != 1 || !overview.Jobs[0].NodeRefs[0].InScope {
		t.Fatalf("registered host disappeared: %+v", overview)
	}
	if len(overview.Nodes[0].ClusterNames) != 0 || overview.Jobs[0].BatchEligible || overview.Jobs[0].NodeRefs[0].Collectors["cpumem"].Registration != "unknown" {
		t.Fatalf("unverified namespace confirmed: %+v", overview)
	}
}

func TestOverviewCachesInventoryAndErrorsForOneHour(t *testing.T) {
	for _, tc := range []struct{ name, initial, want string }{{"valid snapshot", `{"nodes":[{"hostname":"node","cpu_model":"original"}]}`, "original"}, {"parse failure", `{invalid`, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inventory.json")
			if err := os.WriteFile(path, []byte(tc.initial), 0600); err != nil {
				t.Fatal(err)
			}
			start := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC).Unix()
			var seconds atomic.Int64
			seconds.Store(start)
			svc := New(Dependencies{InventoryPath: path, RegistryURL: "http://registry", Now: func() time.Time { return time.Unix(seconds.Load(), 0) }, HTTPClient: &http.Client{Transport: associationTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/services" {
					return associationResponse(`[{"service_id":"a","host":"node","base_url":"http://agent","status":"healthy"}]`), nil
				}
				if r.URL.Path == "/joblens/jobs" {
					return associationResponse(`{"status":"ok","jobs":[]}`), nil
				}
				return associationResponse(`{"status":"ok"}`), nil
			})}})
			defer svc.Close()
			first, err := svc.Overview(context.Background(), "", jobs.AdminJobFilter{})
			if err != nil || len(first.Nodes) != 1 || first.Nodes[0].Hardware.CPUModel != tc.want {
				t.Fatalf("initial=%+v err=%v", first, err)
			}
			if err := os.WriteFile(path, []byte(`{"nodes":[{"hostname":"node","cpu_model":"replacement"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			seconds.Store(start + 31)
			cached, err := svc.Overview(context.Background(), "", jobs.AdminJobFilter{})
			if err != nil || cached.Nodes[0].Hardware.CPUModel != tc.want {
				t.Fatalf("inventory/error reloaded before TTL: %+v err=%v", cached, err)
			}
			seconds.Store(start + 3601)
			fresh, err := svc.Overview(context.Background(), "", jobs.AdminJobFilter{})
			if err != nil || fresh.Nodes[0].Hardware.CPUModel != "replacement" {
				t.Fatalf("inventory not refreshed after TTL: %+v err=%v", fresh, err)
			}
		})
	}
}
