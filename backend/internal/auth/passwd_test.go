package auth

// passwd 域测试：scrypt 与 Python hash_password/verify_password 互认、
// 认证 / access code / throttle 语义对照 legacy backend/auth/passwd.py。

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Python 向量（2026-09 由 legacy/backend/auth/passwd.py 实际生成）：
//
//	RANDOM：secrets.token_bytes(16) 随机 salt（真实 hash_password 输出）
//	FIXED ：salt=bytes(range(16)) 固定向量（锁定参数与编码，排除随机性）
//	FIXED2：非 ASCII 口令（UTF-8 编码一致性）
//
// 口令均为 "correct horse battery staple"（FIXED2 为 "口令密码P@ss"）。
const (
	pythonScryptHashRandom = "scrypt$16384$8$1$e9N7efSafFPwL0A1lxkgcg==$BAIJuj8zgFZH1f+nQhlcZwf0zf2KX1dmkmz+jieDh2g="
	pythonScryptHashFixed  = "scrypt$16384$8$1$AAECAwQFBgcICQoLDA0ODw==$11kKyiyYAc8G7rp3KmncMc44YlkdllIqxOa7pq0fMaU="
	pythonScryptHashUTF8   = "scrypt$16384$8$1$paWlpaWlpaWlpaWlpaWlpQ==$NfMqTUsaeqlt5FG+fStgdcBgLuzzfs5y53lLyqKACH0="
)

func TestVerifyPasswordAgainstPythonHashes(t *testing.T) {
	cases := []struct {
		name     string
		password string
		stored   string
	}{
		{"random salt vector", "correct horse battery staple", pythonScryptHashRandom},
		{"fixed salt vector", "correct horse battery staple", pythonScryptHashFixed},
		{"utf-8 password vector", "口令密码P@ss", pythonScryptHashUTF8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := VerifyPassword(tc.password, tc.stored)
			if err != nil || !ok {
				t.Fatalf("verify failed: ok=%v err=%v", ok, err)
			}
			bad, err := VerifyPassword("wrong", tc.stored)
			if err != nil || bad {
				t.Fatalf("wrong password accepted: ok=%v err=%v", bad, err)
			}
		})
	}
}

func TestHashFormatRoundTrip(t *testing.T) {
	h, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := VerifyPassword("s3cret", h)
	if err != nil || !ok {
		t.Fatalf("roundtrip failed: %v %v", ok, err)
	}
	bad, err := VerifyPassword("s4cret", h)
	if err != nil || bad {
		t.Fatalf("wrong password accepted: %v %v", bad, err)
	}
}

// TestHashPasswordFormat 断言输出格式字段与 Python 逐项一致：
// scrypt$N$r$p$salt_b64$hash_b64，N=16384 r=8 p=1，salt 16 字节、hash 32 字节（std base64）。
func TestHashPasswordFormat(t *testing.T) {
	h, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 6 {
		t.Fatalf("expected 6 parts, got %d: %q", len(parts), h)
	}
	want := []string{"scrypt", "16384", "8", "1"}
	for i, w := range want {
		if parts[i] != w {
			t.Fatalf("part %d = %q, want %q", i, parts[i], w)
		}
	}
	if n := base64DecodedLen(t, parts[4]); n != 16 {
		t.Fatalf("salt len = %d, want 16", n)
	}
	if n := base64DecodedLen(t, parts[5]); n != 32 {
		t.Fatalf("hash len = %d, want 32", n)
	}
	// 随机 salt：两次哈希不同
	h2, _ := HashPassword("s3cret")
	if h == h2 {
		t.Fatal("salt reuse detected: two hashes identical")
	}
}

// TestVerifyPasswordMalformedStored 对照 Python verify_password 的
// except (ValueError, TypeError) → False：畸形存储串一律拒绝且不报错。
func TestVerifyPasswordMalformedStored(t *testing.T) {
	for _, stored := range []string{
		"",
		"scrypt",
		"bcrypt$16384$8$1$AA==$BB==",
		"scrypt$16384$8$1",          // 段数不足
		"scrypt$abc$8$1$AA==$BB==",  // 非数字 N
		"scrypt$16384$8$1$!!!$BB==", // 非法 base64 salt
		"scrypt$16384$8$1$AA==$!!!", // 非法 base64 hash
		"scrypt$16384$8$1$$BB==",    // 空 salt
		"scrypt$16384$8$1$AA==$",    // 空 hash（dklen=0）
		"a$b$c$d$e$f",               // 段数过多
	} {
		ok, err := VerifyPassword("any", stored)
		if ok || err != nil {
			t.Fatalf("stored=%q: ok=%v err=%v, want false nil", stored, ok, err)
		}
	}
}

// ---- 认证域（auth_users）----

func TestSeedAdminIfEmpty(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// 未配置密码 → 随机生成并返回明文（仅一次）
	gen, err := s.SeedAdminIfEmpty(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(gen) < 15 { // Python token_urlsafe(15)
		t.Fatalf("generated password too short: %q", gen)
	}
	u, err := s.AuthenticateUser(ctx, "admin", gen)
	if err != nil || u == nil {
		t.Fatalf("login with generated password failed: %v %v", u, err)
	}

	// 已有账号 → 不重建（返回空，旧密码仍有效）
	again, err := s.SeedAdminIfEmpty(ctx, "newpass")
	if err != nil {
		t.Fatal(err)
	}
	if again != "" {
		t.Fatalf("second seed should be no-op, got %q", again)
	}
	if u, _ := s.AuthenticateUser(ctx, "admin", "newpass"); u != nil {
		t.Fatal("admin was re-seeded: new password accepted")
	}
}

func TestSeedAdminWithConfiguredPassword(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.SeedAdminIfEmpty(ctx, "initial-pass-123"); err != nil {
		t.Fatal(err)
	}
	u, err := s.AuthenticateUser(ctx, "admin", "initial-pass-123")
	if err != nil || u == nil {
		t.Fatalf("configured password login failed: %+v %v", u, err)
	}
	if !u.IsAdmin {
		t.Fatal("admin user must be admin")
	}
	if u.Permissions == nil || !containsString(u.Permissions, "joblens:admin") {
		t.Fatalf("admin permissions missing: %v", u.Permissions)
	}
}

func TestAuthenticateUserFailures(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.SeedAdminIfEmpty(ctx, "right-pass"); err != nil {
		t.Fatal(err)
	}
	if u, err := s.AuthenticateUser(ctx, "admin", "wrong-pass"); err != nil || u != nil {
		t.Fatalf("wrong password accepted: %+v %v", u, err)
	}
	if u, err := s.AuthenticateUser(ctx, "nobody", "right-pass"); err != nil || u != nil {
		t.Fatalf("unknown user accepted: %+v %v", u, err)
	}
}

func TestUpdateAdminPassword(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.SeedAdminIfEmpty(ctx, "old-pass-12345"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpdateAdminPassword(ctx, "bad-current", "new-pass-12345"); err != nil || ok {
		t.Fatalf("wrong current accepted: %v %v", ok, err)
	}
	ok, err := s.UpdateAdminPassword(ctx, "old-pass-12345", "new-pass-12345")
	if err != nil || !ok {
		t.Fatalf("update failed: %v %v", ok, err)
	}
	if u, _ := s.AuthenticateUser(ctx, "admin", "old-pass-12345"); u != nil {
		t.Fatal("old password still valid after change")
	}
	if u, err := s.AuthenticateUser(ctx, "admin", "new-pass-12345"); err != nil || u == nil {
		t.Fatalf("new password rejected: %+v %v", u, err)
	}
}

// ---- access code：仅存哈希、一次性明文、revoke / 过期失效 ----

func TestAccessCodeLifecycle(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	code, err := s.CreateAccessCode(ctx, "ci-bot", []string{"joblens:read"}, nil, "admin", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(code, "jl_") {
		t.Fatalf("code must have jl_ prefix: %q", code)
	}

	// 库中仅存哈希：明文不落库，哈希可验证明文
	codes, err := s.ListAccessCodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 1 {
		t.Fatalf("expected 1 code, got %d", len(codes))
	}
	if codes[0].CodeHash == code {
		t.Fatal("plaintext code stored in db")
	}
	if ok, _ := VerifyPassword(code, codes[0].CodeHash); !ok {
		t.Fatal("stored hash does not verify plaintext code")
	}

	// 验证成功：username 派生（无 linked/label 时 code-{id}）
	u, err := s.AuthenticateAccessCode(ctx, code)
	if err != nil || u == nil {
		t.Fatalf("valid code rejected: %+v %v", u, err)
	}
	if want := "ci-bot"; u.Username != want { // label 派生优先于 code-{id}
		t.Fatalf("username = %q, want %q", u.Username, want)
	}
	if u, _ := s.AuthenticateAccessCode(ctx, "jl_forged"); u != nil {
		t.Fatal("forged code accepted")
	}

	// revoke 后失效
	ok, err := s.RevokeAccessCode(ctx, codes[0].ID)
	if err != nil || !ok {
		t.Fatalf("revoke failed: %v %v", ok, err)
	}
	if u, _ := s.AuthenticateAccessCode(ctx, code); u != nil {
		t.Fatal("revoked code accepted")
	}
	// 重复 revoke 返回 false（对照 Python rowcount 语义）
	if ok, _ := s.RevokeAccessCode(ctx, codes[0].ID); ok {
		t.Fatal("double revoke returned true")
	}
}

func TestAccessCodeUsernameDerivation(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	linked := "alice"
	codeLinked, err := s.CreateAccessCode(ctx, "", []string{"joblens:read"}, &linked, "admin", nil)
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := s.AuthenticateAccessCode(ctx, codeLinked); u == nil || u.Username != "alice" {
		t.Fatalf("linked username not used: %+v", u)
	}

	// 无 label 无 linked → code-{id}
	codeAnon, err := s.CreateAccessCode(ctx, "", []string{"joblens:read"}, nil, "admin", nil)
	if err != nil {
		t.Fatal(err)
	}
	codes, _ := s.ListAccessCodes(ctx)
	u, _ := s.AuthenticateAccessCode(ctx, codeAnon)
	if u == nil {
		t.Fatal("anon code rejected")
	}
	found := false
	for _, c := range codes {
		if c.CodeHash != "" {
			if ok, _ := VerifyPassword(codeAnon, c.CodeHash); ok {
				found = true
				if want := "code-" + strconv.FormatInt(c.ID, 10); u.Username != want {
					t.Fatalf("username = %q, want %q", u.Username, want)
				}
			}
		}
	}
	if !found {
		t.Fatal("anon code not found in list")
	}
}

func TestAccessCodeExpiry(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	// 负 TTL：创建即已过期（expires_at < now）
	ttl := -0.01
	code, err := s.CreateAccessCode(ctx, "tmp", []string{"joblens:read"}, nil, "admin", &ttl)
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := s.AuthenticateAccessCode(ctx, code); u != nil {
		t.Fatal("expired code accepted")
	}
}

// ---- throttle：连续失败锁定与解锁 ----

func TestThrottleLockoutAndReset(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	key := "admin:10.0.0.1"

	for i := 1; i <= 4; i++ {
		if err := s.RecordFailure(ctx, key); err != nil {
			t.Fatal(err)
		}
		if locked, _ := s.IsLocked(ctx, key); locked {
			t.Fatalf("locked after %d fails (max 5)", i)
		}
	}
	if err := s.RecordFailure(ctx, key); err != nil {
		t.Fatal(err)
	}
	locked, err := s.IsLocked(ctx, key)
	if err != nil || !locked {
		t.Fatalf("not locked after 5 fails: %v %v", locked, err)
	}

	// 解锁：成功登录清零
	if err := s.ResetThrottle(ctx, key); err != nil {
		t.Fatal(err)
	}
	if locked, _ := s.IsLocked(ctx, key); locked {
		t.Fatal("still locked after reset")
	}
}

// ---- PasswdLogin 组合（对照 passwd_login 端点核心流程）----

func TestPasswdLoginFlow(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.SeedAdminIfEmpty(ctx, "admin-pass-123"); err != nil {
		t.Fatal(err)
	}
	code, err := s.CreateAccessCode(ctx, "bot", []string{"joblens:read"}, nil, "admin", nil)
	if err != nil {
		t.Fatal(err)
	}

	// admin 密码登录
	u, err := s.PasswdLogin(ctx, "admin", "admin-pass-123", "10.0.0.9")
	if err != nil || u == nil || u.Username != "admin" {
		t.Fatalf("admin login failed: %+v %v", u, err)
	}
	// access code 登录（任意 username，密码为码）
	u, err = s.PasswdLogin(ctx, "", code, "10.0.0.9")
	if err != nil || u == nil {
		t.Fatalf("access code login failed: %+v %v", u, err)
	}

	// 连续 5 次失败 → 锁定，第 6 次返回 ErrLocked
	for i := 0; i < 5; i++ {
		if _, err := s.PasswdLogin(ctx, "admin", "bad", "10.0.0.9"); err != ErrInvalidCredentials {
			t.Fatalf("fail %d: err = %v, want ErrInvalidCredentials", i+1, err)
		}
	}
	if _, err := s.PasswdLogin(ctx, "admin", "admin-pass-123", "10.0.0.9"); err != ErrLocked {
		t.Fatalf("locked login err = %v, want ErrLocked", err)
	}
	// 正确密码也拒绝（throttle 先于认证，对照 Python）
	if _, err := s.PasswdLogin(ctx, "admin", "bad", "10.0.0.9"); err != ErrLocked {
		t.Fatalf("locked bad login err = %v, want ErrLocked", err)
	}

	// 成功登录清零计数：解锁后正确密码可再次登录
	if err := s.ResetThrottle(ctx, "admin:10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	if u, err := s.PasswdLogin(ctx, "admin", "admin-pass-123", "10.0.0.9"); err != nil || u == nil {
		t.Fatalf("login after unlock failed: %+v %v", u, err)
	}
}

// ---- 测试辅助 ----

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func base64DecodedLen(t *testing.T, s string) int {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("bad base64 %q: %v", s, err)
	}
	return len(b)
}
