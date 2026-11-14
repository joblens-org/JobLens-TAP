package vizapi

// jobs_test.go 移植 legacy/backend/tests/test_query_job_endpoint.py 的端点断言，
// 并补充 user_groups 三来源 / 越权防护、query_clusters 隐藏过滤、health/es_health/
// ready 的 envelope 形态断言。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
)

func init() { gin.SetMode(gin.TestMode) }

// newTestRouter 构造内置 RegisterJobRoutes 的测试路由（/api/v2 前缀）。
func newTestRouter(t *testing.T, cfg *config.Config, configure func(*jobHandler)) *gin.Engine {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{}
	}
	cfg.Viz.Normalize()
	r := gin.New()
	h := newJobHandler(JobDeps{Config: cfg, Cluster: nil})
	if configure != nil {
		configure(h)
	}
	h.register(r.Group("/api/v2"))
	return r
}

func doGet(t *testing.T, r *gin.Engine, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v (body=%s)", path, err, w.Body.String())
	}
	return w.Code, body
}

func dataObject(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 非对象：%#v", body["data"])
	}
	return data
}

func jobFixtures(n int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, map[string]any{
			"jobId":            itoaViz(i) + ".0",
			"jobStatus":        "RUNNING",
			"jobSubmitTime":    "2026-08-23 10:00:00",
			"jobStartTime":     "",
			"JobNodeList":      "",
			"owner":            "alice",
			"HepJob_RealGroup": "juno",
			"HepJob_JobType":   "container",
		})
	}
	return out
}

func itoaViz(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}

// withResolveAndJobs 注入集群解析与作业查询接缝。
func withResolveAndJobs(h *jobHandler, query jobs.UserJobsFunc) {
	h.service.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{Name: name, DisplayName: name, Type: "condor"}, nil
	}
	h.service.QueryUserJobs = query
}

// ---- query_job ----

func TestQueryJobResponseShape(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return jobFixtures(5), false, nil
		})
	})
	code, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10")
	if code != http.StatusOK {
		t.Fatalf("code=%d", code)
	}
	if body["status"] != "200" {
		t.Fatalf("status=%v", body["status"])
	}
	data := dataObject(t, body)
	if _, ok := data["totalJobList"]; ok {
		t.Fatal("不得出现 totalJobList")
	}
	if _, ok := data["joblist"]; !ok {
		t.Fatal("缺少 joblist")
	}
	if data["total"].(float64) != 5 {
		t.Fatalf("total=%v", data["total"])
	}
}

func TestQueryJobServerSidePagination(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return jobFixtures(25), false, nil
		})
	})
	_, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=2&limit=10")
	data := dataObject(t, body)
	if len(data["joblist"].([]any)) != 10 || data["total"].(float64) != 25 {
		t.Fatalf("data=%v", data)
	}
}

func TestQueryJobCachePreventsSecondBackendCall(t *testing.T) {
	var calls int32
	cfg := &config.Config{}
	cfg.Viz.JobQueryCacheTTL = 20
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			atomic.AddInt32(&calls, 1)
			return jobFixtures(1), false, nil
		})
	})
	doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10")
	doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10")
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestQueryJobForceRefreshBypassesCache(t *testing.T) {
	var calls int32
	cfg := &config.Config{}
	cfg.Viz.JobQueryCacheTTL = 20
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			atomic.AddInt32(&calls, 1)
			return jobFixtures(1), false, nil
		})
	})
	doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10")
	doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10&force_refresh=true")
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestQueryJobStatusFilterAndStats(t *testing.T) {
	jobsList := []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 10:00:00"},
		{"jobId": "2.0", "jobStatus": "IDLE", "jobSubmitTime": "2026-08-23 10:00:00"},
		{"jobId": "3.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 10:00:00"},
	}
	r := newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return jobsList, false, nil
		})
	})
	_, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10&status=RUNNING")
	data := dataObject(t, body)
	stats := data["stats"].(map[string]any)
	if data["total"].(float64) != 2 || stats["running"].(float64) != 2 || stats["idle"].(float64) != 0 {
		t.Fatalf("data=%v", data)
	}
}

func TestQueryJobJobIDSubstring(t *testing.T) {
	jobsList := []map[string]any{
		{"jobId": "4.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 10:00:00"},
		{"jobId": "4.1", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 10:00:00"},
		{"jobId": "40.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 10:00:00"},
		{"jobId": "5.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 10:00:00"},
	}
	r := newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return jobsList, false, nil
		})
	})
	_, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10&job_id=4")
	if dataObject(t, body)["total"].(float64) != 3 {
		t.Fatalf("body=%v", body)
	}
}

func TestQueryJobWorkNodeSubstring(t *testing.T) {
	jobsList := []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "JobNodeList": "slot1@node01.example.com", "jobSubmitTime": "2026-08-23 10:00:00"},
		{"jobId": "2.0", "jobStatus": "RUNNING", "JobNodeList": "slot1@node02.example.com", "jobSubmitTime": "2026-08-23 10:00:00"},
	}
	r := newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return jobsList, false, nil
		})
	})
	_, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10&work_node=node02")
	data := dataObject(t, body)
	if data["total"].(float64) != 1 {
		t.Fatalf("data=%v", data)
	}
	first := data["joblist"].([]any)[0].(map[string]any)
	if first["jobId"] != "2.0" {
		t.Fatalf("joblist=%v", data["joblist"])
	}
}

func TestQueryJobSubmitTimeRange(t *testing.T) {
	jobsList := []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 09:00:00"},
		{"jobId": "2.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 12:00:00"},
		{"jobId": "3.0", "jobStatus": "RUNNING", "jobSubmitTime": "2026-08-23 15:00:00"},
	}
	r := newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return jobsList, false, nil
		})
	})
	for _, tc := range []struct{ name, start, end string }{
		{"legacy_shanghai", "2026-08-23 10:00:00", "2026-08-23 13:00:00"},
		{"paris", "2026-08-23T04:00:00+02:00", "2026-08-23T07:00:00+02:00"},
		{"utc", "2026-08-23T02:00:00Z", "2026-08-23T05:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := url.Values{"cluster_name": {"c"}, "page": {"1"}, "limit": {"10"}, "submit_time_start": {tc.start}, "submit_time_end": {tc.end}}
			_, body := doGet(t, r, "/api/v2/joblens/query_job?"+params.Encode())
			data := dataObject(t, body)
			if data["total"].(float64) != 1 {
				t.Fatalf("data=%v", data)
			}
			if data["joblist"].([]any)[0].(map[string]any)["jobId"] != "2.0" {
				t.Fatalf("joblist=%v", data["joblist"])
			}
		})
	}
}

func TestQueryJobMissingRequiredParams(t *testing.T) {
	r := newTestRouter(t, nil, nil)
	code, _ := doGet(t, r, "/api/v2/joblens/query_job")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("code=%d want 422", code)
	}
}

// ---- query_clusters / hidden ----

func clusterMetaJSON(name, typ, alias string, tags ...string) map[string]any {
	return map[string]any{
		"cluster_name": name,
		"cluster_type": typ,
		"tags":         tags,
		"alias":        alias,
		"enabled":      true,
		"extra":        map[string]any{"es_url": "http://es-" + name},
	}
}

func newClusterManager(t *testing.T, clusters []map[string]any) *cluster.Manager {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": clusters, "total": len(clusters)})
	}))
	t.Cleanup(srv.Close)
	mgr := cluster.NewManager(srv.URL, time.Minute)
	if err := mgr.InitialFetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	return mgr
}

// newManagerRouter 用真实 Manager 构造路由（验证隐藏过滤走完整链路）。
func newManagerRouter(t *testing.T, mgr *cluster.Manager, hidden []string, query jobs.UserJobsFunc) *gin.Engine {
	t.Helper()
	cfg := &config.Config{}
	cfg.Viz.HiddenClusters = hidden
	cfg.Viz.Normalize()
	r := gin.New()
	h := newJobHandler(JobDeps{Config: cfg, Cluster: mgr})
	if query != nil {
		h.service.QueryUserJobs = query
	}
	h.register(r.Group("/api/v2"))
	return r
}

func TestQueryClustersFiltersHidden(t *testing.T) {
	mgr := newClusterManager(t, []map[string]any{
		clusterMetaJSON("c1", "condor", "Alias1", "t1"),
		clusterMetaJSON("c2", "slurm", "Alias2", "t2"),
	})
	r := newManagerRouter(t, mgr, []string{"c2"}, nil)
	code, body := doGet(t, r, "/api/v2/joblens/query_clusters")
	if code != http.StatusOK {
		t.Fatalf("code=%d", code)
	}
	list, ok := body["data"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("data=%v", body["data"])
	}
	first := list[0].(map[string]any)
	if first["name"] != "c1" || first["display_name"] != "Alias1" || first["type"] != "condor" {
		t.Fatalf("first=%v", first)
	}
	if _, ok := body["meta"]; !ok {
		t.Fatal("新信封应含 meta")
	}
}

func TestQueryClustersHidesByAlias(t *testing.T) {
	mgr := newClusterManager(t, []map[string]any{
		clusterMetaJSON("c1", "condor", "Alias1", "t1"),
		clusterMetaJSON("c2", "slurm", "Alias2", "t2"),
	})
	r := newManagerRouter(t, mgr, []string{"Alias1"}, nil)
	_, body := doGet(t, r, "/api/v2/joblens/query_clusters")
	list := body["data"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["name"] != "c2" {
		t.Fatalf("data=%v", body["data"])
	}
}

func TestQueryJobHiddenClusterReturns404SoftStatus(t *testing.T) {
	mgr := newClusterManager(t, []map[string]any{clusterMetaJSON("c2", "condor", "", "t2")})
	r := newManagerRouter(t, mgr, []string{"c2"}, nil)
	code, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c2&page=1&limit=10")
	if code != http.StatusOK || body["status"] != "404" {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["data"] != "" {
		t.Fatalf("404 data 应为空串：%v", body["data"])
	}
}

// ---- user_groups / 越权防护 ----

func TestUserGroupsUsesSessionGroupsForNonAdmin(t *testing.T) {
	// disabled 模式 → 匿名非 admin；即便携带 target_username，也必须用会话组（空），
	// 且绝不触发远端查询（越权防护 CWE-639）。
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "S00", "data": map[string]any{"groups": []any{"evil"}}})
	}))
	defer srv.Close()

	cfg := &config.Config{}
	cfg.Viz.UserGroupsURL = srv.URL
	cfg.Viz.AuthServiceSecret = "sec"
	cfg.Viz.AuthMode = "disabled"
	r := newTestRouter(t, cfg, nil)

	_, body := doGet(t, r, "/api/v2/joblens/user_groups?cluster_name=c1&target_username=bob")
	data := dataObject(t, body)
	groups, _ := data["userGroups"].([]any)
	if len(groups) != 0 {
		t.Fatalf("非 admin 不应返回目标用户组：%v", groups)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("非 admin 不应触发远端查询：hits=%d", got)
	}
}

func TestUserGroupsAdminTargetQueriesRemote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "S00", "data": map[string]any{"groups": []any{"bob-group", "shared"}}})
	}))
	defer srv.Close()

	cfg := &config.Config{}
	cfg.Viz.UserGroupsURL = srv.URL
	cfg.Viz.AuthServiceSecret = "sec"
	cfg.Viz.AuthMode = "dev"
	r := newTestRouter(t, cfg, nil)

	_, body := doGet(t, r, "/api/v2/joblens/user_groups?cluster_name=c1&target_username=bob")
	data := dataObject(t, body)
	groups := data["userGroups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("groups=%v", groups)
	}
	first := groups[0].(map[string]any)
	if first["group"] != "bob-group" || first["cluster_name"] != "c1" {
		t.Fatalf("first=%v", first)
	}
}

func TestUserGroupsSessionGroupsForAdminSelf(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := newTestRouter(t, cfg, nil)
	_, body := doGet(t, r, "/api/v2/joblens/user_groups?cluster_name=c1")
	data := dataObject(t, body)
	groups := data["userGroups"].([]any)
	if len(groups) != 1 || groups[0].(map[string]any)["group"] != "dev-group" {
		t.Fatalf("groups=%v", groups)
	}
}

func TestUserGroupsMissingClusterName422(t *testing.T) {
	r := newTestRouter(t, nil, nil)
	code, body := doGet(t, r, "/api/v2/joblens/user_groups")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("code=%d want 422 body=%v", code, body)
	}
	detail, ok := body["detail"].([]any)
	if !ok || len(detail) != 1 {
		t.Fatalf("detail=%#v", body["detail"])
	}
	item, ok := detail[0].(map[string]any)
	if !ok {
		t.Fatalf("detail item=%#v", detail[0])
	}
	if item["type"] != "missing" || item["msg"] != "Field required" || item["input"] != nil {
		t.Fatalf("item=%v", item)
	}
	loc, ok := item["loc"].([]any)
	if !ok || len(loc) != 2 || loc[0] != "query" || loc[1] != "cluster_name" {
		t.Fatalf("loc=%#v", item["loc"])
	}
}

func TestUserGroupsRemoteFailureReturnsBareList(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev" // admin + target → 远端查询，但未配置 URL → 失败
	r := newTestRouter(t, cfg, nil)
	_, body := doGet(t, r, "/api/v2/joblens/user_groups?cluster_name=c1&target_username=bob")
	if body["status"] != "500" {
		t.Fatalf("status=%v", body["status"])
	}
	data, ok := body["data"].([]any)
	if !ok || len(data) != 0 {
		t.Fatalf("失败 data 应为裸 []：%#v", body["data"])
	}
}

// ---- query_services ----

func TestQueryServicesForwardsRegistryResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"services":[{"name":"tap","url":"http://tap"}]}`))
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Viz.RegistryServicesURL = srv.URL
	r := newTestRouter(t, cfg, nil)

	_, body := doGet(t, r, "/api/v2/joblens/query_services")
	if body["status"] != "200" || body["msg"] != "success" {
		t.Fatalf("body=%v", body)
	}
	data := dataObject(t, body)
	if _, ok := data["services"]; !ok {
		t.Fatalf("data=%v", data)
	}
}

// ---- health / es_health / ready 的测试已随端点收敛删除 ----
// 统一 health 端点由 cmd/joblens 注册（/health 与 /api/v2/joblens/health 双入口），
// 响应固定 {"status":"healthy"}，不再有 es_health/ready。

// ---- cluster_overview（方案 v4.1 Task 3）----

// overviewJobRows 构造 3 RUNNING（两 type 两 host 两 group）+ 1 IDLE + 1 HOLDING
// 的作业行（含 HepJob_JobType 空串回退 jobType 的行，覆盖 jobTypeOf 口径）。
func overviewJobRows() []map[string]any {
	return []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "HepJob_JobType": "jupyter", "jobType": "ignored", "JobNodeList": "slot1@node01.example.com", "owner": "alice", "HepJob_RealGroup": "juno"},
		{"jobId": "2.0", "jobStatus": "RUNNING", "HepJob_JobType": "", "jobType": "jupyter", "JobNodeList": "slot1@node01.example.com", "owner": "alice", "HepJob_RealGroup": "juno"},
		{"jobId": "3.0", "jobStatus": "RUNNING", "HepJob_JobType": "simulation", "jobType": "", "JobNodeList": "slot1@node02.example.com", "owner": "bob", "HepJob_RealGroup": "cms"},
		{"jobId": "4.0", "jobStatus": "IDLE", "HepJob_JobType": "jupyter", "jobType": "", "JobNodeList": "", "owner": "bob", "HepJob_RealGroup": "cms"},
		{"jobId": "5.0", "jobStatus": "HOLDING", "HepJob_JobType": "", "jobType": "jupyter", "JobNodeList": "slot1@node02.example.com", "owner": "carol", "HepJob_RealGroup": "juno"},
	}
}

func withOverviewJobs(h *jobHandler, rows []map[string]any) {
	withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		return rows, false, nil
	})
}

// nameCountItems 断言分布为数组并取出元素对象。
func nameCountItems(t *testing.T, value any) []map[string]any {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("分布非数组：%#v", value)
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("分布元素非对象：%#v", item)
		}
		out = append(out, obj)
	}
	return out
}

func assertNameCount(t *testing.T, label string, got []map[string]any, index int, name string, count float64) {
	t.Helper()
	if index >= len(got) {
		t.Fatalf("%s 长度 %d 不足 index %d：%#v", label, len(got), index, got)
	}
	if got[index]["name"] != name || got[index]["count"] != count {
		t.Fatalf("%s[%d] = %v, want {%s %v}", label, index, got[index], name, count)
	}
}

func assertOverviewStats(t *testing.T, data map[string]any, want map[string]float64) {
	t.Helper()
	stats, ok := data["stats"].(map[string]any)
	if !ok {
		t.Fatalf("stats=%#v", data["stats"])
	}
	for key, wantValue := range want {
		if stats[key] != wantValue {
			t.Fatalf("stats.%s=%v want %v", key, stats[key], wantValue)
		}
	}
}

// 计数与分布：total=5；stats 全状态口径（running3/idle1/holding1）；三个分布只含
// RUNNING 两桶且 count 降序（短主机名取 node01/node02）。
func TestClusterOverviewCountsAndDistributions(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) { withOverviewJobs(h, overviewJobRows()) })
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c1")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if _, ok := body["meta"]; !ok {
		t.Fatal("新信封应含 meta")
	}
	data := dataObject(t, body)
	if data["total"] != float64(5) {
		t.Fatalf("total=%v want 5", data["total"])
	}
	assertOverviewStats(t, data, map[string]float64{"total": 5, "running": 3, "idle": 1, "holding": 1, "completed": 0, "other": 0})
	byJobType := nameCountItems(t, data["by_job_type"])
	if len(byJobType) != 2 {
		t.Fatalf("by_job_type 应只含 RUNNING 的两 type：%#v", byJobType)
	}
	assertNameCount(t, "by_job_type", byJobType, 0, "jupyter", 2)
	assertNameCount(t, "by_job_type", byJobType, 1, "simulation", 1)
	byHost := nameCountItems(t, data["by_host"])
	if len(byHost) != 2 {
		t.Fatalf("by_host 应只含 RUNNING 的两 host：%#v", byHost)
	}
	assertNameCount(t, "by_host", byHost, 0, "node01", 2)
	assertNameCount(t, "by_host", byHost, 1, "node02", 1)
	byGroup := nameCountItems(t, data["by_group"])
	if len(byGroup) != 2 {
		t.Fatalf("by_group 应只含 RUNNING 的两 group：%#v", byGroup)
	}
	assertNameCount(t, "by_group", byGroup, 0, "juno", 2)
	assertNameCount(t, "by_group", byGroup, 1, "cms", 1)
}

// top 20 + 排序：21 个 type 桶（alpha×2 + t01..t20 各×1）截断到 20——count 降序
// （alpha 在首）、同数 name 升序（t01..t19）、t20 被截断。
func TestClusterOverviewTopTwentyAndTieOrder(t *testing.T) {
	rows := []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "HepJob_JobType": "alpha", "JobNodeList": "slot1@node01.example.com", "owner": "alice", "HepJob_RealGroup": "juno"},
		{"jobId": "2.0", "jobStatus": "RUNNING", "HepJob_JobType": "alpha", "JobNodeList": "slot1@node01.example.com", "owner": "alice", "HepJob_RealGroup": "juno"},
	}
	for i := 1; i <= 20; i++ {
		rows = append(rows, map[string]any{
			"jobId":            fmt.Sprintf("%d.0", i+2),
			"jobStatus":        "RUNNING",
			"HepJob_JobType":   fmt.Sprintf("t%02d", i),
			"JobNodeList":      "slot1@node01.example.com",
			"owner":            "alice",
			"HepJob_RealGroup": "juno",
		})
	}
	r := newTestRouter(t, nil, func(h *jobHandler) { withOverviewJobs(h, rows) })
	_, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c1")
	byJobType := nameCountItems(t, dataObject(t, body)["by_job_type"])
	if len(byJobType) != 20 {
		t.Fatalf("by_job_type 应截断到 20：%d", len(byJobType))
	}
	assertNameCount(t, "by_job_type", byJobType, 0, "alpha", 2)
	for i := 1; i < 20; i++ {
		assertNameCount(t, "by_job_type", byJobType, i, fmt.Sprintf("t%02d", i), 1)
	}
	for _, item := range byJobType {
		if item["name"] == "t20" {
			t.Fatalf("t20 应被 top20 截断：%#v", byJobType)
		}
	}
}

// 无会话 401：external_ticket 模式无会话 → {"detail":"No valid session"}，
// 且不触发任何查询（对齐 queryJob 的 currentUsername 门卫）。
func TestClusterOverviewNoSession401(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "external_ticket"
	var queried bool
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			queried = true
			return nil, false, nil
		})
	})
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c1")
	if code != http.StatusUnauthorized {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] != "No valid session" {
		t.Fatalf("detail=%v", body["detail"])
	}
	if queried {
		t.Fatal("401 不应触发查询")
	}
}

// 集群不存在/被隐藏 404：真实 Manager + 隐藏列表（完整链路），同 queryJob 的
// ClusterNotFoundError 分支语义（此处为新信封端点的真实 HTTP 状态码）。
func TestClusterOverviewHiddenCluster404(t *testing.T) {
	mgr := newClusterManager(t, []map[string]any{clusterMetaJSON("c2", "condor", "", "t2")})
	r := newManagerRouter(t, mgr, []string{"c2"}, nil)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c2")
	if code != http.StatusNotFound {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] == nil {
		t.Fatalf("detail=%v", body["detail"])
	}
}

// 上游故障 502：condor restd 后端缺 pool（requirePool 拒绝）→ 非 ClusterNotFound
// 错误按上游故障 502（Task 3 错误码契约）。
func TestClusterOverviewUpstreamFailure502(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) {
		cfg := &config.Config{}
		cfg.Viz.CondorBackend = "restd"
		svc := jobs.NewService(cfg, nil, nil)
		svc.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
			// Entry.Pool 为空：restd 后端的集群级查询前置校验失败（上游配置故障）。
			return &jobs.ResolvedCluster{
				Meta: &model.ClusterMeta{Name: "c", Type: "condor", Tags: []string{"s1"}},
				Name: "c", Type: "condor", Tags: []string{"s1"},
			}, nil
		}
		h.service = svc
	})
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusBadGateway {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] == nil {
		t.Fatalf("detail=%v", body["detail"])
	}
}

// overviewClassad 构造 restd classad（jobstatus：2=RUNNING）。
func overviewClassad(clusterID int, owner, jobType, group, remotehost string, qdate int) map[string]any {
	return map[string]any{
		"clusterid":        clusterID,
		"procid":           0,
		"owner":            owner,
		"qdate":            qdate,
		"jobstatus":        2,
		"hepjob_jobtype":   jobType,
		"hepjob_realgroup": group,
		"remotehost":       remotehost,
	}
}

// overviewRESTDServer 返回伪 htcondor-restd：/v1/jobs/{tag} 按 byTag 回放 classad，
// /v1/status 回放 startd（admin 路径的节点查询）。
func overviewRESTDServer(t *testing.T, byTag map[string][]map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[{"classad":{"name":"slot1@node-a","state":"Claimed"}}]`))
			return
		}
		tag := strings.TrimPrefix(r.URL.Path, "/v1/jobs/")
		classads, ok := byTag[tag]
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
}

// overviewAdminRouter 构造 dev 会话（dev-user，admin，组 dev-group）+ 双 tag condor
// 集群的真实 jobs.Service 路由（走真实 restd 编排，隔离调度器上游）。
func overviewAdminRouter(t *testing.T, cfg *config.Config, groupMap map[string]string, srvURL string) *gin.Engine {
	t.Helper()
	cfg.Viz.CondorBackend = "restd"
	cfg.Viz.CondorRestdBaseURL = srvURL
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		svc := jobs.NewService(h.deps.Config, nil, nil)
		svc.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{
				Meta:  &model.ClusterMeta{Name: "c", Type: "condor", Tags: []string{"tagA", "tagB"}},
				Entry: cluster.MappingEntry{Pool: "p", GroupScheddMap: groupMap},
				Name:  "c", Type: "condor", Tags: []string{"tagA", "tagB"},
			}, nil
		}
		h.service = svc
	})
	return r
}

// admin 未代查（allUsers）：会话组只映射 tagA，总览必须覆盖集群全部配置 tag——
// 仅 tagB 持有的 gb-group/nodeB/simulation 作业计入统计与分布。
func TestClusterOverviewAdminAllUsersCoversTagB(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := overviewRESTDServer(t, map[string][]map[string]any{
		"tagA": {
			overviewClassad(1, "alice", "jupyter", "ga-group", "slot1@nodeA.example.com", 1000),
			overviewClassad(2, "alice", "jupyter", "ga-group", "slot1@nodeA.example.com", 1001),
		},
		"tagB": {
			overviewClassad(3, "bob", "simulation", "gb-group", "slot1@nodeB.example.com", 1002),
		},
	})
	defer srv.Close()

	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := overviewAdminRouter(t, cfg, map[string]string{"dev-group": "tagA"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["total"] != float64(3) {
		t.Fatalf("allUsers 应覆盖两 tag 共 3 条：total=%v", data["total"])
	}
	assertOverviewStats(t, data, map[string]float64{"total": 3, "running": 3, "idle": 0, "holding": 0, "completed": 0, "other": 0})
	byGroup := nameCountItems(t, data["by_group"])
	assertNameCount(t, "by_group", byGroup, 0, "ga-group", 2)
	assertNameCount(t, "by_group", byGroup, 1, "gb-group", 1)
	byHost := nameCountItems(t, data["by_host"])
	assertNameCount(t, "by_host", byHost, 0, "nodeA", 2)
	assertNameCount(t, "by_host", byHost, 1, "nodeB", 1)
	byJobType := nameCountItems(t, data["by_job_type"])
	assertNameCount(t, "by_job_type", byJobType, 0, "jupyter", 2)
	assertNameCount(t, "by_job_type", byJobType, 1, "simulation", 1)
}

// admin 代查：收窄到目标用户 bob 及其有效组（g-b → tagB）——只统计 bob 的作业，
// 不包含 alice 的 tagA 行。
func TestClusterOverviewAdminProxyOnlyTargetUser(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := overviewRESTDServer(t, map[string][]map[string]any{
		"tagA": {
			overviewClassad(1, "alice", "jupyter", "ga-group", "slot1@nodeA.example.com", 1000),
		},
		"tagB": {
			overviewClassad(3, "bob", "simulation", "gb-group", "slot1@nodeB.example.com", 1002),
		},
	})
	defer srv.Close()
	groupsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "S00", "data": map[string]any{"groups": []any{"g-b"}}})
	}))
	defer groupsSrv.Close()

	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	cfg.Viz.UserGroupsURL = groupsSrv.URL
	cfg.Viz.AuthServiceSecret = "sec"
	r := overviewAdminRouter(t, cfg, map[string]string{"g-a": "tagA", "g-b": "tagB"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c&target_username=bob")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["total"] != float64(1) {
		t.Fatalf("代查应只含目标用户 bob：total=%v", data["total"])
	}
	assertOverviewStats(t, data, map[string]float64{"total": 1, "running": 1, "idle": 0, "holding": 0, "completed": 0, "other": 0})
	byGroup := nameCountItems(t, data["by_group"])
	if len(byGroup) != 1 || byGroup[0]["name"] != "gb-group" {
		t.Fatalf("代查分布不应包含 alice 的组：%#v", byGroup)
	}
	byJobType := nameCountItems(t, data["by_job_type"])
	assertNameCount(t, "by_job_type", byJobType, 0, "simulation", 1)
}

// ---- cluster_overview B2：admin 来源完整性（502 / data.partial）----

// admin allUsers 全部来源作业查询失败 → 502 可重试上游错误（不再把全部失败
// 折叠成空总览 200/0）。
func TestClusterOverviewAdminAllSourcesFail502(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.Error(w, "offline", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := overviewAdminRouter(t, cfg, map[string]string{"dev-group": "tagA"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusBadGateway {
		t.Fatalf("全部来源失败应 502：code=%d body=%v", code, body)
	}
	if body["detail"] == nil {
		t.Fatalf("detail=%v", body["detail"])
	}
}

// 一成功一失败 → 200 + data.partial=true（向后兼容可选字段，仅 partial 时输出），
// 成功来源的作业仍计入统计。
func TestClusterOverviewPartialTrueOnPartialSources(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if strings.TrimPrefix(r.URL.Path, "/v1/jobs/") == "tagB" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		payload := []any{map[string]any{"classad": overviewClassad(1, "alice", "jupyter", "ga-group", "slot1@nodeA.example.com", 1000)}}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := overviewAdminRouter(t, cfg, map[string]string{"dev-group": "tagA"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("部分失败应 200：code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["partial"] != true {
		t.Fatalf("部分失败应输出 data.partial=true：%v", data)
	}
	if data["total"] != float64(1) {
		t.Fatalf("成功来源作业应计入：total=%v", data["total"])
	}
}

// 完整快照不得出现 partial 键（omitempty 向后兼容：旧消费方看不到新键）。
func TestClusterOverviewCompleteSnapshotOmitsPartialKey(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := overviewRESTDServer(t, map[string][]map[string]any{
		"tagA": {overviewClassad(1, "alice", "jupyter", "ga-group", "slot1@nodeA.example.com", 1000)},
		"tagB": {overviewClassad(3, "bob", "simulation", "gb-group", "slot1@nodeB.example.com", 1002)},
	})
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := overviewAdminRouter(t, cfg, map[string]string{"dev-group": "tagA"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if _, exists := dataObject(t, body)["partial"]; exists {
		t.Fatalf("完整快照不应出现 partial 键：%v", body["data"])
	}
}

// ---- running_jobs_live（方案 v4.1 Task 4）----

// fakeLive 是 liveService 接缝的测试替身：记录调用入参并回放固定样本/错误。
type fakeLive struct {
	calls int
	rc    *jobs.ResolvedCluster
	refs  []monitor.JobRef
	rows  []monitor.JobLive
	err   error

	peakCalls int
	peakRefs  []monitor.PeakRef
	peaks     []monitor.JobPeak
	peakErr   error
}

func (f *fakeLive) LatestByJobs(_ context.Context, rc *jobs.ResolvedCluster, refs []monitor.JobRef) ([]monitor.JobLive, error) {
	f.calls++
	f.rc = rc
	f.refs = append([]monitor.JobRef(nil), refs...)
	return f.rows, f.err
}

func (f *fakeLive) PeakByJobs(_ context.Context, rc *jobs.ResolvedCluster, refs []monitor.PeakRef) ([]monitor.JobPeak, error) {
	f.peakCalls++
	f.rc = rc
	f.peakRefs = append([]monitor.PeakRef(nil), refs...)
	return f.peaks, f.peakErr
}

// liveJobRows 构造 RUNNING（有样本/无样本各一，job_type 覆盖 HepJob_JobType 与
// jobType 回退两种口径）+ 1 IDLE 的调度器作业行。
func liveJobRows() []map[string]any {
	return []map[string]any{
		{
			"jobId": "21601.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "wzycc", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "slot1@node01.example.com", "jobStartTime": "2026-11-03T09:00:00+08:00",
		},
		{
			"jobId": "21602.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "", "jobType": "simulation",
			"HepJob_RealGroup": "cms", "JobNodeList": "slot1@node02.example.com",
			"jobStartTime": "2026-11-03T09:30:00+08:00",
		},
		{
			"jobId": "21603.0", "jobStatus": "IDLE", "_cluster_tag": "tagA",
			"owner": "bob", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "", "jobStartTime": "",
		},
	}
}

// newLiveRouter 构造 running_jobs_live 测试路由：注入 AllJobs 行与 live fake。
func newLiveRouter(t *testing.T, rows []map[string]any, fake *fakeLive) *gin.Engine {
	t.Helper()
	return newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return rows, false, nil
		})
		h.live = fake
	})
}

// liveResponseRows 断言响应为新信封并取出 jobs 行数组。
func liveResponseRows(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	data := dataObject(t, body)
	items, ok := data["jobs"].([]any)
	if !ok {
		t.Fatalf("jobs 非数组：%#v", data["jobs"])
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("jobs 元素非对象：%#v", item)
		}
		out = append(out, obj)
	}
	return out
}

// 基础字段 + live 字段内联：有样本行完整合并（job_type 走 HepJob_JobType 口径、
// host 取短主机名）；无样本 RUNNING 行 live 字段零值、两采样时间为空但仍返回；
// IDLE 不出现；refs 为服务端授权配对（复合键 (tag, jobid) 顺序与行序一致）。
func TestRunningJobsLiveMergesBaseAndLiveFields(t *testing.T) {
	fake := &fakeLive{rows: []monitor.JobLive{{
		JobID: "21601.0", Tag: "tagA",
		CPUPercent: 250, MemMB: 2, Connections: 2, PID: "4320",
		CPUSampleTime: "2026-11-03T09:00:10+08:00", NetSampleTime: "2026-11-03T09:00:11+08:00",
	}}}
	r := newLiveRouter(t, liveJobRows(), fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c1")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if _, ok := body["meta"]; !ok {
		t.Fatal("新信封应含 meta")
	}
	rows := liveResponseRows(t, body)
	if len(rows) != 2 {
		t.Fatalf("应只含两条 RUNNING（IDLE 不出现）：%v", rows)
	}
	first := rows[0]
	wantFirst := map[string]any{
		"job_id": "21601.0", "cluster_tag": "tagA", "owner": "wzycc",
		"job_type": "jupyter", "group": "juno", "host": "node01",
		"job_start_time": "2026-11-03T09:00:00+08:00",
		"cpu_percent":    float64(250), "mem_mb": float64(2), "connections": float64(2),
		"pid":             "4320",
		"cpu_sample_time": "2026-11-03T09:00:10+08:00", "net_sample_time": "2026-11-03T09:00:11+08:00",
	}
	for key, want := range wantFirst {
		if first[key] != want {
			t.Fatalf("jobs[0].%s = %v, want %v", key, first[key], want)
		}
	}
	second := rows[1]
	wantSecond := map[string]any{
		"job_id": "21602.0", "cluster_tag": "tagA", "owner": "alice",
		"job_type": "simulation", "group": "cms", "host": "node02",
		"job_start_time": "2026-11-03T09:30:00+08:00",
		"cpu_percent":    float64(0), "mem_mb": float64(0), "connections": float64(0),
		"pid": "", "cpu_sample_time": "", "net_sample_time": "",
	}
	for key, want := range wantSecond {
		if second[key] != want {
			t.Fatalf("jobs[1].%s = %v, want %v", key, second[key], want)
		}
	}
	if fake.calls != 1 {
		t.Fatalf("live 调用次数=%d", fake.calls)
	}
	if fake.rc == nil {
		t.Fatal("应传入解析后的 rc")
	}
	wantRefs := []monitor.JobRef{{JobID: "21601.0", Tag: "tagA"}, {JobID: "21602.0", Tag: "tagA"}}
	if !reflect.DeepEqual(fake.refs, wantRefs) {
		t.Fatalf("refs=%v want %v", fake.refs, wantRefs)
	}
	// peakRefs：有开始时间的 RUNNING 行进峰值查询（Since=jobStartTime），无开始
	// 时间/IDLE 不进。
	wantPeakRefs := []monitor.PeakRef{
		{JobID: "21601.0", Tag: "tagA", Since: "2026-11-03T09:00:00+08:00"},
		{JobID: "21602.0", Tag: "tagA", Since: "2026-11-03T09:30:00+08:00"},
	}
	if !reflect.DeepEqual(fake.peakRefs, wantPeakRefs) {
		t.Fatalf("peakRefs=%v want %v", fake.peakRefs, wantPeakRefs)
	}
}

// 申请内存 + 峰值内存（2026-11 R2）：mem_request_mb 透传调度器行（>0 才出现）；
// 峰值 = max(ES 自开始最大值, 当前最新样本)——无峰值结果的行由最新样本兜底，
// 两者皆 0 时 omitempty 缺席；峰值查询失败降级（端点 200，mem_peak_mb 缺席）。
func TestRunningJobsLiveMemRequestAndPeak(t *testing.T) {
	rows := []map[string]any{
		{
			"jobId": "1.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "jupyter",
			"jobStartTime": "2026-11-03T09:00:00+08:00", "mem_request_mb": float64(2048),
		},
		{
			"jobId": "2.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "bob", "HepJob_JobType": "vnc",
			"jobStartTime": "2026-11-03T09:30:00+08:00",
		},
	}
	fake := &fakeLive{
		rows: []monitor.JobLive{
			{JobID: "1.0", Tag: "tagA", CPUPercent: 10, MemMB: 1024, CPUSampleTime: "t"},
			{JobID: "2.0", Tag: "tagA", CPUPercent: 20, MemMB: 3000, CPUSampleTime: "t"},
		},
		peaks: []monitor.JobPeak{{JobID: "1.0", Tag: "tagA", MemMaxMB: 4096}},
	}
	r := newLiveRouter(t, rows, fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c1")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	got := liveResponseRows(t, body)
	if len(got) != 2 {
		t.Fatalf("应有两行：%v", got)
	}
	// 行 1：申请内存透传；峰值取 max(4096, 1024)=4096（缓存值更高）。
	if got[0]["mem_request_mb"] != float64(2048) {
		t.Fatalf("mem_request_mb = %v, want 2048", got[0]["mem_request_mb"])
	}
	if got[0]["mem_peak_mb"] != float64(4096) {
		t.Fatalf("mem_peak_mb = %v, want 4096", got[0]["mem_peak_mb"])
	}
	// 行 2：无申请内存键；无峰值结果 → 最新样本兜底 3000（峰值单调不减）。
	if _, exists := got[1]["mem_request_mb"]; exists {
		t.Fatalf("无申请内存不应出现该键：%v", got[1])
	}
	if got[1]["mem_peak_mb"] != float64(3000) {
		t.Fatalf("mem_peak_mb = %v, want 3000（最新样本兜底）", got[1]["mem_peak_mb"])
	}
}

// 峰值查询失败降级：端点仍 200、基础与最新样本字段完整，mem_peak_mb 缺席
// （峰值为增强字段，不让整个 live 端点 502）。
func TestRunningJobsLivePeakErrorDegrades(t *testing.T) {
	fake := &fakeLive{
		rows:    []monitor.JobLive{{JobID: "21601.0", Tag: "tagA", CPUPercent: 10, MemMB: 512, CPUSampleTime: "t"}},
		peakErr: errors.New("es down"),
	}
	r := newLiveRouter(t, liveJobRows(), fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c1")
	if code != http.StatusOK {
		t.Fatalf("峰值失败应降级 200，实际 %d body=%v", code, body)
	}
	rows := liveResponseRows(t, body)
	if len(rows) == 0 {
		t.Fatal("行不应丢失")
	}
	if rows[0]["mem_mb"] != float64(512) {
		t.Fatalf("最新样本不受峰值降级影响：%v", rows[0]["mem_mb"])
	}
	for _, row := range rows {
		if _, exists := row["mem_peak_mb"]; exists {
			t.Fatalf("峰值失败时 mem_peak_mb 应缺席：%v", row)
		}
	}
}

// 双 tag 同 jobid：join 一律复合键 [cluster_tag, job_id]，两行都保留且各取各的
// 样本（CPU/PID 不在双 tag 间串数据）。
func TestRunningJobsLiveSameJobIDTwoTagsBothKept(t *testing.T) {
	rows := []map[string]any{
		{
			"jobId": "300.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "slot1@node01.example.com", "jobStartTime": "2026-11-03T09:00:00+08:00",
		},
		{
			"jobId": "300.0", "jobStatus": "RUNNING", "_cluster_tag": "tagB",
			"owner": "bob", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "slot1@node02.example.com", "jobStartTime": "2026-11-03T09:00:00+08:00",
		},
	}
	fake := &fakeLive{rows: []monitor.JobLive{
		{JobID: "300.0", Tag: "tagA", CPUPercent: 100, PID: "100"},
		{JobID: "300.0", Tag: "tagB", CPUPercent: 200, PID: "200"},
	}}
	r := newLiveRouter(t, rows, fake)
	_, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c")
	got := liveResponseRows(t, body)
	if len(got) != 2 {
		t.Fatalf("双 tag 同 jobid 应保留两行：%v", got)
	}
	if got[0]["owner"] != "alice" || got[0]["cpu_percent"] != float64(100) || got[0]["pid"] != "100" {
		t.Fatalf("tagA 行应取 tagA 样本：%v", got[0])
	}
	if got[1]["owner"] != "bob" || got[1]["cpu_percent"] != float64(200) || got[1]["pid"] != "200" {
		t.Fatalf("tagB 行应取 tagB 样本：%v", got[1])
	}
	wantRefs := []monitor.JobRef{{JobID: "300.0", Tag: "tagA"}, {JobID: "300.0", Tag: "tagB"}}
	if !reflect.DeepEqual(fake.refs, wantRefs) {
		t.Fatalf("refs=%v want %v", fake.refs, wantRefs)
	}
}

// 超限截断：runningJobsLiveLimit+2 条 RUNNING 按 jobStartTime 降序保留最新
// 500（空开始时间视为最旧、先淘汰），refs 与响应行一致截断到 500；
// 另覆盖 admin 全量场景（jobStartTime 全空、行序 (Tag,JobID) 升序）：
// 主键全等时须退到 jobSubmitTime 次级键降序，仍保留提交最新的 500 条。
func TestRunningJobsLiveTruncatesToNewestByStartTime(t *testing.T) {
	rows := make([]map[string]any, 0, runningJobsLiveLimit+2)
	for i := 1; i <= runningJobsLiveLimit; i++ {
		rows = append(rows, map[string]any{
			"jobId": fmt.Sprintf("%d.0", i), "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "", "jobStartTime": fmt.Sprintf("T%04d", i),
		})
	}
	for _, jobID := range []string{"8001.0", "8002.0"} {
		rows = append(rows, map[string]any{
			"jobId": jobID, "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "", "jobStartTime": "",
		})
	}
	fake := &fakeLive{}
	r := newLiveRouter(t, rows, fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	got := liveResponseRows(t, body)
	if len(got) != runningJobsLiveLimit {
		t.Fatalf("响应应截断到 %d 行：%d", runningJobsLiveLimit, len(got))
	}
	if len(fake.refs) != runningJobsLiveLimit {
		t.Fatalf("refs 应截断到 %d：%d", runningJobsLiveLimit, len(fake.refs))
	}
	keptIDs := make(map[string]bool, len(got))
	for _, row := range got {
		jobID, _ := row["job_id"].(string)
		keptIDs[jobID] = true
	}
	for _, dropped := range []string{"8001.0", "8002.0"} {
		if keptIDs[dropped] {
			t.Fatalf("空开始时间作业 %s 应被截断淘汰", dropped)
		}
	}
	if !keptIDs["1.0"] || !keptIDs[fmt.Sprintf("%d.0", runningJobsLiveLimit)] {
		t.Fatal("全部非空开始时间的 500 条应保留")
	}

	// admin 全量场景（Task 1 契约 + B3 适配说明）：B3 之后 admin 行携带调度器
	// 真实开始时间；本场景代表「缺开始时间的行」（QueryAdminCluster 行序
	// (Tag,JobID) 升序 → 主排序键全等），截断必须回退 jobSubmitTime 降序
	// 保留最新 500 条（行序头部的提交最旧者淘汰），否则「保留最新」被架空。
	// 有真实开始时间时的截断语义由 TestRunningJobsLiveAdminTruncatesByRealStartTimeOverSubmit 覆盖。
	adminRows := make([]map[string]any, 0, runningJobsLiveLimit+2)
	for i := 1; i <= runningJobsLiveLimit+2; i++ {
		adminRows = append(adminRows, map[string]any{
			"jobId": fmt.Sprintf("%d.0", i), "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "", "jobStartTime": "",
			"jobSubmitTime": fmt.Sprintf("S%04d", i),
		})
	}
	fake = &fakeLive{}
	r = newLiveRouter(t, adminRows, fake)
	code, body = doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	got = liveResponseRows(t, body)
	if len(got) != runningJobsLiveLimit {
		t.Fatalf("响应应截断到 %d 行：%d", runningJobsLiveLimit, len(got))
	}
	if len(fake.refs) != runningJobsLiveLimit {
		t.Fatalf("refs 应截断到 %d：%d", runningJobsLiveLimit, len(fake.refs))
	}
	keptIDs = make(map[string]bool, len(got))
	for _, row := range got {
		jobID, _ := row["job_id"].(string)
		keptIDs[jobID] = true
	}
	// 行序头部的 1.0/2.0 提交最旧，应淘汰；行序尾部的 502.0 提交最新，应保留。
	for _, dropped := range []string{"1.0", "2.0"} {
		if keptIDs[dropped] {
			t.Fatalf("提交最旧作业 %s 应被截断淘汰", dropped)
		}
	}
	if !keptIDs["3.0"] || !keptIDs[fmt.Sprintf("%d.0", runningJobsLiveLimit+2)] {
		t.Fatal("提交最新的 500 条应保留")
	}
}

// 无会话 401：external_ticket 模式无会话 → {"detail":"No valid session"}，
// 且不触发 live 查询（门卫对齐 queryJob/clusterOverview 的 currentUsername）。
func TestRunningJobsLiveNoSession401(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "external_ticket"
	fake := &fakeLive{}
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return liveJobRows(), false, nil
		})
		h.live = fake
	})
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c1")
	if code != http.StatusUnauthorized {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] != "No valid session" {
		t.Fatalf("detail=%v", body["detail"])
	}
	if fake.calls != 0 {
		t.Fatal("401 不应触发 live 查询")
	}
}

// live 上游故障 502：LatestByJobs 失败按上游故障 502（Task 3/4 冻结错误码，
// 错误体 {"detail":...}）。
func TestRunningJobsLiveUpstreamFailure502(t *testing.T) {
	fake := &fakeLive{err: errors.New("es down")}
	r := newLiveRouter(t, liveJobRows(), fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c1")
	if code != http.StatusBadGateway {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] == nil {
		t.Fatalf("detail=%v", body["detail"])
	}
}

// 集群不存在/被隐藏 404：真实 Manager + 隐藏列表（完整链路），错误码与
// clusterOverview 的 ClusterNotFoundError 分支一致。
func TestRunningJobsLiveHiddenCluster404(t *testing.T) {
	mgr := newClusterManager(t, []map[string]any{clusterMetaJSON("c2", "condor", "", "t2")})
	r := newManagerRouter(t, mgr, []string{"c2"}, nil)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c2")
	if code != http.StatusNotFound {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] == nil {
		t.Fatalf("detail=%v", body["detail"])
	}
}

// 必填校验：cluster_name 缺失 → FastAPI 请求校验形态 422（同 clusterOverview）。
func TestRunningJobsLiveMissingClusterName422(t *testing.T) {
	r := newTestRouter(t, nil, nil)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("code=%d want 422 body=%v", code, body)
	}
	detail, ok := body["detail"].([]any)
	if !ok || len(detail) != 1 {
		t.Fatalf("detail=%#v", body["detail"])
	}
}

// ---- running_jobs_live B3：admin 行透出调度器真实开始时间 ----

// admin allUsers（真实 condor restd 编排）：RUNNING 且有 jobstartdate 的作业
// job_start_time 为真实值；缺失 jobstartdate 为空串；两行均进响应。
func TestRunningJobsLiveAdminStartTimeCondor(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := overviewRESTDServer(t, map[string][]map[string]any{
		"tagA": {
			{"clusterid": 7, "procid": 0, "owner": "alice", "qdate": 1700000000, "jobstatus": 2, "jobstartdate": 1789600060, "hepjob_jobtype": "t", "hepjob_realgroup": "g", "remotehost": "slot1@nodeA"},
			{"clusterid": 8, "procid": 0, "owner": "bob", "qdate": 1700000001, "jobstatus": 2, "hepjob_jobtype": "t", "hepjob_realgroup": "g", "remotehost": "slot1@nodeB"},
		},
	})
	defer srv.Close()
	fake := &fakeLive{}
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	cfg.Viz.CondorBackend = "restd"
	cfg.Viz.CondorRestdBaseURL = srv.URL
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		svc := jobs.NewService(h.deps.Config, nil, nil)
		svc.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{
				Meta:  &model.ClusterMeta{Name: "c", Type: "condor", Tags: []string{"tagA"}},
				Entry: cluster.MappingEntry{Pool: "p"},
				Name:  "c", Type: "condor", Tags: []string{"tagA"},
			}, nil
		}
		h.service = svc
		h.live = fake
	})
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	rows := liveResponseRows(t, body)
	if len(rows) != 2 {
		t.Fatalf("两条 RUNNING 都应保留：%v", rows)
	}
	want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339)
	if rows[0]["job_start_time"] != want || rows[0]["job_id"] != "7.0" {
		t.Fatalf("7.0 应透出真实开始时间：%v", rows[0])
	}
	if rows[1]["job_start_time"] != "" || rows[1]["job_id"] != "8.0" {
		t.Fatalf("缺失开始时间应为空串：%v", rows[1])
	}
}

// admin allUsers slurm（真实 Manager + restd）：start_time 透出为 job_start_time，
// 未开始作业为空串（slurmSourceBound 单源绑定经真实 Manager 校验）。
func TestRunningJobsLiveAdminStartTimeSlurm(t *testing.T) {
	metas := []map[string]any{clusterMetaJSON("first", "slurm", "", "a")}
	scheme := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": metas, "total": len(metas)})
	}))
	defer scheme.Close()
	slurm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/nodes") {
			_, _ = w.Write([]byte(`{"nodes":[],"errors":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"jobs":[{"job_id":7,"user_name":"alice","submit_time":1700000000,"start_time":1789600060,"job_state":["RUNNING"],"nodes":"node-a"},{"job_id":8,"user_name":"bob","submit_time":1700000001,"job_state":["PENDING"],"nodes":""}],"errors":[]}`))
	}))
	defer slurm.Close()
	manager := cluster.NewManager(scheme.URL, time.Minute)
	if err := manager.InitialFetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake := &fakeLive{}
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	cfg.Viz.SlurmBackend = "restd"
	cfg.Viz.SlurmRestdBaseURL = slurm.URL
	cfg.Viz.Normalize()
	r := gin.New()
	h := newJobHandler(JobDeps{Config: cfg, Cluster: manager})
	h.live = fake
	h.register(r.Group("/api/v2"))

	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=first")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	rows := liveResponseRows(t, body)
	if len(rows) != 1 {
		t.Fatalf("仅 RUNNING 应保留：%v", rows)
	}
	want := time.Unix(1789600060, 0).UTC().Format(time.RFC3339)
	if rows[0]["job_start_time"] != want || rows[0]["job_id"] != "7" {
		t.Fatalf("slurm RUNNING 应透出真实 start_time：%v", rows[0])
	}
}

// 超限截断按真实开始时间降序保留最新（与提交先后冲突时开始时间优先）；
// 缺开始时间的行按次级键提交时间参与排序（回退语义）。
func TestRunningJobsLiveAdminTruncatesByRealStartTimeOverSubmit(t *testing.T) {
	rows := make([]map[string]any, 0, runningJobsLiveLimit+4)
	for i := 1; i <= runningJobsLiveLimit+2; i++ {
		rows = append(rows, map[string]any{
			"jobId": fmt.Sprintf("%d.0", i), "jobStatus": "RUNNING", "_cluster_tag": "tagA",
			"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
			"JobNodeList": "", "jobStartTime": fmt.Sprintf("T%04d", i),
			// 提交序与开始序相反：提交越晚开始越早。
			"jobSubmitTime": fmt.Sprintf("S%04d", runningJobsLiveLimit+3-i),
		})
	}
	// 缺开始时间的两行：按次级键提交时间排在所有有开始时间行之后。
	rows = append(rows, map[string]any{
		"jobId": "9001.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
		"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
		"JobNodeList": "", "jobStartTime": "", "jobSubmitTime": "S9999",
	}, map[string]any{
		"jobId": "9002.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA",
		"owner": "alice", "HepJob_JobType": "jupyter", "HepJob_RealGroup": "juno",
		"JobNodeList": "", "jobStartTime": "", "jobSubmitTime": "S0000",
	})
	fake := &fakeLive{}
	r := newLiveRouter(t, rows, fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	got := liveResponseRows(t, body)
	if len(got) != runningJobsLiveLimit {
		t.Fatalf("响应应截断到 %d 行：%d", runningJobsLiveLimit, len(got))
	}
	kept := make(map[string]bool, len(got))
	for _, row := range got {
		kept[row["job_id"].(string)] = true
	}
	for _, dropped := range []string{"1.0", "2.0", "9001.0", "9002.0"} {
		if kept[dropped] {
			t.Fatalf("开始时间最旧/缺失的作业 %s 应被截断淘汰", dropped)
		}
	}
	if !kept["3.0"] || !kept[fmt.Sprintf("%d.0", runningJobsLiveLimit+2)] {
		t.Fatal("开始时间最新的 500 条应保留（提交先后不改变截断结果）")
	}
}
