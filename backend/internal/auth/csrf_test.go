package auth

// CSRF 域测试：写方法校验（POST/PUT/DELETE/PATCH 必须带有效 token，
// GET/HEAD/OPTIONS 无副作用放行），对照 passwd.py _require_admin_csrf 语义。

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCheckWriteMethodCSRF(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	sid, csrf, err := s.CreateSession(ctx, User{Username: "alice"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// 读方法放行（无副作用，对照 Python「CSRF 只用于状态改变操作」）
	for _, m := range []string{"GET", "HEAD", "OPTIONS"} {
		if err := s.CheckWrite(ctx, m, sid, ""); err != nil {
			t.Fatalf("safe method %s rejected: %v", m, err)
		}
	}
	// 写方法 + 有效 token 通过
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		if err := s.CheckWrite(ctx, m, sid, csrf); err != nil {
			t.Fatalf("write method %s with valid token rejected: %v", m, err)
		}
	}
	// 写方法 + 缺失/伪造 token → ErrCSRF
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		if err := s.CheckWrite(ctx, m, sid, ""); !errors.Is(err, ErrCSRF) {
			t.Fatalf("write method %s without token: err=%v, want ErrCSRF", m, err)
		}
		if err := s.CheckWrite(ctx, m, sid, "forged"); !errors.Is(err, ErrCSRF) {
			t.Fatalf("write method %s with forged token: err=%v, want ErrCSRF", m, err)
		}
	}
	// 写方法 + 无效会话 → ErrCSRF（对照 validate_csrf 无会话 False）
	if err := s.CheckWrite(ctx, "POST", "no-such-session", csrf); !errors.Is(err, ErrCSRF) {
		t.Fatalf("write with invalid session: err=%v, want ErrCSRF", err)
	}
}
