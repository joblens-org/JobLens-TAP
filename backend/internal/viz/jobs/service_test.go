package jobs

// service_test.go 移植 legacy/backend/tests/test_job_service.py：缓存命中/穿透、
// 筛选分页、可见性短路/正负 TTL/单飞。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

// newTestService 返回一个绕过 Manager 的 Service（ResolveFunc 直接合成集群）。
func newTestService(t *testing.T) *Service {
	t.Helper()
	svc := NewService(nil, nil, nil)
	svc.jobCache = NewJobQueryCache(100) // nil 配置默认禁用缓存；测试显式启用
	svc.ResolveFunc = func(name string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: name, DisplayName: name, Type: "condor", Tags: []string{"a"}}, nil
	}
	return svc
}

func manyJobs(n int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, job(map[string]any{"jobId": strconv.Itoa(i) + ".0"}))
	}
	return out
}

func TestQueryJobsPageAndStats(t *testing.T) {
	svc := newTestService(t)
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		return manyJobs(25), false, nil
	}
	res, err := svc.QueryJobs(context.Background(), QueryParams{
		ClusterName: "c", Username: "alice", Page: 2, Limit: 10, SortBy: "jobId", SortOrder: "asc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 25 || len(res.JobList) != 10 || res.Stats.Total != 25 {
		t.Fatalf("total=%d len=%d stats=%+v", res.Total, len(res.JobList), res.Stats)
	}
}

func TestQueryJobsCachePreventsSecondCall(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		atomic.AddInt32(&calls, 1)
		return []map[string]any{job(nil)}, false, nil
	}
	p := QueryParams{ClusterName: "c", Username: "alice", Page: 1, Limit: 10}
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestQueryJobsForceRefreshBypassesCache(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		atomic.AddInt32(&calls, 1)
		return []map[string]any{job(nil)}, false, nil
	}
	p := QueryParams{ClusterName: "c", Username: "alice", Page: 1, Limit: 10}
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p.ForceRefresh = true
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestQueryJobsPartialFlagPropagates(t *testing.T) {
	svc := newTestService(t)
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		return []map[string]any{job(nil)}, true, nil
	}
	res, err := svc.QueryJobs(context.Background(), QueryParams{ClusterName: "c", Username: "alice", Page: 1, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Fatal("partial 应透传")
	}
}

func TestQueryJobsClusterNotFound(t *testing.T) {
	svc := NewService(nil, nil, nil)
	// 默认 ResolveFunc 为空 → 走 Manager 实现；Manager 为 nil → not found。
	_, err := svc.QueryJobs(context.Background(), QueryParams{ClusterName: "missing", Username: "alice", Page: 1, Limit: 10})
	var notFound *ClusterNotFoundError
	if err == nil || !errors.As(err, &notFound) {
		t.Fatalf("err=%v", err)
	}
}

// openTestStore 打开临时 SQLite 存储（记录短路用例）。
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func addRecord(t *testing.T, st *store.Store, owner, jobID, clusterName string) {
	t.Helper()
	_, err := st.AddRecord(context.Background(), store.Record{
		Owner:            owner,
		JobID:            jobID,
		ClusterName:      sql.NullString{String: clusterName, Valid: true},
		NodeIP:           sql.NullString{String: "127.0.0.1", Valid: true},
		StartTime:        sql.NullString{String: "2026-08-23 10:00:00", Valid: true},
		MonitorStartTime: sql.NullString{String: "2026-08-23 10:00:00", Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestJobVisibleLocalRecordCannotShortCircuitOwnership(t *testing.T) {
	st := openTestStore(t)
	addRecord(t, st, "alice", "1.0", "c")
	svc := newTestService(t)
	svc.store = st
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return nil, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("普通记录不能跳过权威查询：calls=%d", got)
	}
}

func TestJobVisibleQueriesSchedulerWhenNoLocalRecord(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || !visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestJobVisibleFalseWhenNeitherRecordNorScheduler(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return nil, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestJobVisiblePositiveResultCannotBecomeStaleGrant(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCache(100)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		if calls > 1 {
			return &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-01-01T00:00:00Z"}, nil
		}
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	for i := 0; i < 2; i++ {
		if visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil); err != nil || visible != (i == 0) {
			t.Fatalf("visible=%v err=%v", visible, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestJobVisibleNegativeResultNotCachedBeyondShortTTL(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCacheWithOptions(30, 0, 1024)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return nil, nil
	}
	for i := 0; i < 2; i++ {
		if visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil); err != nil || visible {
			t.Fatalf("visible=%v err=%v", visible, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestJobVisibleGroupChangeRechecksOwnership(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCache(100)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	if _, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", []string{"g1"}, strPtr("g1")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", []string{"g2"}, strPtr("g2")); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("不同用户组应隔离：calls=%d want 2", got)
	}
}

func TestJobVisibleBooleanSeamCannotAuthorize(t *testing.T) {
	svc := newTestService(t)
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		return true, nil
	}
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) { return nil, nil }
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
}

func TestResolveClusterHiddenAndInvalidType(t *testing.T) {
	svc := NewService(nil, nil, nil)
	if _, err := svc.ResolveCluster("x"); err == nil {
		t.Fatal("nil Manager 应返回 not found")
	}
}

// ---- AllJobs（方案 v4.1 Task 1：来源 tag 注入 + admin 范围语义）----

// condorClassad 构造 restd classad（clusterid/procid 决定 jobId，qdate 决定提交序）。
func condorClassad(clusterID int, owner string, qdate int) map[string]any {
	return map[string]any{
		"clusterid": clusterID, "procid": 0, "owner": owner, "qdate": qdate,
		"jobstatus": 2, "hepjob_realgroup": "g", "hepjob_jobtype": "t",
	}
}

// allJobsTestServer 返回同时服务用户路径与 admin 路径的伪 htcondor-restd：
// /v1/jobs/{tag} 按 jobsByTag 回放 classad；命中计数按范围（user/admin，
// 以 admin 路径的 constraint=true 识别）与 tag 分桶，供缓存命中断言。
func allJobsTestServer(t *testing.T, jobsByTag map[string][]map[string]any) (*httptest.Server, func(scope, tag string) int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[{"classad":{"name":"slot1@node-a","state":"Claimed"}}]`))
			return
		}
		tag := strings.TrimPrefix(r.URL.Path, "/v1/jobs/")
		scope := "user"
		if r.URL.Query().Get("constraint") == "true" {
			scope = "admin"
		}
		mu.Lock()
		hits[scope+"/"+tag]++
		mu.Unlock()
		classads, ok := jobsByTag[tag]
		if !ok {
			http.NotFound(w, r)
			return
		}
		payload := make([]any, 0, len(classads))
		for _, classad := range classads {
			payload = append(payload, map[string]any{"classad": classad})
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(srv.Close)
	return srv, func(scope, tag string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[scope+"/"+tag]
	}
}

// newAllJobsTestService 构造走真实 restd 编排的 Service（ResolveFunc 合成
// condor 集群，g-a/g-b 两组分别映射前两个 tag），缓存显式启用供缓存用例使用。
func newAllJobsTestService(t *testing.T, serverURL string, tags []string) *Service {
	t.Helper()
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: serverURL}}, nil, nil)
	svc.jobCache = NewJobQueryCache(100) // nil 配置默认禁用缓存；测试显式启用
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		rc := condorRC(tags)
		if len(tags) > 1 {
			rc.Entry.GroupScheddMap = map[string]string{"g-a": tags[0], "g-b": tags[1]}
		}
		return rc, nil
	}
	return svc
}

// ① 正 TTL：第二次 AllJobs 命中缓存，上游只查一次。
func TestAllJobsPositiveTTLHitsCache(t *testing.T) {
	srv, hits := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	p := AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}}
	for i := 0; i < 2; i++ {
		jobs, partial, err := svc.AllJobs(context.Background(), p)
		if err != nil || partial || len(jobs) != 1 {
			t.Fatalf("i=%d jobs=%d partial=%v err=%v", i, len(jobs), partial, err)
		}
	}
	if got := hits("user", "s1"); got != 1 {
		t.Fatalf("正 TTL 应命中缓存：hits=%d", got)
	}
}

// ② TTL=0：缓存禁用，每次 AllJobs 都穿透到上游。
func TestAllJobsDisabledTTLAlwaysQueries(t *testing.T) {
	srv, hits := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	svc.jobCache = NewJobQueryCache(0) // TTL<=0 禁用（cache.go Get 直返未命中）
	p := AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}}
	for i := 0; i < 2; i++ {
		if _, _, err := svc.AllJobs(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	if got := hits("user", "s1"); got != 2 {
		t.Fatalf("TTL=0 应每次穿透：hits=%d", got)
	}
}

// ③ helper forceRefresh：绕过读、取数后回写缓存。
func TestAllJobsHelperForceRefreshBypassesAndWritesBack(t *testing.T) {
	srv, hits := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	p := AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}}
	ctx := context.Background()
	if _, _, err := svc.allJobs(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.allJobs(ctx, p, true); err != nil {
		t.Fatal(err)
	}
	if got := hits("user", "s1"); got != 2 {
		t.Fatalf("forceRefresh 应绕过缓存：hits=%d", got)
	}
	if _, _, err := svc.allJobs(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	if got := hits("user", "s1"); got != 2 {
		t.Fatalf("穿透后应回写缓存：hits=%d", got)
	}
}

// 方案契约固化：公开 AllJobs 恒以 false 调 helper——Params.ForceRefresh 不触发绕过
// （强制刷新语义仅 QueryJobs 路径保留）。
func TestAllJobsIgnoresParamsForceRefresh(t *testing.T) {
	srv, hits := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	p := AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}, ForceRefresh: true}
	for i := 0; i < 2; i++ {
		if _, _, err := svc.AllJobs(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	if got := hits("user", "s1"); got != 1 {
		t.Fatalf("AllJobs 应忽略 Params.ForceRefresh：hits=%d", got)
	}
}

// ④ 双 tag 来源 tag 注入：两 tag 各返回同号作业 1.0（qdate 不同），断言每条
// _cluster_tag 等于其来源 tag——同号作业互不覆盖，恰好证明 tag 与来源一一对应。
func TestAllJobsInjectsClusterTagPerSource(t *testing.T) {
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
		"s2": {condorClassad(1, "alice", 2000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1", "s2"})
	jobs, partial, err := svc.AllJobs(context.Background(), AllJobsParams{
		ClusterName: "c", Username: "alice", Groups: []string{"g-a", "g-b"},
	})
	if err != nil || partial {
		t.Fatalf("partial=%v err=%v", partial, err)
	}
	if len(jobs) != 2 {
		t.Fatalf("双 tag 同号作业应各保留一条：got=%d", len(jobs))
	}
	// 聚合后 jobSubmitTime 倒序：s2（qdate 2000）在前；tag 与来源一一对应。
	if jobs[0]["_cluster_tag"] != "s2" || jobs[1]["_cluster_tag"] != "s1" {
		t.Fatalf("_cluster_tag 应等于来源 tag：%v", jobs)
	}
	if jobs[0]["jobId"] != "1.0" || jobs[1]["jobId"] != "1.0" {
		t.Fatalf("两 tag 同 1.0 用例未生效：%v", ids(jobs))
	}
}

// ⑤ admin 三范围缓存键互不命中：self（alice 自查）/ proxy（admin 代查 alice）/
// all（admin 全量）即使 cluster 与 groups 相同也各自独立取数与缓存。
func TestAllJobsAdminScopesDoNotShareCache(t *testing.T) {
	srv, hits := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
		"s2": {condorClassad(2, "bob", 2000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1", "s2"})
	ctx := context.Background()
	self := AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}}
	proxy := AllJobsParams{ClusterName: "c", IsAdmin: true, TargetUsername: "alice", Groups: []string{"g-a"}}
	all := AllJobsParams{ClusterName: "c", IsAdmin: true, Groups: []string{"g-a"}}
	for _, p := range []AllJobsParams{self, proxy, all} {
		if _, _, err := svc.AllJobs(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// self 与 proxy 都走用户路径（各上游一次 s1）；all 走 admin 路径（覆盖 s1+s2）。
	if got := hits("user", "s1"); got != 2 {
		t.Fatalf("self 与 proxy 应各自上游一次：user/s1=%d", got)
	}
	if got := hits("admin", "s1"); got != 1 || hits("admin", "s2") != 1 {
		t.Fatalf("all 应覆盖全部配置 tag：admin/s1=%d admin/s2=%d", hits("admin", "s1"), hits("admin", "s2"))
	}
	// 三范围二查全部命中各自缓存，上游计数不变。
	for _, p := range []AllJobsParams{self, proxy, all} {
		if _, _, err := svc.AllJobs(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if got := hits("user", "s1"); got != 2 || hits("admin", "s1") != 1 || hits("admin", "s2") != 1 {
		t.Fatalf("三范围缓存应互不命中且各自回写：user/s1=%d admin/s1=%d admin/s2=%d",
			got, hits("admin", "s1"), hits("admin", "s2"))
	}
}

// ⑥（Task 0 分支 a）：admin allUsers 覆盖非本人组 tag 且行内携带来源 tag；
// 代查收窄到目标用户及其有效组对应的 tag。
func TestAllJobsAdminAllUsersCoversAllTagsAndProxyNarrows(t *testing.T) {
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
		"s2": {condorClassad(2, "bob", 2000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1", "s2"})
	ctx := context.Background()

	// admin 全量：会话组只映射 s1，但 allUsers 覆盖全部配置 tag（含 bob 所在 s2）。
	allRows, partial, err := svc.AllJobs(ctx, AllJobsParams{
		ClusterName: "c", Username: "alice", Groups: []string{"g-a"}, IsAdmin: true,
	})
	if err != nil || partial {
		t.Fatalf("partial=%v err=%v", partial, err)
	}
	if len(allRows) != 2 {
		t.Fatalf("allUsers 应覆盖两个 tag：got=%d", len(allRows))
	}
	ownerByTag := map[string]string{}
	for _, row := range allRows {
		tag, _ := row["_cluster_tag"].(string)
		owner, _ := row["owner"].(string)
		if tag == "" {
			t.Fatalf("admin 行也必须携带 _cluster_tag：%v", row)
		}
		ownerByTag[tag] = owner
	}
	if ownerByTag["s1"] != "alice" || ownerByTag["s2"] != "bob" {
		t.Fatalf("应覆盖非本人组来源的作业：%v", ownerByTag)
	}
	// admin 行与用户路径同构：jobId/jobStatus 键可直接消费。
	if allRows[0]["jobId"] == nil || allRows[0]["jobStatus"] == nil {
		t.Fatalf("admin 行键应与用户路径同构：%v", allRows[0])
	}

	// 代查：收窄到目标用户 bob 及其有效组（g-b → s2），只返回 bob 的作业。
	proxyRows, _, err := svc.AllJobs(ctx, AllJobsParams{
		ClusterName: "c", IsAdmin: true, TargetUsername: "bob", Groups: []string{"g-b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(proxyRows) != 1 || proxyRows[0]["owner"] != "bob" || proxyRows[0]["_cluster_tag"] != "s2" {
		t.Fatalf("代查应只含目标用户 bob 的 s2 作业：%v", proxyRows)
	}
}

// ---- B2：admin 来源完整性 ----
// 全部来源失败→可重试上游错误（不伪装成空队列）；一成功一失败/截断/仅节点失败
// →partial=true 且保留已获得作业；成功空队列→非失败非 partial。
// 来源成功判据读真实 scheduler 实现的 snapshot.Status（ok/partial/unknown 均为
// 查询成功），不以 len(jobs)>0 判断（空队列也可以成功）。

// adminAllUsersSourceFailingServer 返回对 /v1/jobs/* 一律 503 的伪 restd
// （/v1/status 按 statusBody 回放，默认健康空态）。
func adminAllUsersSourceFailingServer(t *testing.T, statusBody string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(statusBody))
			return
		}
		http.Error(w, "offline", http.StatusServiceUnavailable)
	}))
}

// 全部来源作业查询失败：AllJobs 必须返回可重试上游错误（ErrSchedulerUnavailable），
// 不能把「全部失败」折叠成空列表 partial=true 伪装成空队列（总览会渲染 200/0）。
func TestAllJobsAdminAllSourcesFailReturnsRetryableError(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := adminAllUsersSourceFailingServer(t, `[]`)
	defer srv.Close()
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) { return condorRC([]string{"s1", "s2"}), nil }
	rows, partial, err := svc.AllJobs(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", IsAdmin: true})
	if !errors.Is(err, ErrSchedulerUnavailable) {
		t.Fatalf("全部来源失败应返回 ErrSchedulerUnavailable：err=%v", err)
	}
	if len(rows) != 0 || partial {
		t.Fatalf("失败时不应返回数据：rows=%d partial=%v", len(rows), partial)
	}
}

// 一成功一失败：不报错、partial=true 且保留成功来源的作业；Overview 把 partial
// 透出到结果（cluster_overview 据此输出 data.partial，不再静默丢弃）。
func TestAllJobsAdminPartialSourceFailureKeepsJobsAndOverviewPropagates(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if strings.TrimPrefix(r.URL.Path, "/v1/jobs/") == "s2" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"classad": map[string]any{"clusterid": 7, "procid": 0, "owner": "alice", "qdate": 1700000000, "jobstatus": 2, "hepjob_jobtype": "t", "hepjob_realgroup": "g"}}})
	}))
	defer srv.Close()
	svc := newAllJobsTestService(t, srv.URL, []string{"s1", "s2"})
	params := AllJobsParams{ClusterName: "c", Username: "alice", IsAdmin: true}
	rows, partial, err := svc.AllJobs(context.Background(), params)
	if err != nil || !partial || len(rows) != 1 {
		t.Fatalf("一成功一失败应 partial=true 且保留作业：rows=%d partial=%v err=%v", len(rows), partial, err)
	}
	overview, err := svc.Overview(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if !overview.Partial || overview.Total != 1 {
		t.Fatalf("Overview 应透出 partial：%+v", overview)
	}
}

// Condor 截断：limit=1 而来源返回 2 条 → partial=true，作业截断保留 1 条。
func TestAllJobsAdminTruncatedSourceIsPartial(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "1")
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {
			{"clusterid": 7, "procid": 0, "owner": "alice", "qdate": 1700000000, "jobstatus": 2, "hepjob_jobtype": "t", "hepjob_realgroup": "g"},
			{"clusterid": 8, "procid": 0, "owner": "bob", "qdate": 1700000001, "jobstatus": 2, "hepjob_jobtype": "t", "hepjob_realgroup": "g"},
		},
	})
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) { return condorRC([]string{"s1"}), nil }
	rows, partial, err := svc.AllJobs(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", IsAdmin: true})
	if err != nil || !partial || len(rows) != 1 {
		t.Fatalf("截断应 partial=true 且保留 limit 条：rows=%d partial=%v err=%v", len(rows), partial, err)
	}
}

// 成功空队列：来源健康但无任何作业 → 非失败、非 partial、0 条（不得以
// len(jobs)>0 判断成功）。
func TestAllJobsAdminEmptyQueueIsSuccessNotFailure(t *testing.T) {
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{"s1": {}})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	rows, partial, err := svc.AllJobs(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", IsAdmin: true})
	if err != nil || partial || len(rows) != 0 {
		t.Fatalf("成功空队列应 0 条非失败：rows=%d partial=%v err=%v", len(rows), partial, err)
	}
}

// 仅节点状态查询失败：作业已取到 → 作业保留 + partial（来源 status=partial
// 不是 error，不得误判成全部来源失败而丢弃真实作业）。
func TestAllJobsAdminNodeFailureKeepsJobs(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"classad": map[string]any{"clusterid": 7, "procid": 0, "owner": "alice", "qdate": 1700000000, "jobstatus": 2, "hepjob_jobtype": "t", "hepjob_realgroup": "g"}}})
	}))
	defer srv.Close()
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) { return condorRC([]string{"s1"}), nil }
	rows, partial, err := svc.AllJobs(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", IsAdmin: true})
	if err != nil || !partial || len(rows) != 1 {
		t.Fatalf("仅节点失败应保留作业且 partial=true：rows=%d partial=%v err=%v", len(rows), partial, err)
	}
}

// ---- B3：admin 行保留调度器真实开始时间 ----

// condor admin allUsers：RUNNING 且有 jobstartdate → jobStartTime 真实值；
// 缺失 jobstartdate 的作业 → 空串（不把提交时间冒充开始时间，不制造时间）。
func TestAllJobsAdminRowsCarryRealStartTimeCondor(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_ = json.NewEncoder(w).Encode([]any{
			map[string]any{"classad": map[string]any{"clusterid": 7, "procid": 0, "owner": "alice", "qdate": 1700000000, "jobstatus": 2, "jobstartdate": 1789600060, "hepjob_jobtype": "t", "hepjob_realgroup": "g"}},
			map[string]any{"classad": map[string]any{"clusterid": 8, "procid": 0, "owner": "bob", "qdate": 1700000001, "jobstatus": 1, "hepjob_jobtype": "t", "hepjob_realgroup": "g"}},
		})
	}))
	defer srv.Close()
	svc := NewService(&config.Config{Viz: config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}}, nil, nil)
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) { return condorRC([]string{"s1"}), nil }
	rows, partial, err := svc.AllJobs(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", IsAdmin: true})
	if err != nil || partial || len(rows) != 2 {
		t.Fatalf("rows=%d partial=%v err=%v", len(rows), partial, err)
	}
	want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339)
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[row["jobId"].(string)] = row
	}
	if got := byID["7.0"]["jobStartTime"]; got != want {
		t.Fatalf("7.0 jobStartTime=%v want %q", got, want)
	}
	if got := byID["8.0"]["jobStartTime"]; got != "" {
		t.Fatalf("缺失开始时间应为空串：8.0 jobStartTime=%v", got)
	}
}

// slurm admin allUsers（真实 Manager + restd）：RUNNING 的 start_time 透出为
// jobStartTime；未开始作业（无 start_time）为空串。
func TestAllJobsAdminRowsCarryRealStartTimeSlurm(t *testing.T) {
	metas := []model.ClusterMeta{{Name: "first", Type: "slurm", Tags: []string{"a"}, Enabled: true, Extra: map[string]any{"es_url": "http://unused"}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/clusters/scheme":
			_ = json.NewEncoder(w).Encode(model.ManagementAPIResponse{Clusters: metas})
		case strings.HasSuffix(r.URL.Path, "/nodes"):
			_, _ = w.Write([]byte(`{"nodes":[],"errors":[]}`))
		default:
			_, _ = w.Write([]byte(`{"jobs":[{"job_id":7,"user_name":"alice","submit_time":1700000000,"start_time":1789600060,"job_state":["RUNNING"],"nodes":"node-a"},{"job_id":8,"user_name":"bob","submit_time":1700000001,"job_state":["PENDING"],"nodes":""}],"errors":[]}`))
		}
	}))
	defer server.Close()
	manager := cluster.NewManager(server.URL, time.Hour)
	if err := manager.InitialFetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	svc := NewService(&config.Config{Viz: config.VizConfig{SlurmBackend: "restd", SlurmRestdBaseURL: server.URL}}, manager, nil)
	rows, partial, err := svc.AllJobs(context.Background(), AllJobsParams{ClusterName: "first", Username: "alice", IsAdmin: true})
	if err != nil || partial || len(rows) != 2 {
		t.Fatalf("rows=%d partial=%v err=%v", len(rows), partial, err)
	}
	want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339)
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[row["jobId"].(string)] = row
	}
	if got := byID["7"]["jobStartTime"]; got != want {
		t.Fatalf("7 jobStartTime=%v want %q", got, want)
	}
	if got := byID["8"]["jobStartTime"]; got != "" {
		t.Fatalf("未开始作业应为空串：8 jobStartTime=%v", got)
	}
}
