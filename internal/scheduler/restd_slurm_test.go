// restd_slurm_test.go Slurm RESTD Provider 契约测试。
// 需求来源：task-5-brief.md；字段/状态映射语义参照 legacy slurm_restd_jobs.py。
package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// newSlurmJobsServer 构造 /slurm/<ver>/jobs 的 JSON 替身（对齐 Python 请求路径）。
func newSlurmJobsServer(t *testing.T, jobs []map[string]any, inspect func(r *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspect != nil {
			inspect(r)
		}
		if r.URL.Path != "/slurm/v0.0.44/jobs" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
	}))
}

// TestSlurmRestdGetUserJobs 基本映射：job_id 直接使用、user_name 客户端过滤
// （对齐 slurm_restd_jobs.py:104-111）、QueueTime ← submit_time。
func TestSlurmRestdGetUserJobs(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 12345, "user_name": "wzycc", "job_state": []string{"RUNNING"},
			"submit_time": 1789600000, "start_time": 1789600500, "nodes": "node01",
			"partition": "main", "name": "sim", "account": "lhaaso"},
		{"job_id": 12346, "user_name": "alice", "job_state": []string{"PENDING"},
			"submit_time": 1789600000, "account": "juno"},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", "")
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("user_name 过滤失败 jobs=%+v", jobs)
	}
	j := jobs[0]
	if j.JobID != "12345" || j.Status != "running" || j.Owner != "wzycc" {
		t.Errorf("job=%+v", j)
	}
	if j.Host != "node01" {
		t.Errorf("running 作业 Host=%q want node01", j.Host)
	}
	if want := wantShanghaiRFC3339(1789600000); j.QueueTime != want {
		t.Errorf("QueueTime=%q want %q", j.QueueTime, want)
	}
	if j.Raw["account"] != "lhaaso" {
		t.Errorf("Raw 应保留原始字段 account=%v", j.Raw["account"])
	}
}

// TestSlurmRestdStateMapping job_state 数组映射
// （对齐 slurm_restd_jobs.py:49-58 _map_job_state 的分组，命名跟随 brief 小写约定）。
func TestSlurmRestdStateMapping(t *testing.T) {
	cases := []struct {
		states []string
		want   string
	}{
		{[]string{"PENDING"}, "idle"},
		{[]string{"RUNNING"}, "running"},
		{[]string{"SUSPENDED"}, "held"},
		{[]string{"COMPLETING"}, "held"},
		{[]string{"CANCELLED"}, "other"},
		{[]string{"COMPLETED"}, "other"},
		{nil, "other"},
		{[]string{}, "other"},
	}
	for _, c := range cases {
		if got := mapSlurmState(c.states); got != c.want {
			t.Errorf("job_state %v → %q, want %q", c.states, got, c.want)
		}
	}
}

// TestSlurmRestdHeadersAndPath 请求路径 /slurm/<ver>/jobs、
// X-SLURM-USER-NAME / X-SLURM-USER-TOKEN 请求头（brief：对齐 slurmrestd 认证头）。
func TestSlurmRestdHeadersAndPath(t *testing.T) {
	var gotPath, gotUser, gotToken string
	srv := newSlurmJobsServer(t, []map[string]any{}, func(r *http.Request) {
		gotPath = r.URL.Path
		gotUser = r.Header.Get("X-SLURM-USER-NAME")
		gotToken = r.Header.Get("X-SLURM-USER-TOKEN")
	})
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", "tok123")
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/slurm/v0.0.44/jobs" {
		t.Errorf("path=%q", gotPath)
	}
	if gotUser != "wzycc" {
		t.Errorf("X-SLURM-USER-NAME=%q", gotUser)
	}
	if gotToken != "tok123" {
		t.Errorf("X-SLURM-USER-TOKEN=%q", gotToken)
	}
}

// TestSlurmRestdDefaultAPIVersion apiVersion 为空时回退 v0.0.44
// （对齐 slurm_restd_jobs.py:31 SLURM_API_VERSION 默认值）。
func TestSlurmRestdDefaultAPIVersion(t *testing.T) {
	var gotPath string
	srv := newSlurmJobsServer(t, []map[string]any{}, func(r *http.Request) { gotPath = r.URL.Path })
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "", "")
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/slurm/v0.0.44/jobs" {
		t.Errorf("path=%q want /slurm/v0.0.44/jobs", gotPath)
	}
}

// TestSlurmRestdGroupWhitelist user_groups 白名单（brief Step 5.4）：
// 空则只按 user_name；非空时附加 account 命中的作业。
func TestSlurmRestdGroupWhitelist(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 1, "user_name": "wzycc", "job_state": []string{"RUNNING"}, "submit_time": 1789600000},
		{"job_id": 2, "user_name": "alice", "job_state": []string{"RUNNING"},
			"submit_time": 1789600000, "account": "lhaaso"},
		{"job_id": 3, "user_name": "bob", "job_state": []string{"RUNNING"},
			"submit_time": 1789600000, "account": "juno"},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", "")

	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("UserGroups 空应只按 user_name，jobs=%+v", jobs)
	}

	jobs, err = p.GetUserJobs(context.Background(), Query{Username: "wzycc", UserGroups: []string{"lhaaso"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("组白名单应附加命中作业，jobs=%+v", jobs)
	}
}

// TestSlurmRestdHostOnlyWhenRunning Host 仅 running 填充
// （对齐 slurm_restd_jobs.py:66-67 start_time/nodes 仅 RUNNING）。
func TestSlurmRestdHostOnlyWhenRunning(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 1, "user_name": "wzycc", "job_state": []string{"RUNNING"},
			"submit_time": 1789600000, "nodes": "node01"},
		{"job_id": 2, "user_name": "wzycc", "job_state": []string{"PENDING"},
			"submit_time": 1789600000, "nodes": "node01"},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", "")
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].Host != "node01" {
		t.Errorf("running Host=%q", jobs[0].Host)
	}
	if jobs[1].Host != "" {
		t.Errorf("非 running Host 应为空，得 %q", jobs[1].Host)
	}
}

// TestSlurmRestdJobExists 单作业端点 /slurm/<ver>/job/<id>：
// 200 且 jobs 非空 → true；404 → false（对齐 slurm_restd_jobs.py:114-123,158-161）。
func TestSlurmRestdJobExists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slurm/v0.0.44/job/12345" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobs": []map[string]any{{"job_id": 12345, "user_name": "wzycc"}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", "")

	ok, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "12345"})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("作业应存在")
	}

	ok, err = p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "999"})
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("404 作业不应存在")
	}
}

// TestSlurmRestdHTTPError HTTP 非 2xx → 错误（对齐 raise_for_status）。
func TestSlurmRestdHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", "")
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err == nil {
		t.Error("HTTP 502 应返回错误")
	}
}
