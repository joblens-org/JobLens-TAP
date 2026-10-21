// restd_slurm_test.go Slurm RESTD Provider 契约测试。
// 唯一权威：legacy/backend/schedulers/slurm_restd_jobs.py。
package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newSlurmJobsServer 构造 /slurm/<ver>/jobs 的 JSON 替身（对齐 :106-108 裸 GET）。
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

// TestSlurmRestdGetUserJobs 基本映射（对齐 _build_job_dict :61-87）：
// job_id 直接使用、user_name 客户端过滤（:111）、submit_time→上海时间、nodes→Host。
func TestSlurmRestdGetUserJobs(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 12345, "user_name": "wzycc", "job_state": []string{"RUNNING"},
			"submit_time": 1789600000, "start_time": 1789600500, "nodes": "node01",
			"partition": "main", "name": "sim", "account": "lhaaso"},
		{"job_id": 12346, "user_name": "alice", "job_state": []string{"PENDING"},
			"submit_time": 1789600000, "account": "juno"},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("user_name 过滤失败 jobs=%+v", jobs)
	}
	j := jobs[0]
	if j.JobID != "12345" || j.Status != "RUNNING" || j.Owner != "wzycc" {
		t.Errorf("job=%+v", j)
	}
	if want := wantShanghaiTime(1789600000); j.QueueTime != want {
		t.Errorf("QueueTime=%q want %q", j.QueueTime, want)
	}
	if j.Host != "node01" {
		t.Errorf("Host=%q", j.Host)
	}
	// Raw 键集对齐 _build_job_dict 的 12 键
	for _, key := range []string{"jobId", "jobType", "jobSubmitTime", "jobStatus",
		"jobStartTime", "JobNodeList", "jobrunos", "jobtimelimit", "hold_reason",
		"owner", "HepJob_RealGroup", "HepJob_JobType"} {
		if _, ok := j.Raw[key]; !ok {
			t.Errorf("Raw 缺少键 %q", key)
		}
	}
	if j.Raw["jobStartTime"] != wantShanghaiTime(1789600500) {
		t.Errorf("jobStartTime=%v", j.Raw["jobStartTime"])
	}
	if j.Raw["HepJob_RealGroup"] != "lhaaso" || j.Raw["jobrunos"] != "main" {
		t.Errorf("Raw group/os=%v/%v", j.Raw["HepJob_RealGroup"], j.Raw["jobrunos"])
	}
}

// TestSlurmRestdWrappedTimestamps 覆盖 slurmrestd 24.11+ 的时间对象形态
// {"set":true,"infinite":false,"number":N}：submit_time/start_time 仍应映射为
// 上海时间；set=false 视为无时间。否则 QueueTime 为空会让授权校验把真实作业
// 判成证据异常（500），详情页无法打开。
func TestSlurmRestdWrappedTimestamps(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 345618, "user_name": "shiyiqun", "job_state": []string{"RUNNING"},
			"submit_time": map[string]any{"set": true, "infinite": false, "number": 1792568926},
			"start_time":  map[string]any{"set": true, "infinite": false, "number": 1792568930},
			"nodes":       "gpu036", "account": "pwfa", "name": "fbpic"},
		{"job_id": 12346, "user_name": "alice", "job_state": []string{"PENDING"},
			"submit_time": map[string]any{"set": false, "infinite": false, "number": 0}},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "shiyiqun"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs=%+v", jobs)
	}
	job := jobs[0]
	if want := wantShanghaiTime(1792568926); job.QueueTime != want {
		t.Errorf("QueueTime=%q want %q", job.QueueTime, want)
	}
	if want := wantShanghaiTime(1792568930); job.Raw["jobStartTime"] != want {
		t.Errorf("jobStartTime=%v want %q", job.Raw["jobStartTime"], want)
	}

	// set=false 表示调度器未给出该时间，不能映射成 1970 或留下解析错误。
	pending, err := p.GetUserJobs(context.Background(), Query{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].QueueTime != "" || pending[0].Raw["jobStartTime"] != "" {
		t.Errorf("set=false 时间应为空: %+v", pending)
	}
}

// TestSlurmRestdStateMapping job_state 数组映射（F3，对齐 _map_job_state :49-58）：
// PENDING→IDLE / RUNNING→RUNNING / SUSPENDED|COMPLETING→HOLDING / 其他→OTHER。
func TestSlurmRestdStateMapping(t *testing.T) {
	cases := []struct {
		states []string
		want   string
	}{
		{[]string{"PENDING"}, "IDLE"},
		{[]string{"RUNNING"}, "RUNNING"},
		{[]string{"SUSPENDED"}, "HOLDING"},
		{[]string{"COMPLETING"}, "HOLDING"},
		{[]string{"CANCELLED"}, "OTHER"},
		{[]string{"COMPLETED"}, "OTHER"},
		{nil, "OTHER"},
		{[]string{}, "OTHER"},
	}
	for _, c := range cases {
		if got := mapSlurmState(c.states); got != c.want {
			t.Errorf("job_state %v → %q, want %q", c.states, got, c.want)
		}
	}
}

// TestSlurmRestdNoHeaders 裸 GET 无任何认证头（F5，对齐 :106-108：
// legacy 不设置 X-SLURM-USER-NAME / X-SLURM-USER-TOKEN）。
func TestSlurmRestdNoHeaders(t *testing.T) {
	var gotUser, gotToken string
	var slurmHeaders []string
	srv := newSlurmJobsServer(t, []map[string]any{}, func(r *http.Request) {
		gotUser = r.Header.Get("X-SLURM-USER-NAME")
		gotToken = r.Header.Get("X-SLURM-USER-TOKEN")
		for name := range r.Header {
			if strings.HasPrefix(name, "X-SLURM") {
				slurmHeaders = append(slurmHeaders, name)
			}
		}
	})
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err != nil {
		t.Fatal(err)
	}
	if gotUser != "" || gotToken != "" {
		t.Errorf("不应设置 X-SLURM 头: user=%q token=%q", gotUser, gotToken)
	}
	if len(slurmHeaders) != 0 {
		t.Errorf("请求不应含 X-SLURM* 头: %v", slurmHeaders)
	}
}

// TestSlurmRestdDefaultAPIVersion apiVersion 为空时回退 v0.0.44
// （对齐 :31 SLURM_API_VERSION 默认值）。
func TestSlurmRestdDefaultAPIVersion(t *testing.T) {
	var gotPath string
	srv := newSlurmJobsServer(t, []map[string]any{}, func(r *http.Request) { gotPath = r.URL.Path })
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "", nil)
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/slurm/v0.0.44/jobs" {
		t.Errorf("path=%q want /slurm/v0.0.44/jobs", gotPath)
	}
}

// TestSlurmRestdHostNotFilteredByState Host（nodes）不按状态过滤
// （F8，对齐 :67 `node_list = job.get("nodes") or ""`）。
func TestSlurmRestdHostNotFilteredByState(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 1, "user_name": "wzycc", "job_state": []string{"RUNNING"},
			"submit_time": 1789600000, "nodes": "node01"},
		{"job_id": 2, "user_name": "wzycc", "job_state": []string{"PENDING"},
			"submit_time": 1789600000, "nodes": "node02"},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].Host != "node01" || jobs[1].Host != "node02" {
		t.Errorf("Host 不应按状态过滤: %q / %q", jobs[0].Host, jobs[1].Host)
	}
	// jobStartTime 仍仅 RUNNING 填充（对齐 :66）
	if jobs[1].Raw["jobStartTime"] != "" {
		t.Errorf("非 RUNNING 的 jobStartTime 应为空: %v", jobs[1].Raw["jobStartTime"])
	}
}

// TestSlurmRestdJobIDFalsyEmpty job_id 缺失或 0 → 空串
// （F9，对齐 :72 `str(job.get("job_id") or "")`）。
func TestSlurmRestdJobIDFalsyEmpty(t *testing.T) {
	srv := newSlurmJobsServer(t, []map[string]any{
		{"job_id": 0, "user_name": "wzycc", "job_state": []string{"RUNNING"}, "submit_time": 1789600000},
		{"user_name": "wzycc", "job_state": []string{"RUNNING"}, "submit_time": 1789600000},
	}, nil)
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs=%+v", jobs)
	}
	for i, j := range jobs {
		if j.JobID != "" {
			t.Errorf("job[%d].JobID=%q want 空串", i, j.JobID)
		}
	}
}

// TestSlurmRestdJobExists 单作业端点 /slurm/<ver>/job/<id>：
// 200 且 jobs 非空 → true；404 → false（对齐 :114-123, :158-161，不做用户过滤）。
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

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)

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

// TestSlurmRestdGetUserJobs404Fails GetUserJobs 的 404 必须报错
// （对齐 _restd_get_jobs_by_user :108-109 raise_for_status——404 是配置故障
// （apiVersion/baseURL 错误），不得伪装成"用户无作业"）。
func TestSlurmRestdGetUserJobs404Fails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err == nil {
		t.Error("GetUserJobs 收到 404 应返回错误，而非空列表")
	}
}

// TestSlurmRestdHTTPError HTTP 非 2xx → 错误（对齐 raise_for_status）。
func TestSlurmRestdHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer srv.Close()

	p := NewSlurmRestdProvider(srv.URL, "v0.0.44", nil)
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err == nil {
		t.Error("HTTP 502 应返回错误")
	}
}
