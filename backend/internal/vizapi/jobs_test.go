package vizapi

// jobs_test.go 移植 legacy/backend/tests/test_query_job_endpoint.py 的端点断言，
// 并补充 user_groups 三来源 / 越权防护、query_clusters 隐藏过滤、health/es_health/
// ready 的 envelope 形态断言。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/viz/jobs"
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
	_, body := doGet(t, r, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=10&submit_time_start=2026-08-23+10:00:00&submit_time_end=2026-08-23+13:00:00")
	data := dataObject(t, body)
	if data["total"].(float64) != 1 {
		t.Fatalf("data=%v", data)
	}
	if data["joblist"].([]any)[0].(map[string]any)["jobId"] != "2.0" {
		t.Fatalf("joblist=%v", data["joblist"])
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

// ---- health / es_health / ready ----

func TestHealthEnvelope(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) {
		h.now = func() time.Time { return time.Unix(0, 0).UTC() }
	})
	code, body := doGet(t, r, "/api/v2/joblens/health")
	if code != http.StatusOK {
		t.Fatalf("code=%d", code)
	}
	data := dataObject(t, body)
	if data["status"] != "healthy" || data["time"] != "1970-01-01T00:00:00Z" {
		t.Fatalf("data=%v", data)
	}
	if _, ok := body["meta"]; !ok {
		t.Fatal("新信封应含 meta")
	}
}

func TestESHealthEnvelope(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) {
		h.readyProbe = func(context.Context) (map[string]any, int) {
			return map[string]any{
				"clusters": map[string]any{"c1": "healthy"},
				"version":  "1.2.3",
				"commit":   "abc123",
				"build":    "2026-01-01T00:00:00Z",
			}, http.StatusOK
		}
	})
	code, body := doGet(t, r, "/api/v2/joblens/es_health")
	if code != http.StatusOK {
		t.Fatalf("code=%d", code)
	}
	data := dataObject(t, body)
	clusters := data["clusters"].(map[string]any)
	if clusters["c1"] != "healthy" {
		t.Fatalf("data=%v", data)
	}
	for _, key := range []string{"version", "commit", "build"} {
		if _, ok := data[key]; !ok {
			t.Fatalf("缺少 TAP /ready 字段 %s：%v", key, data)
		}
	}
}

func TestESHealthUpstreamError(t *testing.T) {
	r := newTestRouter(t, nil, func(h *jobHandler) {
		h.readyProbe = func(context.Context) (map[string]any, int) {
			return map[string]any{"clusters": map[string]any{"c1": "unhealthy: down"}}, http.StatusServiceUnavailable
		}
	})
	code, body := doGet(t, r, "/api/v2/joblens/es_health")
	if code != http.StatusBadGateway {
		t.Fatalf("code=%d want 502", code)
	}
	errObj := body["error"].(map[string]any)
	if errObj["code"] != "UPSTREAM_ERROR" {
		t.Fatalf("error=%v", errObj)
	}
}

func TestReadyEnvelope(t *testing.T) {
	r := newTestRouter(t, nil, nil)
	code, body := doGet(t, r, "/api/v2/joblens/ready")
	if code != http.StatusOK {
		t.Fatalf("code=%d", code)
	}
	if body["data"] != nil {
		t.Fatalf("ready data 应为 null：%v", body["data"])
	}
	if _, ok := body["meta"]; !ok {
		t.Fatal("ready 应含 meta")
	}
}
