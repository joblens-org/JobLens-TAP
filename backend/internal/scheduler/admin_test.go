package scheduler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAdminCondorEnumeratesAllOwnersAndPreservesSlot(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pool") != "pool-a" {
			t.Errorf("pool=%q", r.URL.Query().Get("pool"))
		}
		switch r.URL.Path {
		case "/v1/jobs/schedd-a":
			if strings.Contains(r.URL.Query().Get("constraint"), "Owner") || r.URL.Query().Get("limit") != "10000" {
				t.Errorf("admin query=%v", r.URL.Query())
			}
			_, _ = w.Write([]byte(`[{"classad":{"ClusterId":7,"ProcId":0,"Owner":"alice","QDate":1700000000,"JobStatus":2,"RemoteHost":"slot1_1@node-a"}},{"classad":{"clusterid":8,"procid":0,"owner":"bob","qdate":1700000001,"jobstatus":4}}]`))
		case "/v1/status":
			if r.URL.Query().Get("query") != "startd" {
				t.Errorf("status query=%v", r.URL.Query())
			}
			_, _ = w.Write([]byte(`[{"classad":{"Name":"slot1_1@node-a","Machine":"node-a","State":"Claimed"}},{"classad":{"Name":"slot2@node-a","State":"Unclaimed"}},{"classad":{"Name":"slot1@node-b","State":"Unclaimed"}}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	provider := NewCondorRestdProvider(server.URL, "schedd-a", server.Client()).WithPool("pool-a")
	result, err := provider.QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || !result.Complete || result.Status != "ok" || len(result.Jobs) != 2 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if result.Jobs[0].Owner != "alice" || result.Jobs[1].Owner != "bob" || result.Jobs[1].Status != "COMPLETED" {
		t.Fatalf("jobs=%+v", result.Jobs)
	}
	if !reflect.DeepEqual(result.Jobs[0].Nodes, []string{"node-a"}) || result.Jobs[0].Slot != "slot1_1" || result.Jobs[0].SubmittedAt != "2023-11-14T22:13:20Z" {
		t.Fatalf("job=%+v", result.Jobs[0])
	}
	if !reflect.DeepEqual(result.Nodes, []AdminNode{{Name: "node-a", State: "busy"}, {Name: "node-b", State: "idle"}}) {
		t.Fatalf("nodes=%+v", result.Nodes)
	}
}

func TestAdminCondorTruncationAndUnknownLimitsAreIncomplete(t *testing.T) {
	for _, tc := range []struct{ limit, status string }{{"1", "partial"}, {"0", "unknown"}} {
		t.Run(tc.limit, func(t *testing.T) {
			t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", tc.limit)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/status" {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				_, _ = w.Write([]byte(`[{"classad":{"clusterid":7,"procid":0,"owner":"alice","qdate":1700000000,"jobstatus":2}}]`))
			}))
			defer server.Close()
			result, err := NewCondorRestdProvider(server.URL, "a", server.Client()).WithPool("pool").QueryAdmin(context.Background(), AdminJobFilter{})
			if err != nil || result.Complete || result.Status != tc.status || result.Error == "" || len(result.Jobs) != 1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestAdminCondorNodeFailurePreservesJobsWithPartialStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`[{"classad":{"clusterid":7,"procid":0,"owner":"alice","qdate":1700000000,"jobstatus":2}}]`))
	}))
	defer server.Close()
	result, err := NewCondorRestdProvider(server.URL, "a", server.Client()).WithPool("pool").QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || result.Complete || result.Status != "partial" || result.Error == "" || len(result.Jobs) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestAdminCondorLookupIsExactUncappedAndValidatesEvidence(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "1")
	for _, tc := range []struct {
		name, body string
		wantError  bool
	}{
		{"valid", `[{"classad":{"clusterid":7,"procid":0,"owner":"bob","qdate":1700000000,"jobstatus":2,"remotehost":"slot2@node-b"}}]`, false},
		{"empty", `[]`, true},
		{"duplicate", `[{"classad":{"clusterid":7,"procid":0,"owner":"bob","qdate":1700000000}},{"classad":{"clusterid":7,"procid":0,"owner":"alice","qdate":1700000000}}]`, true},
		{"wrong_id", `[{"classad":{"clusterid":8,"procid":0,"owner":"bob","qdate":1700000000}}]`, true},
		{"missing_owner", `[{"classad":{"clusterid":7,"procid":0,"qdate":1700000000}}]`, true},
		{"missing_submit", `[{"classad":{"clusterid":7,"procid":0,"owner":"bob"}}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/jobs/exact-tag" || r.URL.Query().Get("constraint") != "ClusterId==7 && ProcId==0" || r.URL.Query().Has("limit") {
					t.Errorf("lookup=%s", r.URL.String())
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			job, err := NewCondorRestdProvider(server.URL, "exact-tag", server.Client()).WithPool("pool").LookupAdminJob(context.Background(), "7.0")
			if (err != nil) != tc.wantError {
				t.Fatalf("job=%+v err=%v", job, err)
			}
			if !tc.wantError && (job.Owner != "bob" || job.Slot != "slot2" || !reflect.DeepEqual(job.Nodes, []string{"node-b"})) {
				t.Fatalf("job=%+v", job)
			}
		})
	}
}

func TestAdminSlurmExpandsEveryNodeAndKeepsTerminalStates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slurm/v0.0.44/jobs", "/slurm/v0.0.44/job/7":
			_, _ = w.Write([]byte(`{"jobs":[{"job_id":7,"user_name":"bob","submit_time":{"set":true,"number":1700000000},"job_state":["RUNNING"],"nodes":"rack[01-02]n[1,3],single"}],"errors":[]}`))
		case "/slurm/v0.0.44/nodes":
			_, _ = w.Write([]byte(`{"nodes":[{"name":"rack01n1","state":["ALLOCATED"]},{"name":"single","state":["IDLE","DRAIN"]}],"errors":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	p := NewSlurmRestdProvider(server.URL, "", server.Client())
	result, err := p.QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || !result.Complete || len(result.Jobs) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	wantNodes := []string{"rack01n1", "rack01n3", "rack02n1", "rack02n3", "single"}
	if !reflect.DeepEqual(result.Jobs[0].Nodes, wantNodes) || result.Jobs[0].Owner != "bob" {
		t.Fatalf("job=%+v", result.Jobs[0])
	}
	if !reflect.DeepEqual(result.Nodes, []AdminNode{{Name: "rack01n1", State: "busy"}, {Name: "single", State: "unavailable"}}) {
		t.Fatalf("nodes=%+v", result.Nodes)
	}
	job, err := p.LookupAdminJob(context.Background(), "7")
	if err != nil || !reflect.DeepEqual(job.Nodes, wantNodes) {
		t.Fatalf("lookup=%+v err=%v", job, err)
	}
}

func TestAdminSlurmStatesAreConservative(t *testing.T) {
	for _, tc := range []struct{ state, want string }{
		{"RUNNING", "RUNNING"}, {"PENDING", "IDLE"}, {"COMPLETING", "COMPLETING"},
		{"COMPLETED", "COMPLETED"}, {"CANCELLED", "CANCELLED"}, {"FAILED", "FAILED"},
		{"TIMEOUT", "FAILED"}, {"OUT_OF_MEMORY", "FAILED"}, {"UNKNOWN_FUTURE", "UNKNOWN"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			job, err := adminSlurmJob(map[string]any{"job_id": float64(1), "user_name": "alice", "submit_time": float64(1700000000), "job_state": []any{tc.state}})
			if err != nil || job.Status != tc.want {
				t.Fatalf("job=%+v err=%v", job, err)
			}
		})
	}
}

func TestAdminHostlistsRejectMalformedOrUnboundedExpansion(t *testing.T) {
	for _, input := range []string{"n[1-3", "n[3-1]", "n[1-x]", "n[0-999999999]", "n[1-2]]"} {
		if nodes, err := expandAdminHostlist(input); err == nil {
			t.Fatalf("input=%q nodes=%v expected error", input, nodes)
		}
	}
}

func TestAdminQueryDoesNotWidenOrdinaryOwnerFilter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`[{"classad":{"clusterid":7,"procid":0,"owner":"alice","qdate":1700000000,"jobstatus":2}},{"classad":{"clusterid":8,"procid":0,"owner":"bob","qdate":1700000000,"jobstatus":2}}]`))
	}))
	defer server.Close()
	p := NewCondorRestdProvider(server.URL, "a", server.Client()).WithPool("pool")
	if result, err := p.QueryAdmin(context.Background(), AdminJobFilter{}); err != nil || len(result.Jobs) != 2 {
		t.Fatalf("admin=%+v err=%v", result, err)
	}
	got, err := p.GetUserJobs(context.Background(), Query{Username: "alice"})
	if err != nil || len(got) != 1 || got[0].Owner != "alice" {
		t.Fatalf("user jobs=%+v err=%v", got, err)
	}
	got, err = p.GetUserJobs(context.Background(), Query{})
	if err != nil || len(got) != 0 {
		t.Fatalf("empty user jobs=%+v err=%v", got, err)
	}
}

func TestAdminCLIUsesAllUsersAndBoundSources(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	original := execCommand
	t.Cleanup(func() { execCommand = original })
	execCommand = func(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
		joined := " " + strings.Join(args, " ") + " "
		switch name {
		case "condor_q":
			for _, want := range []string{" -allusers ", " -name schedd-a ", " -pool pool-a ", " -limit 10000 "} {
				if !strings.Contains(joined, want) {
					t.Errorf("args=%v missing %q", args, want)
				}
			}
			return []byte(`[{"ClusterId":7,"ProcId":0,"Owner":"bob","QDate":1700000000,"JobStatus":2}]`), nil
		case "condor_status":
			if !strings.Contains(joined, " -pool pool-a ") {
				t.Errorf("status args=%v", args)
			}
			return []byte(`[{"Name":"slot1@node-a","State":"Claimed"}]`), nil
		case "squeue", "sinfo":
			if !strings.Contains(joined, " --cluster=slurm-a ") || strings.Contains(joined, " -u ") || !containsEnv(env, "SLURM_CONF=/etc/slurm-a.conf") {
				t.Errorf("args=%v env=%v", args, env)
			}
			if name == "sinfo" {
				return []byte(`{"nodes":[{"name":"node-a","state":["IDLE"]}],"errors":[]}`), nil
			}
			return []byte(`{"jobs":[{"job_id":7,"user_name":"bob","submit_time":1700000000,"job_state":["RUNNING"],"nodes":"node[1-2]"}],"errors":[]}`), nil
		default:
			return nil, errors.New("unexpected command")
		}
	}
	condor, err := NewCondorCLIProvider().WithSchedd("schedd-a").WithPool("pool-a").QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || !condor.Complete || len(condor.Jobs) != 1 || condor.Jobs[0].Owner != "bob" {
		t.Fatalf("condor=%+v err=%v", condor, err)
	}
	slurm, err := NewSlurmCLIProvider().WithCluster("slurm-a").WithSlurmConf("/etc/slurm-a.conf").QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || !slurm.Complete || len(slurm.Jobs) != 1 || !reflect.DeepEqual(slurm.Jobs[0].Nodes, []string{"node1", "node2"}) {
		t.Fatalf("slurm=%+v err=%v", slurm, err)
	}
}

// ---- B3：admin 作业保留调度器真实开始时间（Condor JobStartDate / Slurm start_time）----

// restd admin 投影必须请求 JobStartDate，RUNNING 作业解析出真实开始时间；
// 缺失（未开始/未上报）与非法（0 / set=false）输出空串且不构成证据错误。
func TestAdminCondorKeepsRealStartTime(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if !strings.Contains(r.URL.Query().Get("projection"), "JobStartDate") {
			t.Errorf("admin projection 缺少 JobStartDate：%v", r.URL.Query().Get("projection"))
		}
		_, _ = w.Write([]byte(`[{"classad":{"clusterid":7,"procid":0,"owner":"alice","qdate":1700000000,"jobstatus":2,"jobstartdate":1789600060}},` +
			`{"classad":{"clusterid":8,"procid":0,"owner":"bob","qdate":1700000001,"jobstatus":1}},` +
			`{"classad":{"clusterid":9,"procid":0,"owner":"carol","qdate":1700000002,"jobstatus":2,"jobstartdate":0}}]`))
	}))
	defer server.Close()
	result, err := NewCondorRestdProvider(server.URL, "a", server.Client()).WithPool("pool").QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || len(result.Jobs) != 3 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339)
	if result.Jobs[0].StartedAt != want {
		t.Fatalf("RUNNING 应保留真实 JobStartDate：%q want %q", result.Jobs[0].StartedAt, want)
	}
	for i, job := range result.Jobs[1:] {
		if job.StartedAt != "" {
			t.Fatalf("jobs[%d] 缺失/零值开始时间应为空串：%q", i+1, job.StartedAt)
		}
	}
}

// slurm admin 作业解析 start_time：真实值保留；缺失/0/set=false 输出空串。
func TestAdminSlurmKeepsStartTime(t *testing.T) {
	want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name      string
		raw       map[string]any
		wantStart string
	}{
		{"real", map[string]any{"job_id": float64(9), "user_name": "alice", "submit_time": float64(1700000000), "job_state": []any{"RUNNING"}, "start_time": float64(1789600060)}, want},
		{"zero", map[string]any{"job_id": float64(9), "user_name": "alice", "submit_time": float64(1700000000), "job_state": []any{"PENDING"}, "start_time": float64(0)}, ""},
		{"missing", map[string]any{"job_id": float64(9), "user_name": "alice", "submit_time": float64(1700000000), "job_state": []any{"PENDING"}}, ""},
		{"unset_object", map[string]any{"job_id": float64(9), "user_name": "alice", "submit_time": float64(1700000000), "job_state": []any{"PENDING"}, "start_time": map[string]any{"set": false, "number": float64(0)}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job, err := adminSlurmJob(tc.raw)
			if err != nil {
				t.Fatalf("err=%v", err)
			}
			if job.StartedAt != tc.wantStart {
				t.Fatalf("StartedAt=%q want %q", job.StartedAt, tc.wantStart)
			}
		})
	}

	// restd 全链路：jobs 响应携带 start_time 时 QueryAdmin 透出。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/nodes") {
			_, _ = w.Write([]byte(`{"nodes":[],"errors":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"jobs":[{"job_id":7,"user_name":"bob","submit_time":1700000000,"start_time":1789600060,"job_state":["RUNNING"],"nodes":"node-a"}],"errors":[]}`))
	}))
	defer server.Close()
	result, err := NewSlurmRestdProvider(server.URL, "", server.Client()).QueryAdmin(context.Background(), AdminJobFilter{})
	if err != nil || len(result.Jobs) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339); result.Jobs[0].StartedAt != want {
		t.Fatalf("restd StartedAt=%q want %q", result.Jobs[0].StartedAt, want)
	}
}
