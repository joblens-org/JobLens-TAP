// assembly_test.go 验证 cmd/joblens 单体装配（Phase 3 Task 11）：
// 三面路由注册齐全、全局中间件生效、启动期 fail-fast 校验与优雅关闭。
//
// 测试全程使用 httptest 假管理 API + 临时 SQLite 路径，不触达真实 ES/网络。
package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
)

// TestMain 统一进入 gin.TestMode，避免装配期日志噪声。
func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// fakeManagementAPI 返回一个只实现 /api/clusters/scheme 的假管理 API
// （空集群列表即可满足 InitialFetch）。
func fakeManagementAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/clusters/scheme" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"clusters":[],"total":0}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// testConfig 构造测试用配置：临时 SQLite 路径 + 指定认证模式。
// 认证相关字段全部显式给出，确保 external_ticket 模式可通过启动校验。
func testConfig(t *testing.T, managementURL, authMode string) *config.Config {
	t.Helper()
	return &config.Config{
		Port:                 0,
		LogLevel:             "error",
		ReadTimeout:          5 * time.Second,
		WriteTimeout:         5 * time.Second,
		MaxConcurrentStreams: 4,
		ManagementAPIURL:     managementURL,
		ManagementCacheTTL:   time.Minute,
		Registry:             model.BuildDefaultRegistry(),
		Viz: config.VizConfig{
			AuthMode:          authMode,
			DBPath:            filepath.Join(t.TempDir(), "joblens.db"),
			SessionTTL:        time.Hour,
			SessionTTLSeconds: 3600,
			CookieSecure:      true,
			AuthServiceSecret: "test-service-secret",
			AuthExchangeURL:   "http://127.0.0.1:1/exchange",
			AuthLaunchURLTmpl: "http://127.0.0.1:1/launch?redirect={redirect}",
		},
	}
}

// doRequest 以指定方法/路径/体直接调用路由，返回响应记录器。
func doRequest(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// ginNoRouteBody 是 Gin 未命中任何路由时的默认 404 响应体（NoRoute 兜底）。
// 已注册端点的处理器不会返回该精确文本（其错误体均为 JSON）。
const ginNoRouteBody = "404 page not found"

// assertRouteRegistered 断言请求命中了已注册路由：判定依据是响应不是 Gin 的
// 默认 404（状态 404 且 body 恰为 "404 page not found"）。已注册端点会进入自身
// 处理器，返回 401/403/422/200 等状态码与 JSON 体，从而与「路由缺失」区分。
func assertRouteRegistered(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := doRequest(t, handler, method, path, body)
	if rec.Code == http.StatusNotFound && rec.Body.String() == ginNoRouteBody {
		t.Fatalf("%s %s 未注册：返回 Gin 默认 404（body=%q）", method, path, rec.Body.String())
	}
	return rec
}

// TestAssembledRouterFaces 验证 TAP 面、前端面、Auth 面均注册齐全且中间件生效。
func TestAssembledRouterFaces(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "external_ticket")

	handles, err := assemble(cfg)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	defer func() {
		if err := handles.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	// TAP 数据面：/health 返回 200 统一响应 {"status":"healthy"}，并带 x-request-id。
	rec := doRequest(t, handles.Router, http.MethodGet, "/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status=%d body=%s", rec.Code, rec.Body.String())
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /health body: %v body=%s", err, rec.Body.String())
	}
	if health["status"] != "healthy" {
		t.Fatalf("unexpected /health body: %v", health)
	}
	if got := rec.Header().Get("X-Request-Id"); got == "" {
		t.Fatal("X-Request-Id 头缺失（VizRequestLog 未生效）")
	}

	// 前端面：详情流路由存在；无会话 → 401（而非 404）。
	streamBody := `{"jobId":"smoke-job","cluster_name":"smoke-cluster","start_time":"2026-01-01T00:00:00Z"}`
	rec = doRequest(t, handles.Router, http.MethodPost, "/api/v2/joblens/job_monitor_data/stream", streamBody)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("stream POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode stream error body: %v body=%s", err, rec.Body.String())
	}
	if detail["detail"] != "No valid session" {
		t.Fatalf("stream detail=%v", detail["detail"])
	}

	// 预检 OPTIONS 由 CORS 中间件处理，不能被当作 404。
	rec = doRequest(t, handles.Router, http.MethodOptions, "/api/v2/joblens/job_monitor_data/stream", "")
	if rec.Code == http.StatusNotFound {
		t.Fatal("OPTIONS stream 返回 404：前端面路由未注册")
	}

	// Auth 面：/auth/mode 返回配置的模式。
	rec = doRequest(t, handles.Router, http.MethodGet, "/auth/mode", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /auth/mode status=%d body=%s", rec.Code, rec.Body.String())
	}
	var mode struct {
		AuthMode string `json:"auth_mode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mode); err != nil {
		t.Fatalf("decode /auth/mode: %v body=%s", err, rec.Body.String())
	}
	if mode.AuthMode != "external_ticket" {
		t.Fatalf("auth_mode=%q want external_ticket", mode.AuthMode)
	}
}

// TestAssembledRouterRegistersAllRouteGroups 逐个探测 Phase 3 T2–T8 新增的路由组，
// 证明 buildRouter 已把每个注册函数挂到正确前缀：T2/T3/T4/T5/T6/T8 挂 /api/v2，
// T7 仪表盘/采集器挂 /api/v2/joblens，T9 auth 挂根组。
//
// 判定「已注册」= 非 Gin 默认 404；对状态可确定的端点再校验其自身状态码
// （受保护 cookie 路径在 external_ticket + 无会话下为 401，公开端点为 200）。
func TestAssembledRouterRegistersAllRouteGroups(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "external_ticket")

	handles, err := assemble(cfg)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	defer func() {
		if err := handles.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	streamBody := `{"jobId":"smoke-job","cluster_name":"smoke-cluster","start_time":"2026-01-01T00:00:00Z"}`
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		// wantStatus 非 0 时额外校验端点自身状态码，避免仅凭「非默认 404」误判。
		wantStatus int
	}{
		{"viz_health", http.MethodGet, "/api/v2/joblens/health", "", http.StatusOK},
		{"query_clusters", http.MethodGet, "/api/v2/joblens/query_clusters", "", http.StatusUnauthorized},
		{"collectors", http.MethodGet, "/api/v2/joblens/collectors", "", http.StatusUnauthorized},
		{"dashboards", http.MethodGet, "/api/v2/joblens/dashboards", "", http.StatusUnauthorized},
		{"job_monitor_data", http.MethodPost, "/api/v2/joblens/job_monitor_data", `{}`, http.StatusUnauthorized},
		{"job_is_monitoring", http.MethodPost, "/api/v2/joblens/job_is_monitoring", `{}`, http.StatusUnauthorized},
		{"job_opt", http.MethodPost, "/api/v2/joblens/job_opt", `{}`, http.StatusUnauthorized},
		{"monitor_record", http.MethodPost, "/api/v2/joblens/monitor_record", `{}`, http.StatusUnauthorized},
		{"agent_guide", http.MethodGet, "/api/v2/agent/x/guide", "", http.StatusNotFound},
		{"agent_skill", http.MethodGet, "/api/v2/agent/x/skill", "", http.StatusNotFound},
		{"agent_data_intro", http.MethodGet, "/api/v2/agent/x/data-intro", "", http.StatusNotFound},
		{"agent_jobs", http.MethodGet, "/api/v2/agent/x/jobs/c1/j1", "", http.StatusNotFound},
		{"agent_job_stream", http.MethodGet, "/api/v2/agent/x/jobs/c1/j1/stream", "", http.StatusNotFound},
		{"agent_job_availability", http.MethodGet, "/api/v2/agent/x/jobs/c1/j1/availability", "", http.StatusNotFound},
		{"tap_timeseries", http.MethodGet, "/data/timeseries", "", http.StatusUnauthorized},
		{"auth_mode", http.MethodGet, "/auth/mode", "", http.StatusOK},
		{"detail_stream", http.MethodPost, "/api/v2/joblens/job_monitor_data/stream", streamBody, http.StatusUnauthorized},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := assertRouteRegistered(t, handles.Router, tc.method, tc.path, tc.body)
			if tc.wantStatus != 0 && rec.Code != tc.wantStatus {
				t.Fatalf("%s %s status=%d want=%d body=%s", tc.method, tc.path, rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}
}

// TestRemovedEndpointsGone 在 dev 模式（无认证拦截）验证公网收敛删除的端点
// 不再注册（Gin 默认 404），防止后续改动把裸奔端点带回来。
func TestRemovedEndpointsGone(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "dev")

	handles, err := assemble(cfg)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	defer func() {
		if err := handles.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/data/raw"},
		{http.MethodGet, "/data/raw/stream"},
		{http.MethodPost, "/data/raw/stream"},
		{http.MethodGet, "/data/timeseries/stream"},
		{http.MethodGet, "/data/summary"},
		{http.MethodGet, "/data/check-job"},
		{http.MethodPost, "/collect"},
		{http.MethodPost, "/collect/direct"},
		{http.MethodGet, "/schema"},
		{http.MethodGet, "/skill"},
		{http.MethodGet, "/api/v2/share/x"},
		{http.MethodGet, "/api/v2/share/x/stream"},
		{http.MethodGet, "/api/v2/share/x/availability"},
		{http.MethodGet, "/api/v2/docs/data-intro"},
		{http.MethodGet, "/api/v2/joblens/es_health"},
		{http.MethodPost, "/api/v2/joblens/share"},
		{http.MethodPost, "/api/v2/agent/x/share"},
		{http.MethodGet, "/grafana/"},
	}

	for _, tc := range cases {
		rec := doRequest(t, handles.Router, tc.method, tc.path, "")
		if rec.Code != http.StatusNotFound || rec.Body.String() != ginNoRouteBody {
			t.Errorf("%s %s 仍注册：status=%d body=%q", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestReadyEndpointRegistered 就绪探针必须注册，且响应不泄露具体依赖。
func TestReadyEndpointRegistered(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "dev")
	// 假管理 API 对 /services 返回 404 → registry 检查失败，探针应为 503。
	cfg.Viz.RegistryServicesURL = mgmt.URL + "/services"

	handles, err := assemble(cfg)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	defer func() { _ = handles.Close() }()

	for _, path := range []string{"/ready", "/api/v2/joblens/ready"} {
		rec := doRequest(t, handles.Router, http.MethodGet, path, "")
		if rec.Code == http.StatusNotFound {
			t.Fatalf("%s 未注册", path)
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status=%d body=%q", path, rec.Code, rec.Body.String())
		}
		if body := rec.Body.String(); body != `{"status":"unready"}` {
			t.Fatalf("%s 响应泄露依赖细节: %s", path, body)
		}
	}
}

// TestStartupRejectsCORSWildcard 验证 CORS 白名单含 "*" 时启动失败。
func TestStartupRejectsCORSWildcard(t *testing.T) {
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://app.example,*")
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "dev")

	if _, err := assemble(cfg); err == nil {
		t.Fatal("CORS 通配符配置必须导致启动失败")
	}
}

// TestStartupRejectsInvalidAuthMode 验证非法 AuthMode 启动失败。
func TestStartupRejectsInvalidAuthMode(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "bogus-mode")

	if _, err := assemble(cfg); err == nil {
		t.Fatal("非法 AuthMode 必须导致启动失败")
	}
}

// TestStartupRejectsMissingManagementURL 验证管理 API URL 缺失时启动失败。
func TestStartupRejectsMissingManagementURL(t *testing.T) {
	cfg := testConfig(t, "", "dev")

	if _, err := assemble(cfg); err == nil {
		t.Fatal("缺失 TAP_MANAGEMENT_API_URL 必须导致启动失败")
	}
}

// TestShutdownClosesStoresIdempotently 验证关闭路径幂等、不 panic。
func TestShutdownClosesStoresIdempotently(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "dev")

	handles, err := assemble(cfg)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if err := handles.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	// 重复关闭必须安全（sync.Once 保护）。
	if err := handles.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestRunGracefulShutdownOnContextCancel 验证 run 在 ctx 取消后完成
// 优雅关闭（关服务器 + 关存储）并返回 nil。
func TestRunGracefulShutdownOnContextCancel(t *testing.T) {
	mgmt := fakeManagementAPI(t)
	cfg := testConfig(t, mgmt.URL, "dev")

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 启动即取消：装配完成后立即进入关闭分支

	if err := run(ctx, cfg); err != nil {
		t.Fatalf("run with canceled ctx: %v", err)
	}
}
