// restd_condor_test.go Condor RESTD Provider 契约测试。
// 需求来源：task-5-brief.md（唯一权威）；字段/过滤语义参照 legacy htc_restd_jobs.py。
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

// wantShanghaiRFC3339 独立于实现构造期望时间串（上海固定 +8 时区，无 DST）。
func wantShanghaiRFC3339(ts int64) string {
	return time.Unix(ts, 0).In(time.FixedZone("Asia/Shanghai", 8*3600)).Format(time.RFC3339)
}

// newCondorJSONServer 构造只响应 /jobs 的 JSON 替身（对齐 brief 的 mock 路径契约）。
func newCondorJSONServer(t *testing.T, jobs []map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jobs" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
	}))
}

// TestCondorRestdGetUserJobs brief Step 5.1 原样用例：
// JobID = "<ClusterId>.<ProcId>"，JobStatus 2 → running。
func TestCondorRestdGetUserJobs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jobs" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jobs": []map[string]any{{
				"ClusterId": 73992885, "ProcId": 0, "Owner": "wzycc",
				"JobStatus": 2, "QDate": 1789600000, "RemoteHost": "lhws207.ihep.ac.cn",
			}},
		})
	}))
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd10.ihep.ac.cn", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "73992885.0" || jobs[0].Status != "running" {
		t.Fatalf("jobs=%+v", jobs)
	}
}

// TestCondorRestdOwnerExactMatch 用户过滤：Owner 精确匹配
// （对齐 htc_restd_jobs.py:138 constraint Owner=="<username>"）。
func TestCondorRestdOwnerExactMatch(t *testing.T) {
	srv := newCondorJSONServer(t, []map[string]any{
		{"ClusterId": 1, "ProcId": 0, "Owner": "wzycc", "JobStatus": 2, "QDate": 1789600000},
		{"ClusterId": 2, "ProcId": 0, "Owner": "wzyccx", "JobStatus": 2, "QDate": 1789600000},
		{"ClusterId": 3, "ProcId": 0, "Owner": "alice", "JobStatus": 1, "QDate": 1789600000},
	})
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "1.0" {
		t.Fatalf("Owner 精确匹配失败 jobs=%+v", jobs)
	}
}

// TestCondorRestdGroupWhitelist user_groups 白名单（brief Step 5.4）：
// 空则只按 owner；非空时附加组白名单（HepJob_RealGroup 命中即保留）。
func TestCondorRestdGroupWhitelist(t *testing.T) {
	srv := newCondorJSONServer(t, []map[string]any{
		{"ClusterId": 1, "ProcId": 0, "Owner": "wzycc", "JobStatus": 2, "QDate": 1789600000},
		{"ClusterId": 2, "ProcId": 0, "Owner": "alice", "JobStatus": 2, "QDate": 1789600000,
			"HepJob_RealGroup": "lhaaso"},
		{"ClusterId": 3, "ProcId": 0, "Owner": "bob", "JobStatus": 2, "QDate": 1789600000,
			"HepJob_RealGroup": "juno"},
	})
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd", nil)

	// 空白名单：仅 owner 命中 1 条
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("UserGroups 空应只按 owner，jobs=%+v", jobs)
	}

	// 非空白名单：owner 1 条 + lhaaso 组 1 条 = 2 条
	jobs, err = p.GetUserJobs(context.Background(), Query{Username: "wzycc", UserGroups: []string{"lhaaso"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("组白名单应附加命中作业，jobs=%+v", jobs)
	}
}

// TestCondorRestdStatusMapping JobStatus 数字 → 状态字符串
// （brief 权威映射：1 idle / 2 running / 3 removed / 4 completed / 5 held）。
func TestCondorRestdStatusMapping(t *testing.T) {
	cases := []struct {
		num  int64
		want string
	}{
		{1, "idle"}, {2, "running"}, {3, "removed"}, {4, "completed"}, {5, "held"},
		{0, "other"}, {99, "other"},
	}
	for _, c := range cases {
		got := mapCondorStatus(c.num)
		if got != c.want {
			t.Errorf("JobStatus %d → %q, want %q", c.num, got, c.want)
		}
	}
}

// TestCondorRestdQueueTime QDate → 上海时区 RFC3339；0/缺失 → 空串
// （对齐 htc_restd_jobs.py:44-59 _ts_to_shanghai 的 0→"" 语义）。
func TestCondorRestdQueueTime(t *testing.T) {
	srv := newCondorJSONServer(t, []map[string]any{
		{"ClusterId": 1, "ProcId": 0, "Owner": "wzycc", "JobStatus": 1, "QDate": 1789600000},
		{"ClusterId": 2, "ProcId": 0, "Owner": "wzycc", "JobStatus": 1, "QDate": 0},
	})
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs=%+v", jobs)
	}
	if want := wantShanghaiRFC3339(1789600000); jobs[0].QueueTime != want {
		t.Errorf("QueueTime=%q want %q", jobs[0].QueueTime, want)
	}
	if jobs[1].QueueTime != "" {
		t.Errorf("QDate=0 应得空串，得 %q", jobs[1].QueueTime)
	}
}

// TestCondorRestdHostOnlyWhenRunning Host 仅 running 填充，
// 其余状态空串（对齐 htc_restd_jobs.py:79-83 仅 RUNNING 有 JobNodeList）。
func TestCondorRestdHostOnlyWhenRunning(t *testing.T) {
	srv := newCondorJSONServer(t, []map[string]any{
		{"ClusterId": 1, "ProcId": 0, "Owner": "wzycc", "JobStatus": 2, "QDate": 1789600000,
			"RemoteHost": "lhws207.ihep.ac.cn"},
		{"ClusterId": 2, "ProcId": 0, "Owner": "wzycc", "JobStatus": 1, "QDate": 1789600000,
			"RemoteHost": "lhws207.ihep.ac.cn"},
	})
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].Host != "lhws207.ihep.ac.cn" {
		t.Errorf("running 作业 Host=%q", jobs[0].Host)
	}
	if jobs[1].Host != "" {
		t.Errorf("非 running 作业 Host 应为空，得 %q", jobs[1].Host)
	}
}

// TestCondorRestdRequestParams 请求参数对齐 htc_restd_jobs.py:136-140：
// constraint Owner=="<user>"（含引号转义）、projection 字段清单、schedd 传递。
func TestCondorRestdRequestParams(t *testing.T) {
	var gotQuery url.Values
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{}})
	}))
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd10.ihep.ac.cn", nil)
	if _, err := p.GetUserJobs(context.Background(), Query{Username: `wz"ycc`}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/jobs" {
		t.Errorf("path=%q want /jobs", gotPath)
	}
	if c := gotQuery.Get("constraint"); c != `Owner=="wz\"ycc"` {
		t.Errorf("constraint=%q", c)
	}
	if gotQuery.Get("projection") == "" {
		t.Error("projection 参数缺失")
	}
	if gotQuery.Get("schedd") != "schedd10.ihep.ac.cn" {
		t.Errorf("schedd=%q", gotQuery.Get("schedd"))
	}
}

// TestCondorRestdJobExists 作业存在性：
// 命中（Owner 匹配 + JobID 相同）→ true；未命中 → false。
// jobid 校验对齐 htc_restd_jobs.py:153-161（防 constraint 注入）。
func TestCondorRestdJobExists(t *testing.T) {
	srv := newCondorJSONServer(t, []map[string]any{
		{"ClusterId": 73992885, "ProcId": 0, "Owner": "wzycc", "JobStatus": 2, "QDate": 1789600000},
	})
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd", nil)

	ok, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "73992885.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("作业应存在")
	}

	ok, err = p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "999.0"})
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("作业不应存在")
	}

	// 非数字 jobid 必须报错（CWE-943 对齐）
	for _, bad := range []string{"abc", "1.2.3", "1.x", "1.", ".2"} {
		if _, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: bad}); err == nil {
			t.Errorf("jobid %q 应报格式错误", bad)
		}
	}
}

// TestCondorRestdHTTPError HTTP 非 2xx → 错误（对齐 raise_for_status）。
func TestCondorRestdHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd", nil)
	if _, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"}); err == nil {
		t.Error("HTTP 500 应返回错误")
	}
}

// TestEscapeClassAdStr ClassAd 字符串转义（对齐 htc_restd_jobs.py:62-65）。
func TestEscapeClassAdStr(t *testing.T) {
	if got := escapeClassAdStr(`a"b`); got != `"a\"b"` {
		t.Errorf("escapeClassAdStr=%q", got)
	}
	if got := escapeClassAdStr("plain"); got != `"plain"` {
		t.Errorf("escapeClassAdStr=%q", got)
	}
}

// TestSafeInt 安全整数转换（对齐 _safe_int：失败返回 0）。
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
