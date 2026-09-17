package auth

// OIDC 域测试：httptest 提供 discovery / JWKS / token 端点 + RSA 临时密钥，
// 覆盖 PKCE S256、授权 URL、RS256 验签与错签发者/过期/nonce 不符/坏签名/
// 未知 kid 的拒绝路径，对照 legacy backend/auth/oidc.py。

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testKID      = "test-key-1"
	pkceVerifier = "test-verifier-0123456789_abcdefghijklmnopqrstuvwxyz"
	// 由 Python base64.urlsafe_b64encode(sha256(verifier)).rstrip("=") 生成
	pkceChallenge = "BTR0G9HSHM8Q3y4yZ8IyN07iSks8G0WQlw0LnSxs3Ls"
)

// oidcTestServer 模拟 OIDC provider：discovery / JWKS / token 三端点，
// 计数器供缓存断言；idToken 可注入以构造各拒绝场景。
type oidcTestServer struct {
	server    *httptest.Server
	key       *rsa.PrivateKey // 正规签名密钥
	otherKey  *rsa.PrivateKey // 坏签名场景用另一把密钥
	discoHits atomic.Int64
	jwksHits  atomic.Int64
	tokenHits atomic.Int64
	lastForm  atomic.Value // url.Values：token 端点收到的表单
	idToken   atomic.Value // string：token 端点返回的 id_token
}

func newOIDCTestServer(t *testing.T) *oidcTestServer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ts := &oidcTestServer{key: key, otherKey: otherKey}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		ts.discoHits.Add(1)
		writeJSON(w, map[string]string{
			"issuer":                 ts.server.URL,
			"authorization_endpoint": ts.server.URL + "/authorize",
			"token_endpoint":         ts.server.URL + "/token",
			"jwks_uri":               ts.server.URL + "/jwks",
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		ts.jwksHits.Add(1)
		writeJSON(w, map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA", "use": "sig", "alg": "RS256", "kid": testKID,
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": "AQAB",
			}},
		})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		ts.tokenHits.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		ts.lastForm.Store(r.PostForm)
		tok, _ := ts.idToken.Load().(string)
		if tok == "" {
			writeJSON(w, map[string]string{"error": "no id_token configured"})
			return
		}
		writeJSON(w, map[string]string{"access_token": "at", "token_type": "Bearer", "id_token": tok})
	})

	ts.server = httptest.NewServer(mux)
	t.Cleanup(ts.server.Close)
	return ts
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// signIDToken 用指定密钥签发 RS256 id_token（kid / iss / aud / exp / claims 可控）。
func (ts *oidcTestServer) signIDToken(t *testing.T, key *rsa.PrivateKey, kid, issuer, aud, sub, username, nonce string, groups []string, exp time.Time) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": issuer,
		"sub": sub,
		"aud": aud,
		"exp": exp.Unix(),
		"iat": time.Now().Add(-time.Minute).Unix(),
	}
	if username != "" {
		claims["preferred_username"] = username
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	if groups != nil {
		claims["groups"] = groups
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (ts *oidcTestServer) validIDToken(t *testing.T, nonce string) string {
	return ts.signIDToken(t, ts.key, testKID, ts.server.URL, "joblens-client", "user-123",
		"alice", nonce, []string{"grp-a"}, time.Now().Add(5*time.Minute))
}

// newTestClient 建立指向测试 server 的客户端。
func (ts *oidcTestServer) newTestClient(adminGroups ...string) *OIDCClient {
	return NewOIDCClient(OIDCSettings{
		Issuer:      ts.server.URL,
		ClientID:    "joblens-client",
		RedirectURI: ts.server.URL + "/callback",
		Scopes:      "openid profile",
		AdminGroups: adminGroups,
		Timeout:     5 * time.Second,
	})
}

// TestOIDCClientTLSVerifyDefault：零值配置必须校验证书（对照 legacy
// tls_verify 默认 true）；显式 InsecureTLS=true 才跳过——防危险默认回归。
func TestOIDCClientTLSVerifyDefault(t *testing.T) {
	transport := func(c *OIDCClient) *http.Transport {
		tr, ok := c.hc.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("unexpected transport %T", c.hc.Transport)
		}
		return tr
	}

	// 零值：InsecureTLS 未设置 → 不跳过校验（TLSClientConfig 为 nil 即系统默认验证）
	c := NewOIDCClient(OIDCSettings{Issuer: "https://sso.example.com"})
	cfg := transport(c).TLSClientConfig
	if cfg != nil && cfg.InsecureSkipVerify {
		t.Fatal("zero-value settings silently disabled TLS verification")
	}

	// 显式开启才跳过（对应 JOBLENS_AUTH_OIDC_TLS_VERIFY=false）
	cSkip := NewOIDCClient(OIDCSettings{Issuer: "https://sso.example.com", InsecureTLS: true})
	cfgSkip := transport(cSkip).TLSClientConfig
	if cfgSkip == nil || !cfgSkip.InsecureSkipVerify {
		t.Fatal("explicit InsecureTLS=true must skip verification")
	}
}

// ---- PKCE ----

func TestPKCECodeChallengeS256(t *testing.T) {
	if got := CodeChallengeS256(pkceVerifier); got != pkceChallenge {
		t.Fatalf("challenge = %q, want Python 向量 %q", got, pkceChallenge)
	}
}

func TestNewCodeVerifier(t *testing.T) {
	v1, err := NewCodeVerifier()
	if err != nil {
		t.Fatal(err)
	}
	v2, _ := NewCodeVerifier()
	// 对照 Python secrets.token_urlsafe(48)：48 字节 → 64 字符 URL-safe base64
	if len(v1) != 64 {
		t.Fatalf("verifier len = %d, want 64", len(v1))
	}
	if v1 == v2 {
		t.Fatal("verifier not random")
	}
	for _, c := range v1 {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", c) {
			t.Fatalf("verifier has non-urlsafe char %q", c)
		}
	}
	// 自洽：challenge 是 verifier 的 S256
	if CodeChallengeS256(v1) == CodeChallengeS256(v2) {
		t.Fatal("challenge collision")
	}
}

// ---- 授权 URL ----

func TestAuthCodeURL(t *testing.T) {
	ts := newOIDCTestServer(t)
	c := ts.newTestClient()
	raw := c.AuthCodeURL("st-123", "no-456", pkceChallenge)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "http" || !strings.HasPrefix(u.Path, "/") {
		t.Fatalf("auth url not absolute endpoint: %q", raw)
	}
	// 端点来自 discovery 文档
	if !strings.Contains(raw, "/authorize") {
		t.Fatalf("auth url must use discovery authorization_endpoint: %q", raw)
	}
	q := u.Query()
	want := map[string]string{
		"response_type":         "code",
		"client_id":             "joblens-client",
		"redirect_uri":          ts.server.URL + "/callback",
		"scope":                 "openid profile",
		"state":                 "st-123",
		"nonce":                 "no-456",
		"code_challenge":        pkceChallenge,
		"code_challenge_method": "S256",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("query %s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q) != len(want) {
		t.Errorf("unexpected extra query params: %v", q)
	}
}

// ---- Exchange 成功路径 ----

func TestExchangeSuccess(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.validIDToken(t, "no-456"))
	c := ts.newTestClient()

	claims, err := c.Exchange(context.Background(), "auth-code-1", "verifier-xyz")
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "user-123" {
		t.Fatalf("sub = %q", claims.Subject)
	}
	if claims.PreferredUsername != "alice" {
		t.Fatalf("preferred_username = %q", claims.PreferredUsername)
	}
	if len(claims.Groups) != 1 || claims.Groups[0] != "grp-a" {
		t.Fatalf("groups = %v", claims.Groups)
	}
	if claims.Nonce != "no-456" {
		t.Fatalf("nonce = %q", claims.Nonce)
	}

	// token 端点表单逐项对照 Python _exchange_code
	form, _ := ts.lastForm.Load().(url.Values)
	for k, v := range map[string]string{
		"grant_type":    "authorization_code",
		"code":          "auth-code-1",
		"redirect_uri":  ts.server.URL + "/callback",
		"client_id":     "joblens-client",
		"code_verifier": "verifier-xyz",
	} {
		if form.Get(k) != v {
			t.Errorf("token form %s = %q, want %q", k, form.Get(k), v)
		}
	}
}

// ---- 拒绝路径 ----

func TestExchangeRejectsWrongIssuer(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.signIDToken(t, ts.key, testKID, "https://evil.example",
		"joblens-client", "u", "u", "", nil, time.Now().Add(5*time.Minute)))
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("wrong issuer accepted")
	}
}

func TestExchangeRejectsWrongAudience(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.signIDToken(t, ts.key, testKID, ts.server.URL,
		"other-client", "u", "u", "", nil, time.Now().Add(5*time.Minute)))
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("wrong audience accepted")
	}
}

func TestExchangeRejectsExpiredToken(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.signIDToken(t, ts.key, testKID, ts.server.URL,
		"joblens-client", "u", "u", "", nil, time.Now().Add(-5*time.Minute)))
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("expired token accepted")
	}
}

func TestExchangeRejectsMissingExp(t *testing.T) {
	ts := newOIDCTestServer(t)
	// 手工构造无 exp 的 token（Python options require exp）
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": ts.server.URL, "sub": "u", "aud": "joblens-client",
	})
	tok.Header["kid"] = testKID
	s, err := tok.SignedString(ts.key)
	if err != nil {
		t.Fatal(err)
	}
	ts.idToken.Store(s)
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("token without exp accepted")
	}
}

func TestExchangeRejectsBadSignature(t *testing.T) {
	ts := newOIDCTestServer(t)
	// 用另一把密钥签（JWKS 里没有它的公钥但 kid 相同）
	ts.idToken.Store(ts.signIDToken(t, ts.otherKey, testKID, ts.server.URL,
		"joblens-client", "u", "u", "", nil, time.Now().Add(5*time.Minute)))
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("bad signature accepted")
	}
}

func TestExchangeRejectsUnknownKid(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.signIDToken(t, ts.key, "unknown-kid", ts.server.URL,
		"joblens-client", "u", "u", "", nil, time.Now().Add(5*time.Minute)))
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("unknown kid accepted")
	}
}

// TestExchangeRejectsUnknownKidAfterWarmCache：先成功交换预热 JWKS 缓存，
// 再用缓存中不存在的 kid——覆盖 jwksKey「缓存未过期但 kid miss → 强制刷新
// 二次查找」路径（密钥刚轮换场景，对照 _pick_jwk 的二次 fetch）。
func TestExchangeRejectsUnknownKidAfterWarmCache(t *testing.T) {
	ts := newOIDCTestServer(t)
	c := ts.newTestClient()

	// 预热：一次成功 Exchange 让 discovery 与 JWKS 进入缓存
	ts.idToken.Store(ts.validIDToken(t, ""))
	if _, err := c.Exchange(context.Background(), "warm", "v"); err != nil {
		t.Fatal(err)
	}
	discoAfterWarm := ts.discoHits.Load()
	jwksAfterWarm := ts.jwksHits.Load()

	// 换 unknown-kid token：缓存内 miss 必须触发 JWKS 强制刷新（计数 +1）后仍拒
	ts.idToken.Store(ts.signIDToken(t, ts.key, "rotated-away-kid", ts.server.URL,
		"joblens-client", "u", "u", "", nil, time.Now().Add(5*time.Minute)))
	if _, err := c.Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("unknown kid accepted against warm cache")
	}
	if n := ts.jwksHits.Load(); n != jwksAfterWarm+1 {
		t.Fatalf("jwks refresh on kid miss: hits %d → %d, want +1", jwksAfterWarm, n)
	}
	if n := ts.discoHits.Load(); n != discoAfterWarm {
		t.Fatalf("discovery should stay cached: %d → %d", discoAfterWarm, n)
	}
}

func TestExchangeRejectsAlgNone(t *testing.T) {
	ts := newOIDCTestServer(t)
	// alg=none 的伪造 token（无签名）
	tok := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"iss": ts.server.URL, "sub": "u", "aud": "joblens-client",
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	s, err := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	ts.idToken.Store(s)
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("alg=none token accepted")
	}
}

func TestExchangeRejectsMissingSub(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.signIDToken(t, ts.key, testKID, ts.server.URL,
		"joblens-client", "", "u", "", nil, time.Now().Add(5*time.Minute)))
	if _, err := ts.newTestClient().Exchange(context.Background(), "c", "v"); err == nil {
		t.Fatal("token without sub accepted")
	}
}

// ---- Login 完整流程（含 state 一次性消费与 nonce 校验）----

func TestLoginFullFlow(t *testing.T) {
	ts := newOIDCTestServer(t)
	s := openTestStore(t)
	ctx := context.Background()
	c := ts.newTestClient("admins")

	// 对照 oidc_login：create_oidc_state + challenge
	state, verifier, nonce, err := s.CreateOIDCState(ctx, "/joblens/jobs")
	if err != nil {
		t.Fatal(err)
	}
	challenge := CodeChallengeS256(verifier)
	if raw := c.AuthCodeURL(state, nonce, challenge); !strings.Contains(raw, "code_challenge_method=S256") {
		t.Fatalf("auth url missing S256: %q", raw)
	}

	// token 端点回放合法 token（nonce 与 state 中一致）
	ts.idToken.Store(ts.validIDToken(t, nonce))

	res, err := c.Login(ctx, s, "auth-code-1", state)
	if err != nil {
		t.Fatal(err)
	}
	if res.User.Username != "alice" {
		t.Fatalf("username = %q, want alice", res.User.Username)
	}
	// grp-a 不在 admin 组 → 非管理员
	if res.User.IsAdmin {
		t.Fatal("non-admin group got admin")
	}
	if res.NextPath != "/joblens/jobs" {
		t.Fatalf("next path = %q", res.NextPath)
	}

	// state 一次性：重放同一 state 必须失败
	if _, err := c.Login(ctx, s, "auth-code-1", state); err == nil {
		t.Fatal("state replay accepted")
	}
}

func TestLoginNonceMismatchRejected(t *testing.T) {
	ts := newOIDCTestServer(t)
	s := openTestStore(t)
	ctx := context.Background()
	c := ts.newTestClient()

	state, _, nonce, err := s.CreateOIDCState(ctx, "/joblens")
	if err != nil {
		t.Fatal(err)
	}
	// token 带的 nonce 与 state 存的不同
	ts.idToken.Store(ts.validIDToken(t, "attacker-nonce"))
	if _, err := c.Login(ctx, s, "code", state); err == nil {
		t.Fatal("nonce mismatch accepted")
	}
	_ = nonce
}

func TestLoginInvalidStateRejected(t *testing.T) {
	ts := newOIDCTestServer(t)
	s := openTestStore(t)
	ts.idToken.Store(ts.validIDToken(t, ""))
	if _, err := ts.newTestClient().Login(context.Background(), s, "code", "forged-state"); err == nil {
		t.Fatal("forged state accepted")
	}
}

// ---- discovery 缓存 ----

func TestDiscoveryCached(t *testing.T) {
	ts := newOIDCTestServer(t)
	ts.idToken.Store(ts.validIDToken(t, ""))
	c := ts.newTestClient()

	for i := 0; i < 3; i++ {
		if _, err := c.Exchange(context.Background(), "c", "v"); err != nil {
			t.Fatal(err)
		}
	}
	if n := ts.discoHits.Load(); n != 1 {
		t.Fatalf("discovery fetched %d times, want 1 (cached)", n)
	}
	if n := ts.jwksHits.Load(); n != 1 {
		t.Fatalf("jwks fetched %d times, want 1 (cached)", n)
	}
	if n := ts.tokenHits.Load(); n != 3 {
		t.Fatalf("token endpoint hit %d times, want 3", n)
	}
}

// ---- 身份构造 ----

func TestIdentityFromClaims(t *testing.T) {
	// admin 组交集 → is_admin + joblens:admin 权限
	admin := IdentityFromClaims(&TokenClaims{
		Subject: "s1", PreferredUsername: "boss", Groups: []string{"a", "admins"},
	}, []string{"admins"})
	if !admin.IsAdmin || !containsString(admin.Permissions, AdminPermission) {
		t.Fatalf("admin identity wrong: %+v", admin)
	}
	if admin.Username != "boss" {
		t.Fatalf("username = %q, want boss", admin.Username)
	}

	// 无交集 → 普通用户
	user := IdentityFromClaims(&TokenClaims{
		Subject: "s2", PreferredUsername: "", Groups: []string{"a"},
	}, []string{"admins"})
	if user.IsAdmin {
		t.Fatalf("regular user got admin: %+v", user)
	}
	// preferred_username 缺失 → 回退 sub（对照 Python preferred_username or sub）
	if user.Username != "s2" {
		t.Fatalf("username fallback = %q, want s2", user.Username)
	}
}
