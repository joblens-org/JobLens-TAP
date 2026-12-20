// csrf_test.go 验证 AuthMiddleware 的会话解析、admin+CSRF 强制与 legacy 豁免面
// （公共端点、凭证端点、T6 详情流 POST），以及 CORS 禁止通配 Origin。
package vizapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
)

// TestAuthMiddlewareAdminCSRF 证明 admin 写路径在中间件层先 admin、再 CSRF。
func TestAuthMiddlewareAdminCSRF(t *testing.T) {
	env := newMiddlewareEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	admin := env.newClient()
	loginPasswd(t, admin, "admin", "init-pass-123", http.StatusOK)

	// 无 CSRF 头 → 403（中间件/处理器同形）。
	rec := admin.request(http.MethodPost, "/auth/admin/access-codes",
		map[string]any{"label": "x", "permissions": []string{"joblens:read"}}, nil)
	requireStatus(t, rec, http.StatusForbidden)
	if got := decodeJSONBody(t, rec)["detail"]; got != "CSRF validation failed" {
		t.Fatalf("detail=%v", got)
	}

	// 带正确 CSRF → 放行到处理器。
	csrf := fetchCSRF(t, admin)
	rec = admin.request(http.MethodPost, "/auth/admin/access-codes",
		map[string]any{"label": "x", "permissions": []string{"joblens:read"}},
		map[string]string{"X-CSRF-Token": csrf})
	requireStatus(t, rec, http.StatusOK)

	// 非 admin（分发码身份）即使带 CSRF 头也先被 admin 检查拦下。
	code, _ := decodeJSONBody(t, rec)["code"].(string)
	restricted := env.newClient()
	loginPasswd(t, restricted, "", code, http.StatusOK)
	rec = restricted.request(http.MethodPost, "/auth/admin/access-codes",
		map[string]any{"label": "y", "permissions": []string{"joblens:read"}},
		map[string]string{"X-CSRF-Token": "anything"})
	requireStatus(t, rec, http.StatusForbidden)
	if got := decodeJSONBody(t, rec)["detail"]; got != "Admin privileges required" {
		t.Fatalf("detail=%v", got)
	}
}

// TestAuthMiddlewareRequiresSessionOnProtectedPath 证明 cookie 面受保护路径缺会话 401，
// 有会话时解析出的用户对下游可见。
func TestAuthMiddlewareRequiresSessionOnProtectedPath(t *testing.T) {
	env := newMiddlewareEnv(t, "external_ticket", nil)
	env.engine.GET("/api/v2/joblens/query_job", func(c *gin.Context) {
		user := AuthUser(c)
		if user == nil {
			c.JSON(http.StatusOK, gin.H{"username": ""})
			return
		}
		c.JSON(http.StatusOK, gin.H{"username": user.Username})
	})

	rec := env.newClient().request(http.MethodGet, "/api/v2/joblens/query_job", nil, nil)
	requireStatus(t, rec, http.StatusUnauthorized)
	if got := decodeJSONBody(t, rec)["detail"]; got != "No valid session" {
		t.Fatalf("detail=%v", got)
	}

	client := env.newClient()
	env.sessionCookie(client, auth.User{
		Username:    "alice",
		Permissions: []string{"joblens:user", "joblens:read"},
		Identity:    []string{"user"},
	})
	rec = client.request(http.MethodGet, "/api/v2/joblens/query_job", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	if got := decodeJSONBody(t, rec)["username"]; got != "alice" {
		t.Fatalf("username=%v", got)
	}
}

// TestAuthMiddlewareFailClosedExemptsOnlyPublicPaths 证明 fail-closed 中间件仅豁免
// 统一 health、访问令牌面与 auth 面；前端面（含 T6 详情流）一律要求有效会话。
func TestAuthMiddlewareFailClosedExemptsOnlyPublicPaths(t *testing.T) {
	env := newMiddlewareEnv(t, "external_ticket", nil)
	stub := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	env.engine.GET("/health", stub)
	env.engine.GET("/api/v2/joblens/health", stub)
	env.engine.GET("/ready", stub)
	env.engine.GET("/api/v2/joblens/ready", stub)
	env.engine.GET("/api/v2/agent/:token/guide", stub)
	env.engine.POST("/api/v2/joblens/job_monitor_data/stream", stub)
	env.engine.GET("/api/v2/joblens/query_clusters", stub)
	env.engine.POST("/api/v2/joblens/job_opt", stub)

	client := env.newClient()
	exempt := []struct{ method, path string }{
		{http.MethodGet, "/health"},
		{http.MethodGet, "/api/v2/joblens/health"},
		{http.MethodGet, "/ready"},
		{http.MethodGet, "/api/v2/joblens/ready"},
		{http.MethodGet, "/api/v2/agent/tok/guide"},
		{http.MethodGet, "/auth/mode"},
	}
	for _, tc := range exempt {
		rec := client.request(tc.method, tc.path, nil, nil)
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("豁免路径 %s %s 被中间件拦截 (401)", tc.method, tc.path)
		}
	}

	protected := []struct{ method, path string }{
		{http.MethodPost, "/api/v2/joblens/job_monitor_data/stream"},
		{http.MethodGet, "/api/v2/joblens/query_clusters"},
		{http.MethodPost, "/api/v2/joblens/job_opt"},
	}
	for _, tc := range protected {
		rec := client.request(tc.method, tc.path, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("受保护路径 %s %s status=%d want=401", tc.method, tc.path, rec.Code)
		}
	}
}

// TestAuthMiddlewareDisabledDevFallbackUser 证明 disabled/dev 回落 fallback 用户。
func TestAuthMiddlewareDisabledDevFallbackUser(t *testing.T) {
	for mode, want := range map[string]string{"dev": "dev-user", "disabled": "anonymous"} {
		t.Run(mode, func(t *testing.T) {
			env := newMiddlewareEnv(t, mode, nil)
			env.engine.GET("/api/v2/joblens/query_job", func(c *gin.Context) {
				user := AuthUser(c)
				if user == nil {
					c.JSON(http.StatusOK, gin.H{"username": ""})
					return
				}
				c.JSON(http.StatusOK, gin.H{"username": user.Username})
			})
			rec := env.newClient().request(http.MethodGet, "/api/v2/joblens/query_job", nil, nil)
			requireStatus(t, rec, http.StatusOK)
			if got := decodeJSONBody(t, rec)["username"]; got != want {
				t.Fatalf("username=%v want=%q", got, want)
			}
		})
	}
}

func TestCORSAllowedOriginsRejectsWildcard(t *testing.T) {
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://app.example, *")
	if _, err := CORSAllowedOriginsFromEnv(); err == nil {
		t.Fatal("wildcard origin must be rejected")
	}
	t.Setenv("CORS_ALLOWED_ORIGINS", " https://app.example , https://b.example ")
	origins, err := CORSAllowedOriginsFromEnv()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(origins) != 2 || origins[0] != "https://app.example" || origins[1] != "https://b.example" {
		t.Fatalf("origins=%v", origins)
	}
}

func TestCORSMiddlewareReflectsOnlyAllowedOrigin(t *testing.T) {
	engine := gin.New()
	engine.Use(CORSMiddleware([]string{"https://app.example"}))
	engine.GET("/ping", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	allowed := httptestRequest(engine, http.MethodGet, "/ping", "https://app.example")
	if got := allowed.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Fatalf("allow-origin=%q", got)
	}
	if got := allowed.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("allow-credentials=%q", got)
	}

	disallowed := httptestRequest(engine, http.MethodGet, "/ping", "https://evil.example")
	if got := disallowed.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed origin should not be reflected: %q", got)
	}
}

// TestAuthDepsNilStoreFallback 证明 Auth 为 nil 时仍可经 Store 解析会话。
func TestAuthDepsNilStoreFallback(t *testing.T) {
	env := newAuthEnv(t, "external_ticket", nil)
	engine := gin.New()
	engine.Use(AuthMiddleware(AuthDeps{Config: env.cfg, Store: env.store}))
	engine.GET("/api/v2/joblens/query_job", func(c *gin.Context) {
		user := AuthUser(c)
		if user == nil {
			c.Status(http.StatusUnauthorized)
			return
		}
		c.JSON(http.StatusOK, gin.H{"username": user.Username})
	})
	client := &authClient{t: t, handler: engine, cookies: map[string]string{}}
	sessionID, _, err := env.authStore.CreateSession(context.Background(), auth.User{
		Username: "bob", Permissions: []string{"joblens:read"}, Identity: []string{"user"},
	}, time.Hour)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	client.cookies[auth.SessionCookieName] = sessionID
	rec := client.request(http.MethodGet, "/api/v2/joblens/query_job", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	if got := decodeJSONBody(t, rec)["username"]; got != "bob" {
		t.Fatalf("username=%v", got)
	}
}

// httptestRequest 以指定 Origin 直接调用 handler，返回响应记录器。
func httptestRequest(handler http.Handler, method, path, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}
