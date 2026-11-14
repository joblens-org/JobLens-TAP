// restd_condor_test.go Condor RESTD Provider 契约测试。
// 唯一权威：legacy/backend/schedulers/htc_restd_jobs.py（真实 restd 响应形状）。
package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// wantShanghaiTime 对齐 _ts_to_shanghai（htc_restd_jobs.py:44-59）：
// "YYYY-MM-DD HH:MM:SS" 上海（+8 固定，无时区后缀）。
func wantShanghaiTime(ts int64) string {
	return time.Unix(ts, 0).In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01-02 15:04:05")
}

// newCondorRestdServer 构造真实 restd 形状替身（F1/F2）：
// GET /v1/jobs/{schedd}，顶层数组、每元素 {"classad": {…小写字段…}}（:144、:247-254）。
func newCondorRestdServer(t *testing.T, schedd string, classads []map[string]any, inspect func(r *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspect != nil {
			inspect(r)
		}
		if r.URL.Path != "/v1/jobs/"+schedd {
			http.NotFound(w, r)
			return
		}
		jobs := make([]map[string]any, len(classads))
		for i, classad := range classads {
			jobs[i] = map[string]any{"classad": classad}
		}
		_ = json.NewEncoder(w).Encode(jobs)
	}))
}

// TestCondorRestdGetUserJobs 基本映射（对齐 _map_job_classad :92-106）：
// JobID="<clusterid>.<procid>"、jobstatus 2→RUNNING、qdate→上海时间、RUNNING 填 Host。
func TestCondorRestdGetUserJobs(t *testing.T) {
	srv := newCondorRestdServer(t, "schedd10.ihep.ac.cn", []map[string]any{{
		"clusterid": 73992885, "procid": 0, "owner": "wzycc",
		"jobstatus": 2, "qdate": 1789600000, "remotehost": "lhws207.ihep.ac.cn",
		"jobstartdate": 1789600060, "hepjob_realgroup": "lhaaso",
	}}, nil)
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd10.ihep.ac.cn", nil).WithPool("pool1")
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs=%+v", jobs)
	}
	j := jobs[0]
	if j.JobID != "73992885.0" || j.Status != "RUNNING" || j.Owner != "wzycc" {
		t.Errorf("job=%+v", j)
	}
	if want := wantShanghaiTime(1789600000); j.QueueTime != want {
		t.Errorf("QueueTime=%q want %q", j.QueueTime, want)
	}
	if j.Host != "lhws207.ihep.ac.cn" {
		t.Errorf("Host=%q", j.Host)
	}
	// Raw 键集对齐 _map_job_classad 的 13 键
	for _, key := range []string{"jobId", "jobType", "jobSubmitTime", "jobStatus",
		"jobStartTime", "JobNodeList", "jobrunos", "jobtimelimit", "hold_reason",
		"owner", "HepJob_RealGroup", "HepJob_JobType", "schedd"} {
		if _, ok := j.Raw[key]; !ok {
			t.Errorf("Raw 缺少键 %q", key)
		}
	}
	if j.Raw["schedd"] != "schedd10.ihep.ac.cn" || j.Raw["jobtimelimit"] != "24:00:00" {
		t.Errorf("Raw schedd/jobtimelimit=%v/%v", j.Raw["schedd"], j.Raw["jobtimelimit"])
	}
}

// TestCondorRestdRequestParams 请求形状（F1，对齐 :136-140/:163-171/:247-254）：
// 路径 /v1/jobs/{schedd}，query 含 pool/constraint/projection；constraint 含引号转义。
func TestCondorRestdRequestParams(t *testing.T) {
	var gotPath string
	var gotQuery url.Values
	srv := newCondorRestdServer(t, "schedd10.ihep.ac.cn", nil, func(r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
	})
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd10.ihep.ac.cn", nil).WithPool("pool1")
	if _, err := p.GetUserJobs(context.Background(), Query{Username: `wz"ycc`}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/jobs/schedd10.ihep.ac.cn" {
		t.Errorf("path=%q", gotPath)
	}
	if gotQuery.Get("pool") != "pool1" {
		t.Errorf("pool=%q", gotQuery.Get("pool"))
	}
	if c := gotQuery.Get("constraint"); c != `Owner=="wz\"ycc"` {
		t.Errorf("constraint=%q", c)
	}
	if gotQuery.Get("projection") != "Owner,ClusterId,ProcId,HepJob_RealGroup,AcctGroup,Qdate,JobStatus,JobStartDate,RemoteHost,HepJob_JobType,HepJob_RequestOS,HoldReason,RequestMemory" {
		t.Errorf("projection=%q", gotQuery.Get("projection"))
	}
}

// TestCondorRestdStatusMapping 状态映射（F3，对齐 _convert_job_status :33-41，
// 与 htc_jobs.py:218-236 一致）：1→IDLE / 2→RUNNING / 5→HOLDING / 其他→OTHER。
func TestCondorRestdStatusMapping(t *testing.T) {
	cases := []struct {
		num  int64
		want string
	}{
		{1, "IDLE"}, {2, "RUNNING"}, {5, "HOLDING"},
		{0, "OTHER"}, {3, "OTHER"}, {4, "OTHER"}, {99, "OTHER"},
	}
	for _, c := range cases {
		if got := mapCondorStatus(c.num); got != c.want {
			t.Errorf("jobstatus %d → %q, want %q", c.num, got, c.want)
		}
	}
}

// TestCondorRestdOwnerExactMatch 客户端 Owner 精确匹配兜底
// （服务端 constraint 语义，对齐 :138）。
func TestCondorRestdOwnerExactMatch(t *testing.T) {
	srv := newCondorRestdServer(t, "schedd1", []map[string]any{
		{"clusterid": 1, "procid": 0, "owner": "wzycc", "jobstatus": 2, "qdate": 1789600000},
		{"clusterid": 2, "procid": 0, "owner": "wzyccx", "jobstatus": 2, "qdate": 1789600000},
		{"clusterid": 3, "procid": 0, "owner": "alice", "jobstatus": 1, "qdate": 1789600000},
	}, nil)
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd1", nil).WithPool("pool1")
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "1.0" {
		t.Fatalf("Owner 精确匹配失败 jobs=%+v", jobs)
	}
}

// TestCondorRestdFieldSemantics 字段条件语义（F4，对齐 :73-88）：
// JobNodeList 仅 RUNNING；jobStartTime 仅 RUNNING/HOLDING；hold_reason 仅 HOLDING；
// qdate 0 → 空串且不回退其他字段。
func TestCondorRestdFieldSemantics(t *testing.T) {
	srv := newCondorRestdServer(t, "schedd1", []map[string]any{
		// RUNNING：host + startTime
		{"clusterid": 1, "procid": 0, "owner": "wzycc", "jobstatus": 2,
			"qdate": 1789600000, "remotehost": "nodeA", "jobstartdate": 1789600060},
		// HOLDING：startTime + hold_reason，无 host
		{"clusterid": 2, "procid": 0, "owner": "wzycc", "jobstatus": 5,
			"qdate": 1789600000, "jobstartdate": 1789600070, "holdreason": "sysreq"},
		// IDLE：均空
		{"clusterid": 3, "procid": 0, "owner": "wzycc", "jobstatus": 1,
			"qdate": 1789600000, "remotehost": "nodeB", "jobstartdate": 1789600080, "holdreason": "x"},
		// qdate=0：QueueTime 空串，不回退 CompletionDate/jobstartdate
		{"clusterid": 4, "procid": 0, "owner": "wzycc", "jobstatus": 1,
			"qdate": 0, "completiondate": 1789600090},
	}, nil)
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd1", nil).WithPool("pool1")
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 4 {
		t.Fatalf("jobs=%+v", jobs)
	}
	running, holding, idle, zeroQdate := jobs[0], jobs[1], jobs[2], jobs[3]

	if running.Host != "nodeA" || running.Raw["jobStartTime"] != wantShanghaiTime(1789600060) {
		t.Errorf("RUNNING 语义错误: %+v raw=%v", running, running.Raw)
	}
	if holding.Host != "" || holding.Raw["hold_reason"] != "sysreq" ||
		holding.Raw["jobStartTime"] != wantShanghaiTime(1789600070) || holding.Raw["hold_reason"] == "" {
		t.Errorf("HOLDING 语义错误: %+v raw=%v", holding, holding.Raw)
	}
	if idle.Host != "" || idle.Raw["jobStartTime"] != "" || idle.Raw["hold_reason"] != "" {
		t.Errorf("IDLE 语义错误: %+v raw=%v", idle, idle.Raw)
	}
	if zeroQdate.QueueTime != "" {
		t.Errorf("qdate=0 应得空串（不回退），得 %q", zeroQdate.QueueTime)
	}
}

// TestCondorRestdJobExists 作业存在性（F1，对齐 job_is_exist :145-179：
// constraint 形态 Owner&&ClusterId&&ProcId，非单作业端点；jobid 整数校验 :153-161）。
func TestCondorRestdJobExists(t *testing.T) {
	var gotConstraint string
	srv := newCondorRestdServer(t, "schedd1", []map[string]any{
		{"clusterid": 73992885, "procid": 0, "owner": "wzycc", "jobstatus": 2, "qdate": 1789600000},
	}, func(r *http.Request) { gotConstraint = r.URL.Query().Get("constraint") })
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd1", nil).WithPool("pool1")

	ok, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "73992885.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("作业应存在")
	}
	if want := `Owner=="wzycc" && ClusterId==73992885 && ProcId==0`; gotConstraint != want {
		t.Errorf("constraint=%q want %q", gotConstraint, want)
	}

	ok, err = p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "999.0"})
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("作业不应存在")
	}

	for _, bad := range []string{"abc", "1.2.3", "1.x", "1.", ".2"} {
		if _, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: bad}); err == nil {
			t.Errorf("jobid %q 应报格式错误", bad)
		}
	}
}

// TestCondorRestdScheddRequired schedd 缺失时显式报错
// （schedd 是路径段，缺失无法构造请求；对齐 htc_jobs.py:182-183 的必检语义）。
func TestCondorRestdScheddRequired(t *testing.T) {
	p := NewCondorRestdProvider("http://restd", "", nil).WithPool("pool1")
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err == nil {
		t.Error("schedd 为空应报错")
	}
}

// TestCondorRestdHTTPError HTTP 非 2xx → 错误（对齐 :253 raise_for_status）。
func TestCondorRestdHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd1", nil).WithPool("pool1")
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err == nil {
		t.Error("HTTP 500 应返回错误")
	}
}

// TestEscapeClassadStr ClassAd 字符串转义（对齐 :62-65）。
func TestEscapeClassadStr(t *testing.T) {
	if got := escapeClassAdStr(`a"b`); got != `"a\"b"` {
		t.Errorf("escapeClassAdStr=%q", got)
	}
	if got := escapeClassAdStr("plain"); got != `"plain"` {
		t.Errorf("escapeClassAdStr=%q", got)
	}
}

// TestSafeInt 安全整数转换（对齐 _safe_int :25-30：失败返回 0）。
func TestSafeInt(t *testing.T) {
	if got := safeInt("123"); got != 123 {
		t.Errorf("safeInt(\"123\")=%d", got)
	}
	if got := safeInt("abc"); got != 0 {
		t.Errorf("safeInt(\"abc\")=%d", got)
	}
	if got := safeInt(nil); got != 0 {
		t.Errorf("safeInt(nil)=%d", got)
	}
	if got := safeInt(12.0); got != 12 {
		t.Errorf("safeInt(12.0)=%d", got)
	}
}
