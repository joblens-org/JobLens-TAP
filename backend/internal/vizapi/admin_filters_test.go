package vizapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/admin"
	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/viz/jobs"
)

func TestAdminClassAdFiltersReachCondorSamplesAndSeparateCachedResults(t *testing.T) {
	var reads atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services" || r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if r.URL.Path != "/v1/jobs/scheduler-a" {
			t.Errorf("ClassAd group changed scheduler routing: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		ids := []int{}
		switch r.URL.Query().Get("constraint") {
		case "true":
			ids = []int{1, 2, 3}
		case `strcmp(HepJob_JobType, "sim") == 0`:
			ids = []int{1, 2}
		case `strcmp(HepJob_JobType, "sim") == 0 && strcmp(HepJob_RealGroup, "juno") == 0`:
			ids = []int{1}
		case `strcmp(HepJob_RealGroup, "other") == 0`:
			ids = []int{2}
		default:
			t.Errorf("unexpected constraint: %s", r.URL.Query().Get("constraint"))
		}
		ads := []any{}
		for _, id := range ids {
			group, kind := "juno", "sim"
			if id == 2 {
				group = "other"
			}
			if id == 3 {
				kind = "analysis"
			}
			ads = append(ads, map[string]any{"classad": map[string]any{"clusterid": id, "procid": 0, "owner": "alice", "qdate": 1700000000, "jobstatus": 2, "hepjob_jobtype": kind, "hepjob_realgroup": group}})
		}
		_ = json.NewEncoder(w).Encode(ads)
	}))
	defer upstream.Close()
	env := newMiddlewareEnv(t, "passwd", nil)
	jobService := jobs.NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: upstream.URL}}, nil, nil)
	jobService.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{Name: "c", Type: "condor", Meta: &model.ClusterMeta{Name: "c", Type: "condor", Tags: []string{"scheduler-a"}}, Entry: cluster.MappingEntry{Pool: "pool-a"}}, nil
	}
	var sampledIDs []string
	svc := admin.New(admin.Dependencies{RegistryURL: upstream.URL,
		Clusters: func() []jobs.ClusterInfo {
			return []jobs.ClusterInfo{{Name: "c", Type: "condor", Tags: []string{"scheduler-a"}}}
		},
		Scheduler: jobService.QueryAdminCluster,
		ReadSamples: func(_ context.Context, _ string, current []jobs.AdminJob, _ time.Time) ([]admin.Sample, error) {
			sampledIDs = nil
			for _, job := range current {
				sampledIDs = append(sampledIDs, job.JobID)
			}
			return nil, nil
		},
	})
	defer svc.Close()
	RegisterAdminRoutes(env.engine.Group("/api/v2/joblens/admin"), AdminDeps{Service: svc, Config: env.cfg, Auth: env.authStore, Store: env.store})
	client := env.newClient()
	env.sessionCookie(client, auth.User{Username: "root", IsAdmin: true})
	for _, tc := range []struct {
		query string
		ids   []string
		reads int64
	}{
		{"", []string{"1.0", "2.0", "3.0"}, 1},
		{"&hepjob_job_type=sim", []string{"1.0", "2.0"}, 2},
		{"&hepjob_job_type=sim&hepjob_real_group=juno", []string{"1.0"}, 3},
		{"&hepjob_real_group=juno&hepjob_job_type=sim", []string{"1.0"}, 3},
		{"&hepjob_real_group=other", []string{"2.0"}, 4},
		{"&hepjob_job_type=&hepjob_real_group=", []string{"1.0", "2.0", "3.0"}, 5},
	} {
		rec := client.request(http.MethodGet, "/api/v2/joblens/admin/overview?cluster_name=c"+tc.query, nil, nil)
		requireStatus(t, rec, http.StatusOK)
		var body struct{ Data admin.Overview }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, job := range body.Data.Jobs {
			ids = append(ids, job.JobID)
			if job.Tag != "scheduler-a" || job.HepJobType == "" || job.HepRealGroup == "" {
				t.Fatalf("lost ClassAd fields or tag: %+v", job)
			}
		}
		if !reflect.DeepEqual(ids, tc.ids) || !reflect.DeepEqual(sampledIDs, tc.ids) || reads.Load() != tc.reads {
			t.Fatalf("query=%s jobs=%v samples=%v reads=%d; want=%v reads=%d", tc.query, ids, sampledIDs, reads.Load(), tc.ids, tc.reads)
		}
	}
	for _, query := range []string{"hepjob_job_type=bad%0Avalue", "hepjob_real_group=" + strings.Repeat("a", 257), "hepjob_job_type=sim&hepjob_job_type=other"} {
		rec := client.request(http.MethodGet, "/api/v2/joblens/admin/overview?"+query, nil, nil)
		requireStatus(t, rec, http.StatusUnprocessableEntity)
	}
	if reads.Load() != 5 {
		t.Fatal("invalid filters reached scheduler")
	}
	rec := client.request(http.MethodGet, "/api/v2/joblens/admin/jobs?cluster_name=c&hepjob_real_group=other", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	var page struct {
		Data struct {
			Items []admin.Job
			Total int
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Data.Total != 1 || len(page.Data.Items) != 1 || page.Data.Items[0].JobID != "2.0" {
		t.Fatalf("filtered jobs endpoint=%s err=%v", rec.Body, err)
	}
}
