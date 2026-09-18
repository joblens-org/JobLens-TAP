// auth_test.go 移植 legacy/backend/tests/test_auth_config_modes.py（HTTP 层无关，
// 模式分派在此覆盖）、test_auth_oidc.py、test_auth_passwd.py 的 HTTP 层断言。
//
// 打桩方式：external_ticket 的 exchange 与 OIDC 的 discovery/jwks/token 均用
// httptest 真实 HTTP 服务替代，验证 Go 侧 auth.OIDCClient / exchangeTicket 的
// 端到端行为，而非 mock 掉被测逻辑。
package vizapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

// authTestEnv 是注册了 13 条 auth 路由的测试环境。
type authTestEnv struct {
	t         *testing.T
	engine    *gin.Engine
	cfg       *config.Config
	store     *store.Store
	authStore *auth.Store
}

// authClient 手动管理 cookie（避免 http/cookiejar 对 __Host- 前缀的额外约束）。
type authClient struct {
	t       *testing.T
	handler http.Handler
	cookies map[string]string
}

// newAuthEnv 装配不带中间件的 auth 路由环境。
func newAuthEnv(t *testing.T, mode string, tweak func(*config.Config)) *authTestEnv {
	t.Helper()
	return newAuthEnvInternal(t, mode, false, tweak)
}

// newMiddlewareEnv 装配「AuthMiddleware + auth 路由」环境。
func newMiddlewareEnv(t *testing.T, mode string, tweak func(*config.Config)) *authTestEnv {
	t.Helper()
	return newAuthEnvInternal(t, mode, true, tweak)
}

func newAuthEnvInternal(t *testing.T, mode string, withMiddleware bool, tweak func(*config.Config)) *authTestEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	authStore, err := auth.Open(dbPath)
	if err != nil {
		t.Fatalf("auth.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = authStore.Close()
		_ = st.Close()
	})

	cfg := &config.Config{}
	viz := &cfg.Viz
	viz.AuthMode = mode
	viz.CookieSecure = false
	viz.AuthPublicBaseURL = "http://testserver"
	viz.AuthRedirectParam = "redirect"
	viz.AuthServiceName = "joblens"
	viz.SessionTTLSeconds = 3600
	viz.SessionTTL = time.Hour
	viz.OIDCTimeout = 10 * time.Second
	viz.OIDCTLSVerify = true
	if tweak != nil {
		tweak(cfg)
	}

	engine := gin.New()
	deps := AuthDeps{Config: cfg, Store: st, Auth: authStore}
	if withMiddleware {
		engine.Use(AuthMiddleware(deps))
	}
	RegisterAuthRoutes(engine.Group(""), deps)
	return &authTestEnv{t: t, engine: engine, cfg: cfg, store: st, authStore: authStore}
}

// newClient 返回一个独立的 cookie 客户端。
func (e *authTestEnv) newClient() *authClient {
	return &authClient{t: e.t, handler: e.engine, cookies: map[string]string{}}
}

// request 执行请求并自动吸收 Set-Cookie（MaxAge<0 视为删除）。
func (c *authClient) request(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if len(c.cookies) > 0 {
		req.Header.Set("Cookie", cookieHeaderValue(c.cookies))
	}
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	for _, cookie := range rec.Result().Cookies() {
		if cookie.MaxAge < 0 {
			delete(c.cookies, cookie.Name)
			continue
		}
		c.cookies[cookie.Name] = cookie.Value
	}
	return rec
}

func cookieHeaderValue(cookies map[string]string) string {
	names := make([]string, 0, len(cookies))
	for name := range cookies {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+cookies[name])
	}
	return strings.Join(parts, "; ")
}

// sessionCookie 直接注入一条有效会话 cookie，返回 session id 与 csrf token。
func (e *authTestEnv) sessionCookie(client *authClient, user auth.User) (string, string) {
	e.t.Helper()
	sessionID, csrfToken, err := e.authStore.CreateSession(context.Background(), user, time.Hour)
	if err != nil {
		e.t.Fatalf("CreateSession: %v", err)
	}
	client.cookies[auth.SessionCookieName] = sessionID
	return sessionID, csrfToken
}

func decodeJSONBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON: %v body=%q", err, rec.Body.String())
	}
	return out
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status=%d want=%d body=%q", rec.Code, want, rec.Body.String())
	}
}

// ------------------------------------------------------------------
// 模式分派与 me / csrf / logout
// ------------------------------------------------------------------

func TestAuthModeEndpoint(t *testing.T) {
	cases := map[string]string{
		"disabled":        "dev",
		"dev":             "dev",
		"passwd":          "passwd",
		"external_ticket": "external_ticket",
		"legacy_compat":   "legacy_compat",
		"oidc":            "oidc",
	}
	for mode, want := range cases {
		t.Run(mode, func(t *testing.T) {
			env := newAuthEnv(t, mode, nil)
			rec := env.newClient().request(http.MethodGet, "/auth/mode", nil, nil)
			requireStatus(t, rec, http.StatusOK)
			if got := decodeJSONBody(t, rec)["auth_mode"]; got != want {
				t.Fatalf("auth_mode=%v want=%q", got, want)
			}
		})
	}
}

func TestAuthMeFallbackUsers(t *testing.T) {
	dev := newAuthEnv(t, "dev", nil)
	rec := dev.newClient().request(http.MethodGet, "/auth/me", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	body := decodeJSONBody(t, rec)
	if body["username"] != "dev-user" || body["is_admin"] != true {
		t.Fatalf("dev me=%v", body)
	}
	if groups, ok := body["groups"].([]any); !ok || len(groups) != 1 || groups[0] != "dev-group" {
		t.Fatalf("dev groups=%v", body["groups"])
	}

	disabled := newAuthEnv(t, "disabled", nil)
	rec = disabled.newClient().request(http.MethodGet, "/auth/me", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	body = decodeJSONBody(t, rec)
	if body["username"] != "anonymous" || body["is_admin"] != false {
		t.Fatalf("disabled me=%v", body)
	}
	if groups, ok := body["groups"].([]any); !ok || len(groups) != 0 {
		t.Fatalf("disabled groups should be []: %v", body["groups"])
	}
}

func TestAuthMeRequiresSession(t *testing.T) {
	env := newAuthEnv(t, "external_ticket", nil)
	rec := env.newClient().request(http.MethodGet, "/auth/me", nil, nil)
	requireStatus(t, rec, http.StatusUnauthorized)
	if got := decodeJSONBody(t, rec)["detail"]; got != "No valid session" {
		t.Fatalf("detail=%v", got)
	}
}

func TestAuthCSRFRejectedInDisabledAndDev(t *testing.T) {
	for _, mode := range []string{"disabled", "dev"} {
		t.Run(mode, func(t *testing.T) {
			env := newAuthEnv(t, mode, nil)
			rec := env.newClient().request(http.MethodGet, "/auth/csrf", nil, nil)
			requireStatus(t, rec, http.StatusNotImplemented)
		})
	}
}

func TestAuthCSRFIssuesAndRotatesToken(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	loginPasswd(t, client, "admin", "init-pass-123", http.StatusOK)

	rec := client.request(http.MethodGet, "/auth/csrf", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	token, _ := decodeJSONBody(t, rec)["csrf_token"].(string)
	if token == "" {
		t.Fatal("csrf_token empty")
	}
	if _, ok := client.cookies[auth.CSRFCookieName]; !ok {
		t.Fatal("csrf cookie not set")
	}

	// 每次调用轮换：新 token 与旧 token 不同（对照 state.get_csrf_token 的 UPDATE）。
	rec = client.request(http.MethodGet, "/auth/csrf", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	if rotated, _ := decodeJSONBody(t, rec)["csrf_token"].(string); rotated == token {
		t.Fatal("csrf token not rotated")
	}

	// 无会话客户端 → 401。
	requireStatus(t, env.newClient().request(http.MethodGet, "/auth/csrf", nil, nil), http.StatusUnauthorized)
}

func TestAuthLogoutLifecycle(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	loginPasswd(t, client, "admin", "init-pass-123", http.StatusOK)
	requireStatus(t, client.request(http.MethodGet, "/auth/me", nil, nil), http.StatusOK)

	rec := client.request(http.MethodPost, "/auth/logout", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	if got := decodeJSONBody(t, rec)["status"]; got != "logged_out" {
		t.Fatalf("status=%v", got)
	}
	if _, ok := client.cookies[auth.SessionCookieName]; ok {
		t.Fatal("session cookie should be cleared")
	}
	requireStatus(t, client.request(http.MethodGet, "/auth/me", nil, nil), http.StatusUnauthorized)
}

// ------------------------------------------------------------------
// external_ticket
// ------------------------------------------------------------------

func TestExternalStartRejectsOpenRedirect(t *testing.T) {
	exchange := newExchangeServer(t, http.StatusOK, map[string]any{
		"status": "S00", "username": "alice",
		"permissions": []string{"joblens:user", "joblens:read"}, "identity": []string{"user"},
	})
	cases := []struct {
		next string
		want string
	}{
		{"//evil.com", "/joblens"},
		{`/\evil.com`, "/joblens"},
		{"/joblens/detail", "/joblens/detail"},
	}
	for _, tc := range cases {
		t.Run(tc.next, func(t *testing.T) {
			env := newExternalEnv(t, exchange.URL, "")
			client := env.newClient()
			start := client.request(http.MethodGet, "/auth/external/start?next="+url.QueryEscape(tc.next), nil, nil)
			requireStatus(t, start, http.StatusTemporaryRedirect)
			location := start.Header().Get("Location")
			if !strings.HasPrefix(location, "https://idp.example/launch") {
				t.Fatalf("launch location=%q", location)
			}
			if !strings.Contains(location, "service=joblens") || !strings.Contains(location, "redirect=") {
				t.Fatalf("launch query=%q", location)
			}
			state := queryValue(t, location, "state")
			cb := client.request(http.MethodGet, "/auth/external/callback?ticket=T&state="+url.QueryEscape(state), nil, nil)
			requireStatus(t, cb, http.StatusTemporaryRedirect)
			if got := cb.Header().Get("Location"); got != tc.want {
				t.Fatalf("redirect target=%q want=%q", got, tc.want)
			}
		})
	}
}

func TestExternalStartCrossModeAndMissingConfig(t *testing.T) {
	env := newAuthEnv(t, "disabled", nil)
	requireStatus(t, env.newClient().request(http.MethodGet, "/auth/external/start", nil, nil), http.StatusNotImplemented)

	noTemplate := newAuthEnv(t, "external_ticket", func(c *config.Config) {
		c.Viz.AuthLaunchURLTmpl = ""
		c.Viz.AuthExchangeURL = "http://exchange.invalid"
		c.Viz.AuthServiceSecret = "sec"
	})
	requireStatus(t, noTemplate.newClient().request(http.MethodGet, "/auth/external/start", nil, nil), http.StatusInternalServerError)
}

func TestExternalCallbackTicketExchange(t *testing.T) {
	t.Run("success with frontend base", func(t *testing.T) {
		exchange := newExchangeServer(t, http.StatusOK, map[string]any{
			"status": "S00", "username": "alice",
			"permissions": []string{"joblens:user", "joblens:read"}, "groups": []string{"phys"}, "identity": []string{"user"},
		})
		env := newExternalEnv(t, exchange.URL, "https://frontend.example")
		client := env.newClient()
		state := startState(t, client, "/joblens/detail")
		cb := client.request(http.MethodGet, "/auth/external/callback?ticket=T&state="+url.QueryEscape(state), nil, nil)
		requireStatus(t, cb, http.StatusTemporaryRedirect)
		if got := cb.Header().Get("Location"); got != "https://frontend.example/joblens/detail" {
			t.Fatalf("target=%q", got)
		}
		if cb.Header().Get("Referrer-Policy") != "no-referrer" || cb.Header().Get("Cache-Control") != "no-store" || cb.Header().Get("Pragma") != "no-cache" {
			t.Fatalf("security headers missing: %v", cb.Header())
		}
		if _, ok := client.cookies[auth.SessionCookieName]; !ok {
			t.Fatal("session cookie not set")
		}
		me := client.request(http.MethodGet, "/auth/me", nil, nil)
		requireStatus(t, me, http.StatusOK)
		if got := decodeJSONBody(t, me)["username"]; got != "alice" {
			t.Fatalf("me username=%v", got)
		}
	})

	t.Run("invalid state", func(t *testing.T) {
		exchange := newExchangeServer(t, http.StatusOK, map[string]any{"status": "S00", "username": "alice"})
		env := newExternalEnv(t, exchange.URL, "")
		rec := env.newClient().request(http.MethodGet, "/auth/external/callback?ticket=T&state=forged-state-0123456789abcdef", nil, nil)
		requireStatus(t, rec, http.StatusBadRequest)
	})

	t.Run("exchange rejected status", func(t *testing.T) {
		exchange := newExchangeServer(t, http.StatusOK, map[string]any{"status": "S01", "msg": "nope"})
		env := newExternalEnv(t, exchange.URL, "")
		client := env.newClient()
		state := startState(t, client, "/joblens")
		rec := client.request(http.MethodGet, "/auth/external/callback?ticket=T&state="+url.QueryEscape(state), nil, nil)
		requireStatus(t, rec, http.StatusUnauthorized)
		if got := decodeJSONBody(t, rec)["detail"]; got != "nope" {
			t.Fatalf("detail=%v", got)
		}
	})

	t.Run("exchange http failure", func(t *testing.T) {
		exchange := newExchangeServer(t, http.StatusInternalServerError, nil)
		env := newExternalEnv(t, exchange.URL, "")
		client := env.newClient()
		state := startState(t, client, "/joblens")
		rec := client.request(http.MethodGet, "/auth/external/callback?ticket=T&state="+url.QueryEscape(state), nil, nil)
		requireStatus(t, rec, http.StatusUnauthorized)
	})

	t.Run("missing username", func(t *testing.T) {
		exchange := newExchangeServer(t, http.StatusOK, map[string]any{"status": "S00"})
		env := newExternalEnv(t, exchange.URL, "")
		client := env.newClient()
		state := startState(t, client, "/joblens")
		rec := client.request(http.MethodGet, "/auth/external/callback?ticket=T&state="+url.QueryEscape(state), nil, nil)
		requireStatus(t, rec, http.StatusUnauthorized)
	})
}

// ------------------------------------------------------------------
// oidc
// ------------------------------------------------------------------

func TestOIDCLoginRejectsCrossMode(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	requireStatus(t, env.newClient().request(http.MethodGet, "/auth/oidc/login", nil, nil), http.StatusNotImplemented)
	requireStatus(t, env.newClient().request(http.MethodGet, "/auth/oidc/callback?code=c&state=0123456789abcdef", nil, nil), http.StatusNotImplemented)
}

func TestOIDCLoginRedirectsWithPKCE(t *testing.T) {
	fixture := newOIDCFixture(t)
	env := newOIDCEnv(t, fixture)
	rec := env.newClient().request(http.MethodGet, "/auth/oidc/login?next=/joblens", nil, nil)
	requireStatus(t, rec, http.StatusTemporaryRedirect)
	location := rec.Header().Get("Location")
	if !strings.HasPrefix(location, fixture.server.URL+"/authorize") {
		t.Fatalf("location=%q", location)
	}
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse location: %v", err)
	}
	query := parsed.Query()
	for _, key := range []string{"state", "nonce", "code_challenge"} {
		if query.Get(key) == "" {
			t.Fatalf("missing %s in %q", key, location)
		}
	}
	if query.Get("code_challenge_method") != "S256" || query.Get("response_type") != "code" || query.Get("client_id") != "joblens" {
		t.Fatalf("unexpected query: %v", query)
	}
}

func TestOIDCCallbackEstablishesSession(t *testing.T) {
	t.Run("admin group", func(t *testing.T) {
		fixture := newOIDCFixture(t)
		fixture.groups = []string{"ink-admin", "phys"}
		env := newOIDCEnv(t, fixture)
		client := env.newClient()
		state := oidcLoginState(t, client)
		cb := client.request(http.MethodGet, "/auth/oidc/callback?code=c0&state="+url.QueryEscape(state), nil, nil)
		requireStatus(t, cb, http.StatusTemporaryRedirect)
		if _, ok := client.cookies[auth.SessionCookieName]; !ok {
			t.Fatal("session cookie not set")
		}
		me := client.request(http.MethodGet, "/auth/me", nil, nil)
		requireStatus(t, me, http.StatusOK)
		body := decodeJSONBody(t, me)
		if body["username"] != "alice" || body["is_admin"] != true {
			t.Fatalf("me=%v", body)
		}
	})

	t.Run("non admin", func(t *testing.T) {
		fixture := newOIDCFixture(t)
		fixture.groups = []string{"phys"}
		env := newOIDCEnv(t, fixture)
		client := env.newClient()
		state := oidcLoginState(t, client)
		cb := client.request(http.MethodGet, "/auth/oidc/callback?code=c0&state="+url.QueryEscape(state), nil, nil)
		requireStatus(t, cb, http.StatusTemporaryRedirect)
		me := client.request(http.MethodGet, "/auth/me", nil, nil)
		body := decodeJSONBody(t, me)
		if body["is_admin"] != false {
			t.Fatalf("is_admin=%v", body["is_admin"])
		}
		if perms, ok := body["permissions"].([]any); !ok || !containsAny(perms, "joblens:user") {
			t.Fatalf("permissions=%v", body["permissions"])
		}
	})
}

func TestOIDCCallbackRejectsUnknownState(t *testing.T) {
	fixture := newOIDCFixture(t)
	env := newOIDCEnv(t, fixture)
	rec := env.newClient().request(http.MethodGet, "/auth/oidc/callback?code=c0&state=forged-state-0123456789abcdef", nil, nil)
	requireStatus(t, rec, http.StatusBadRequest)
}

func TestOIDCCallbackRejectsBadIssuerToken(t *testing.T) {
	fixture := newOIDCFixture(t)
	fixture.issuerOverride = "https://evil.example"
	env := newOIDCEnv(t, fixture)
	client := env.newClient()
	state := oidcLoginState(t, client)
	rec := client.request(http.MethodGet, "/auth/oidc/callback?code=c0&state="+url.QueryEscape(state), nil, nil)
	requireStatus(t, rec, http.StatusUnauthorized)
}

func TestOIDCCallbackRejectsNonceMismatch(t *testing.T) {
	fixture := newOIDCFixture(t)
	fixture.nonce = "definitely-wrong-nonce"
	env := newOIDCEnv(t, fixture)
	client := env.newClient()
	state := oidcLoginState(t, client)
	rec := client.request(http.MethodGet, "/auth/oidc/callback?code=c0&state="+url.QueryEscape(state), nil, nil)
	requireStatus(t, rec, http.StatusUnauthorized)
	if got := decodeJSONBody(t, rec)["detail"]; got != "nonce mismatch" {
		t.Fatalf("detail=%v", got)
	}
}

func TestOIDCCallbackRejectsShortState(t *testing.T) {
	fixture := newOIDCFixture(t)
	env := newOIDCEnv(t, fixture)
	requireStatus(t, env.newClient().request(http.MethodGet, "/auth/oidc/callback?code=c0&state=short", nil, nil), http.StatusUnprocessableEntity)
}

// ------------------------------------------------------------------
// passwd
// ------------------------------------------------------------------

func TestPasswdLoginFlow(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	rec := loginPasswd(t, client, "admin", "init-pass-123", http.StatusOK)
	body := decodeJSONBody(t, rec)
	user, _ := body["user"].(map[string]any)
	if body["status"] != "ok" || user["username"] != "admin" || user["is_admin"] != true {
		t.Fatalf("login body=%v", body)
	}
	me := client.request(http.MethodGet, "/auth/me", nil, nil)
	requireStatus(t, me, http.StatusOK)
	if got := decodeJSONBody(t, me)["username"]; got != "admin" {
		t.Fatalf("me username=%v", got)
	}
}

func TestPasswdLoginRejectsCrossOrigin(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	rec := env.newClient().request(http.MethodPost, "/auth/passwd/login",
		map[string]any{"username": "admin", "password": "init-pass-123"},
		map[string]string{"Origin": "http://evil.example"})
	requireStatus(t, rec, http.StatusForbidden)
}

func TestPasswdLoginRejectsWrongPassword(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	loginPasswd(t, env.newClient(), "admin", "wrong-pass", http.StatusUnauthorized)
}

func TestPasswdBruteForceLockout(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	for i := 0; i < 5; i++ {
		loginPasswd(t, client, "admin", "wrong-pass", http.StatusUnauthorized)
	}
	// 正确密码也会被锁（防在线爆破）。
	loginPasswd(t, client, "admin", "init-pass-123", http.StatusTooManyRequests)
}

func TestPasswdLoginRejectsCrossMode(t *testing.T) {
	env := newAuthEnv(t, "external_ticket", nil)
	rec := env.newClient().request(http.MethodPost, "/auth/passwd/login",
		map[string]any{"username": "admin", "password": "x"},
		map[string]string{"Origin": "http://testserver"})
	requireStatus(t, rec, http.StatusNotImplemented)
}

// ------------------------------------------------------------------
// admin access codes / password
// ------------------------------------------------------------------

func TestAccessCodeAdminLifecycle(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	admin := env.newClient()
	loginPasswd(t, admin, "admin", "init-pass-123", http.StatusOK)
	csrf := fetchCSRF(t, admin)

	create := admin.request(http.MethodPost, "/auth/admin/access-codes", map[string]any{
		"label": "visit-a", "permissions": []string{"joblens:read"},
		"linked_username": "alice", "ttl_hours": 1,
	}, map[string]string{"X-CSRF-Token": csrf})
	requireStatus(t, create, http.StatusOK)
	code, _ := decodeJSONBody(t, create)["code"].(string)
	if !strings.HasPrefix(code, "jl_") {
		t.Fatalf("code=%q", code)
	}

	listing := admin.request(http.MethodGet, "/auth/admin/access-codes", nil, nil)
	requireStatus(t, listing, http.StatusOK)
	codes, _ := decodeJSONBody(t, listing)["codes"].([]any)
	if len(codes) != 1 {
		t.Fatalf("codes=%v", codes)
	}
	entry, _ := codes[0].(map[string]any)
	if _, leaked := entry["code_hash"]; leaked {
		t.Fatal("list must not expose code_hash")
	}
	if entry["revoked"] != float64(0) || entry["linked_username"] != "alice" {
		t.Fatalf("entry=%v", entry)
	}
	if entry["expires_at"] == nil {
		t.Fatal("ttl code should have expires_at")
	}

	// 用分发码登录 → 受限身份。
	restricted := env.newClient()
	loginPasswd(t, restricted, "", code, http.StatusOK)
	me := restricted.request(http.MethodGet, "/auth/me", nil, nil)
	body := decodeJSONBody(t, me)
	if body["username"] != "alice" || body["is_admin"] != false {
		t.Fatalf("restricted me=%v", body)
	}

	// 受限身份不能调管理 API（无 admin 权限，先于 CSRF 403）。
	forbidden := restricted.request(http.MethodPost, "/auth/admin/access-codes",
		map[string]any{"label": "x", "permissions": []string{"joblens:read"}},
		map[string]string{"X-CSRF-Token": "anything"})
	requireStatus(t, forbidden, http.StatusForbidden)
	if got := decodeJSONBody(t, forbidden)["detail"]; got != "Admin privileges required" {
		t.Fatalf("detail=%v", got)
	}

	// admin 不允许授予 admin 权限。
	invalid := admin.request(http.MethodPost, "/auth/admin/access-codes",
		map[string]any{"label": "bad", "permissions": []string{"joblens:admin"}},
		map[string]string{"X-CSRF-Token": csrf})
	requireStatus(t, invalid, http.StatusBadRequest)
	if got := decodeJSONBody(t, invalid)["detail"]; got != "Invalid permissions: ['joblens:admin']" {
		t.Fatalf("detail=%v", got)
	}

	// 吊销后不可再用，重复吊销 404。
	codeID := int64(entry["id"].(float64))
	revoke := admin.request(http.MethodPost, "/auth/admin/access-codes/"+itoa(codeID)+"/revoke", nil,
		map[string]string{"X-CSRF-Token": csrf})
	requireStatus(t, revoke, http.StatusOK)
	requireStatus(t, admin.request(http.MethodPost, "/auth/admin/access-codes/"+itoa(codeID)+"/revoke", nil,
		map[string]string{"X-CSRF-Token": csrf}), http.StatusNotFound)
	loginPasswd(t, env.newClient(), "", code, http.StatusUnauthorized)
}

func TestAdminAPIRequiresCSRF(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	loginPasswd(t, client, "admin", "init-pass-123", http.StatusOK)
	rec := client.request(http.MethodPost, "/auth/admin/access-codes",
		map[string]any{"label": "no-csrf", "permissions": []string{"joblens:read"}}, nil)
	requireStatus(t, rec, http.StatusForbidden)
	if got := decodeJSONBody(t, rec)["detail"]; got != "CSRF validation failed" {
		t.Fatalf("detail=%v", got)
	}
}

func TestAdminChangePassword(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	loginPasswd(t, client, "admin", "init-pass-123", http.StatusOK)
	csrf := fetchCSRF(t, client)

	rec := client.request(http.MethodPut, "/auth/admin/password", map[string]any{
		"current_password": "init-pass-123", "new_password": "new-strong-pass-456",
	}, map[string]string{"X-CSRF-Token": csrf})
	requireStatus(t, rec, http.StatusOK)
	if got := decodeJSONBody(t, rec)["status"]; got != "changed" {
		t.Fatalf("status=%v", got)
	}
	// 改密后当前会话被撤销。
	requireStatus(t, client.request(http.MethodGet, "/auth/me", nil, nil), http.StatusUnauthorized)
	// 旧密码失败、新密码成功。
	loginPasswd(t, env.newClient(), "admin", "init-pass-123", http.StatusUnauthorized)
	loginPasswd(t, env.newClient(), "admin", "new-strong-pass-456", http.StatusOK)
}

func TestAdminPasswordWrongCurrent(t *testing.T) {
	env := newAuthEnv(t, "passwd", nil)
	seedAdmin(t, env, "init-pass-123")
	client := env.newClient()
	loginPasswd(t, client, "admin", "init-pass-123", http.StatusOK)
	csrf := fetchCSRF(t, client)
	rec := client.request(http.MethodPut, "/auth/admin/password", map[string]any{
		"current_password": "wrong-current", "new_password": "new-strong-pass-456",
	}, map[string]string{"X-CSRF-Token": csrf})
	requireStatus(t, rec, http.StatusUnauthorized)
}

// ------------------------------------------------------------------
// 测试辅助
// ------------------------------------------------------------------

func seedAdmin(t *testing.T, env *authTestEnv, password string) {
	t.Helper()
	if _, err := env.authStore.SeedAdminIfEmpty(context.Background(), password); err != nil {
		t.Fatalf("SeedAdminIfEmpty: %v", err)
	}
}

func loginPasswd(t *testing.T, client *authClient, username, password string, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	rec := client.request(http.MethodPost, "/auth/passwd/login",
		map[string]any{"username": username, "password": password},
		map[string]string{"Origin": "http://testserver"})
	requireStatus(t, rec, wantStatus)
	return rec
}

func fetchCSRF(t *testing.T, client *authClient) string {
	t.Helper()
	rec := client.request(http.MethodGet, "/auth/csrf", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	token, _ := decodeJSONBody(t, rec)["csrf_token"].(string)
	if token == "" {
		t.Fatal("csrf_token empty")
	}
	return token
}

func newExternalEnv(t *testing.T, exchangeURL, frontendBase string) *authTestEnv {
	t.Helper()
	return newAuthEnv(t, "external_ticket", func(c *config.Config) {
		c.Viz.AuthLaunchURLTmpl = "https://idp.example/launch?service={service_name}"
		c.Viz.AuthExchangeURL = exchangeURL
		c.Viz.AuthServiceSecret = "service-secret"
		c.Viz.FrontendPublicBaseURL = frontendBase
	})
}

func newExchangeServer(t *testing.T, status int, payload map[string]any) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if payload != nil {
			_ = json.NewEncoder(w).Encode(payload)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func startState(t *testing.T, client *authClient, nextPath string) string {
	t.Helper()
	rec := client.request(http.MethodGet, "/auth/external/start?next="+url.QueryEscape(nextPath), nil, nil)
	requireStatus(t, rec, http.StatusTemporaryRedirect)
	return queryValue(t, rec.Header().Get("Location"), "state")
}

func queryValue(t *testing.T, rawURL, key string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url %q: %v", rawURL, err)
	}
	value := parsed.Query().Get(key)
	if value == "" {
		t.Fatalf("missing %s in %q", key, rawURL)
	}
	return value
}

func itoa(value int64) string {
	return strconv.FormatInt(value, 10)
}

func containsAny(items []any, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------
// OIDC httptest fixture
// ------------------------------------------------------------------

type oidcFixture struct {
	server         *httptest.Server
	key            *rsa.PrivateKey
	kid            string
	groups         []string
	nonce          string
	issuerOverride string
}

func (f *oidcFixture) issuer() string {
	if f.issuerOverride != "" {
		return f.issuerOverride
	}
	return f.server.URL
}

// newOIDCFixture 起一个最小 OIDC provider（discovery/jwks/token）。
func newOIDCFixture(t *testing.T) *oidcFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	fixture := &oidcFixture{key: key, kid: "test-key-1", groups: []string{"ink-admin"}}
	jwk := map[string]any{
		"kty": "RSA",
		"kid": fixture.kid,
		"n":   base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
		"alg": "RS256",
		"use": "sig",
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	fixture.server = server
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                 server.URL,
			"authorization_endpoint": server.URL + "/authorize",
			"token_endpoint":         server.URL + "/token",
			"jwks_uri":               server.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []any{jwk}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"id_token": fixture.signIDToken()})
	})
	t.Cleanup(server.Close)
	return fixture
}

func (f *oidcFixture) signIDToken() string {
	claims := jwt.MapClaims{
		"iss":                f.issuer(),
		"aud":                "joblens",
		"sub":                "u-123",
		"preferred_username": "alice",
		"groups":             f.groups,
		"exp":                time.Now().Add(5 * time.Minute).Unix(),
	}
	if f.nonce != "" {
		claims["nonce"] = f.nonce
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = f.kid
	signed, err := token.SignedString(f.key)
	if err != nil {
		panic(err)
	}
	return signed
}

func newOIDCEnv(t *testing.T, fixture *oidcFixture) *authTestEnv {
	t.Helper()
	return newAuthEnv(t, "oidc", func(c *config.Config) {
		c.Viz.OIDCIssuer = fixture.server.URL
		c.Viz.OIDCClientID = "joblens"
		c.Viz.OIDCRedirectURI = "http://testserver/auth/oidc/callback"
		c.Viz.OIDCScopes = "openid profile"
		c.Viz.OIDCAdminGroups = `["ink-admin"]`
	})
}

func oidcLoginState(t *testing.T, client *authClient) string {
	t.Helper()
	rec := client.request(http.MethodGet, "/auth/oidc/login?next=/joblens", nil, nil)
	requireStatus(t, rec, http.StatusTemporaryRedirect)
	return queryValue(t, rec.Header().Get("Location"), "state")
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}
