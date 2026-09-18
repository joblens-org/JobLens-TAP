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

	// TAP 数据面：/health 返回 200 统一信封，并带 x-request-id。
	rec := doRequest(t, handles.Router, http.MethodGet, "/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status=%d body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode /health envelope: %v body=%s", err, rec.Body.String())
	}
	if envelope.Code != 0 || envelope.Message != "ok" {
		t.Fatalf("unexpected /health envelope: %+v", envelope)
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
