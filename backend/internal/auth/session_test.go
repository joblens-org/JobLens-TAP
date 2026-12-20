package auth

// session 域测试：生命周期 / 过期删除 / IsAdmin 派生 / login state 一次性 /
// FallbackUser 与 SafeNextPath（开放重定向防护），对照 state.py 与 routes.py。

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite" // 测试用第二连接直改底层数据（模拟时间流逝）
)

func TestSessionLifecycleAndCSRF(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	user := User{Username: "alice", Permissions: []string{"user"}, Groups: []string{"g1"}}
	sid, csrf, err := s.CreateSession(ctx, user, 8*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetUser(ctx, sid)
	if err != nil || got == nil || got.Username != "alice" {
		t.Fatalf("get user: %+v %v", got, err)
	}
	if len(got.Groups) != 1 || got.Groups[0] != "g1" {
		t.Fatalf("groups lost: %v", got.Groups)
	}
	ok, err := s.ValidateCSRF(ctx, sid, csrf)
	if err != nil || !ok {
		t.Fatalf("csrf should validate: %v %v", ok, err)
	}
	ok, _ = s.ValidateCSRF(ctx, sid, "forged")
	if ok {
		t.Fatal("forged csrf accepted")
	}
	// 空 session / 空 token 拒绝
	if ok, _ := s.ValidateCSRF(ctx, "", csrf); ok {
		t.Fatal("empty session accepted")
	}
	if ok, _ := s.ValidateCSRF(ctx, sid, ""); ok {
		t.Fatal("empty token accepted")
	}
}

// TestSessionIsAdminDerived 对照 UserIdentity.from_mapping：
// is_admin = permissions 含 joblens:admin 或存储 is_admin 为真。
func TestSessionIsAdminDerivedFromPermissions(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	sid, _, err := s.CreateSession(ctx,
		User{Username: "bob", Permissions: []string{"joblens:read", AdminPermission}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetUser(ctx, sid)
	if got == nil || !got.IsAdmin {
		t.Fatalf("permission-derived admin not recognized: %+v", got)
	}

	sid2, _, err := s.CreateSession(ctx,
		User{Username: "carol", Permissions: []string{"joblens:read"}, IsAdmin: true}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got2, _ := s.GetUser(ctx, sid2)
	if got2 == nil || !got2.IsAdmin {
		t.Fatalf("stored is_admin flag not honored: %+v", got2)
	}

	sid3, _, _ := s.CreateSession(ctx,
		User{Username: "dave", Permissions: []string{"joblens:read"}}, time.Hour)
	got3, _ := s.GetUser(ctx, sid3)
	if got3 == nil || got3.IsAdmin {
		t.Fatalf("regular user must not be admin: %+v", got3)
	}
}

// TestSessionExpiredRemoved：过期会话读取失败且行被删除（对照 get_user 的
// 惰性删除）。用第二连接直改 expires_at 模拟时间流逝，避免 sleep。
func TestSessionExpiredRemoved(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "auth.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	sid, _, err := s.CreateSession(ctx, User{Username: "eve"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// 第二连接把 expires_at 改到过去（等价于时钟前进超过 TTL）
	ext, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	if _, err := ext.Exec(`UPDATE joblens_sessions SET expires_at = expires_at - 7200 WHERE session_id = ?`, sid); err != nil {
		t.Fatal(err)
	}

	if got, err := s.GetUser(ctx, sid); err != nil || got != nil {
		t.Fatalf("expired session accepted: %+v %v", got, err)
	}
	// 惰性删除：行应已不存在
	var n int
	if err := ext.QueryRow(`SELECT COUNT(*) FROM joblens_sessions WHERE session_id = ?`, sid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("expired session row not removed")
	}
	// 过期后 CSRF 校验同样失败
	if ok, _ := s.ValidateCSRF(ctx, sid, "anything"); ok {
		t.Fatal("csrf validated against expired session")
	}
}

func TestSessionDeleted(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	sid, _, err := s.CreateSession(ctx, User{Username: "frank"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetUser(ctx, sid); err != nil || got != nil {
		t.Fatalf("deleted session accepted: %+v %v", got, err)
	}
	// 重复删除幂等（对照 Python 无条件 DELETE）
	if err := s.DeleteSession(ctx, sid); err != nil {
		t.Fatalf("idempotent delete failed: %v", err)
	}
}

// TestCSRFTokenRotation：get_csrf_token 轮换后旧 token 立即失效。
func TestCSRFTokenRotation(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	sid, first, err := s.CreateSession(ctx, User{Username: "gina"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.GetCSRFToken(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if second == "" || second == first {
		t.Fatalf("token not rotated: first=%q second=%q", first, second)
	}
	if ok, _ := s.ValidateCSRF(ctx, sid, first); ok {
		t.Fatal("old csrf token still valid after rotation")
	}
	if ok, _ := s.ValidateCSRF(ctx, sid, second); !ok {
		t.Fatal("rotated csrf token rejected")
	}
	// 无效会话轮换返回空（对照 get_csrf_token None → 端点 401）
	if tok, err := s.GetCSRFToken(ctx, "no-such-session"); err != nil || tok != "" {
		t.Fatalf("rotation on invalid session: %q %v", tok, err)
	}
}

// TestLoginStateOneShot：login state 一次性消费 + 无效值拒绝（对照 consume_login_state）。
func TestLoginStateOneShot(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	state, err := s.CreateLoginState(ctx, "/joblens/jobs")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.ConsumeLoginState(ctx, state)
	if err != nil || next != "/joblens/jobs" {
		t.Fatalf("consume: %q %v", next, err)
	}
	// 一次性：重复消费失败（重放防护）
	if next, err := s.ConsumeLoginState(ctx, state); err != nil || next != "" {
		t.Fatalf("state replay accepted: %q %v", next, err)
	}
	if next, err := s.ConsumeLoginState(ctx, "forged-state"); err != nil || next != "" {
		t.Fatalf("forged state accepted: %q %v", next, err)
	}
	if next, err := s.ConsumeLoginState(ctx, ""); err != nil || next != "" {
		t.Fatalf("empty state accepted: %q %v", next, err)
	}
}

func TestFallbackUserMatrix(t *testing.T) {
	dev := FallbackUser("dev")
	if dev.Username != "dev-user" || !dev.IsAdmin {
		t.Fatalf("dev fallback wrong: %+v", dev)
	}
	if !containsString(dev.Permissions, AdminPermission) {
		t.Fatalf("dev fallback must carry admin permission: %v", dev.Permissions)
	}
	anon := FallbackUser("disabled")
	if anon.Username != "anonymous" || anon.IsAdmin {
		t.Fatalf("disabled fallback wrong: %+v", anon)
	}
	if containsString(anon.Permissions, AdminPermission) {
		t.Fatalf("disabled fallback must not be admin: %v", anon.Permissions)
	}
	// 非 dev 一律走匿名（对照 fallback_user 三元逻辑）
	other := FallbackUser("oidc")
	if other.Username != "anonymous" {
		t.Fatalf("non-dev fallback must be anonymous: %+v", other)
	}
}

// TestSafeNextPath：开放重定向防护矩阵（CWE-601）。
func TestSafeNextPath(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"/joblens", "/joblens"}, // 正常站内路径
		{"/joblens/jobs?cluster=a#x", "/joblens/jobs?cluster=a#x"},
		{"/", "/"},                           // 根路径
		{"", "/joblens"},                     // 空值回退
		{"//evil.com", "/joblens"},           // 协议相对 URL → 拒绝
		{"//evil.com/x", "/joblens"},         //
		{`/\evil.com`, "/joblens"},           // 反斜杠变体 → 拒绝
		{"https://evil.com", "/joblens"},     // 绝对 URL → 拒绝
		{"http://evil.com/path", "/joblens"}, //
		{"relative/path", "/joblens"},        // 非 / 开头 → 拒绝
		{`\\evil`, "/joblens"},               // 反斜杠开头 → 拒绝
		{"javascript:alert(1)", "/joblens"},  // 非路径 scheme → 拒绝
	}
	for _, tc := range cases {
		if got := SafeNextPath(tc.in); got != tc.want {
			t.Errorf("SafeNextPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
