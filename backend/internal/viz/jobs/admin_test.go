package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
)

func TestQueryAdminClusterUsesConfiguredTagsAndKeepsIdenticalIDs(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	var mu sync.Mutex
	hits := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[{"classad":{"name":"slot1@scheduler-only","state":"Claimed"}}]`))
			return
		}
		tag := strings.TrimPrefix(r.URL.Path, "/v1/jobs/")
		if tag != "a" && tag != "b" && tag != "failed" {
			t.Errorf("queried unconfigured tag=%q", tag)
		}
		if tag == "failed" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"classad": map[string]any{"clusterid": 7, "procid": 0, "owner": "owner-" + tag, "qdate": 1700000000, "jobstatus": 2, "remotehost": "slot1@node-a"}}})
	}))
	defer server.Close()
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: server.URL}}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		rc := condorRC([]string{"b", "a", "failed", "a"})
		rc.Entry.FallbackSchedd = "fallback"
		rc.Entry.GroupScheddMap = map[string]string{"admins": "only-for-group"}
		return rc, nil
	}
	result, err := svc.QueryAdminCluster(context.Background(), "c", AdminJobFilter{})
	if err != nil || result.Complete || len(result.Jobs) != 2 || len(result.Sources) != 3 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if result.Jobs[0].Tag != "a" || result.Jobs[1].Tag != "b" || result.Jobs[0].JobID != "7.0" || result.Jobs[1].JobID != "7.0" || result.Jobs[1].Owner != "owner-b" {
		t.Fatalf("jobs=%+v", result.Jobs)
	}
	for _, source := range result.Sources {
		if source.ClusterName != "c" {
			t.Fatalf("source=%+v", source)
		}
		if source.Tag == "failed" && (source.Complete || source.Status != "error" || source.Error == "") {
			t.Fatalf("failed source=%+v", source)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["/v1/jobs/a"] != 1 || hits["/v1/jobs/b"] != 1 || hits["/v1/jobs/failed"] != 1 {
		t.Fatalf("hits=%v", hits)
	}
}

func TestLookupAdminJobBindsExactTagAndRejectsFallback(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/jobs/b" || r.URL.Query().Get("constraint") != "ClusterId==7 && ProcId==0" {
			t.Errorf("lookup request=%s", r.URL.String())
		}
		_, _ = w.Write([]byte(`[{"classad":{"clusterid":7,"procid":0,"owner":"real-owner","qdate":1700000000,"jobstatus":2,"remotehost":"slot2@real-node"}}]`))
	}))
	defer server.Close()
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: server.URL}}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		rc := condorRC([]string{"a", "b"})
		rc.Entry.FallbackSchedd = "fallback"
		return rc, nil
	}
	job, err := svc.LookupAdminJob(context.Background(), "c", "b", "7.0")
	if err != nil || job.Owner != "real-owner" || job.Tag != "b" || job.Slot != "slot2" || len(job.Nodes) != 1 || job.Nodes[0] != "real-node" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if _, err := svc.LookupAdminJob(context.Background(), "c", "fallback", "7.0"); err == nil || calls != 1 {
		t.Fatalf("fallback err=%v calls=%d", err, calls)
	}
}

func TestQueryAdminClusterDoesNotUseFallbackWhenTagsMissing(t *testing.T) {
	svc := NewService(&config.Config{}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		rc := condorRC(nil)
		rc.Entry.FallbackSchedd = "fallback"
		return rc, nil
	}
	result, err := svc.QueryAdminCluster(context.Background(), "c", AdminJobFilter{})
	if err != nil || result.Complete || len(result.Sources) != 1 || result.Sources[0].Error == "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestAdminClassAdFilterSkipsSlurmWithoutQuerying(t *testing.T) {
	svc := NewService(&config.Config{}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: "slurm", Type: "slurm", Tags: []string{"tag"}}, nil
	}
	result, err := svc.QueryAdminCluster(context.Background(), "slurm", AdminJobFilter{RealGroup: "juno"})
	if err != nil || !result.Complete || len(result.Jobs) != 0 || len(result.Sources) != 1 || result.Sources[0].Status != "not_applicable" {
		t.Fatalf("ClassAd filter must not query Slurm: %+v err=%v", result, err)
	}
}

func TestAdminSlurmSourceRequiresSingletonIncludingHiddenClusters(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(string(rune('0'+count)), func(t *testing.T) {
			metas := []model.ClusterMeta{{Name: "first", Type: "slurm", Tags: []string{"a"}, Enabled: true, Extra: map[string]any{"es_url": "http://unused"}}}
			if count == 2 {
				metas = append(metas, model.ClusterMeta{Name: "hidden", Type: "slurm", Tags: []string{"b"}, Enabled: true, Extra: map[string]any{"es_url": "http://unused"}})
			}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/clusters/scheme" {
					_ = json.NewEncoder(w).Encode(model.ManagementAPIResponse{Clusters: metas})
					return
				}
				calls++
				if strings.HasSuffix(r.URL.Path, "/nodes") {
					_, _ = w.Write([]byte(`{"nodes":[],"errors":[]}`))
				} else {
					_, _ = w.Write([]byte(`{"jobs":[{"job_id":7,"user_name":"alice","submit_time":1700000000,"job_state":["RUNNING"],"nodes":"node-a"}],"errors":[]}`))
				}
			}))
			defer server.Close()
			manager := cluster.NewManager(server.URL, time.Hour)
			if err := manager.InitialFetch(context.Background()); err != nil {
				t.Fatal(err)
			}
			svc := NewService(&config.Config{Viz: config.VizConfig{SlurmBackend: "restd", SlurmRestdBaseURL: server.URL, HiddenClusters: []string{"hidden"}}}, manager, nil)
			result, err := svc.QueryAdminCluster(context.Background(), "first", AdminJobFilter{})
			if err != nil {
				t.Fatal(err)
			}
			_, lookupErr := svc.LookupAdminJob(context.Background(), "first", "a", "7")
			if count == 2 {
				if result.Complete || len(result.Jobs) != 0 || len(result.Sources) != 1 || result.Sources[0].Error == "" || calls != 0 || lookupErr == nil {
					t.Fatalf("result=%+v calls=%d lookupErr=%v", result, calls, lookupErr)
				}
			} else if !result.Complete || len(result.Jobs) != 1 || calls != 3 || lookupErr != nil {
				t.Fatalf("result=%+v calls=%d lookupErr=%v", result, calls, lookupErr)
			}
		})
	}
}
