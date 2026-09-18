package auth

// cookie 契约测试：名称与属性对照 state.py 常量与 routes.py _set_cookie/_clear_cookie
// （httponly=true, secure=可配置, samesite=lax, path=/, max_age=session TTL）。

import (
	"net/http"
	"testing"
	"time"
)

// Cookie 名必须是 Python 端同名常量（浏览器契约，前端/网关均依赖）。
const (
	wantSessionCookieName = "__Host-joblens_session"
	wantCSRFCookieName    = "__Host-joblens_csrf"
)

func TestCookieNameConstants(t *testing.T) {
	if SessionCookieName != wantSessionCookieName {
		t.Fatalf("SessionCookieName = %q, want %q", SessionCookieName, wantSessionCookieName)
	}
	if CSRFCookieName != wantCSRFCookieName {
		t.Fatalf("CSRFCookieName = %q, want %q", CSRFCookieName, wantCSRFCookieName)
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	ttl := 8 * time.Hour
	c := SessionCookie(SessionCookieName, "sid123", true, int(ttl.Seconds()))
	if c.Name != wantSessionCookieName || c.Value != "sid123" {
		t.Fatalf("name/value wrong: %+v", c)
	}
	if !c.HttpOnly {
		t.Fatal("cookie must be HttpOnly")
	}
	if !c.Secure {
		t.Fatal("__Host- cookie must be Secure")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("SameSite = %v, want Lax", c.SameSite)
	}
	if c.Path != "/" {
		t.Fatalf("Path = %q, want /", c.Path)
	}
	if c.MaxAge != int(ttl.Seconds()) {
		t.Fatalf("MaxAge = %d, want %d", c.MaxAge, int(ttl.Seconds()))
	}

	// 本地 HTTP 开发：secure=false（对照 get_auth_cookie_secure 显式关闭）
	dev := SessionCookie(SessionCookieName, "sid123", false, int(ttl.Seconds()))
	if dev.Secure {
		t.Fatal("secure=false must clear Secure flag")
	}
	if !dev.HttpOnly || dev.SameSite != http.SameSiteLaxMode || dev.Path != "/" {
		t.Fatalf("dev cookie attributes changed: %+v", dev)
	}
}

func TestClearCookieAttributes(t *testing.T) {
	c := ClearCookie(SessionCookieName, true)
	if c.Name != wantSessionCookieName {
		t.Fatalf("name = %q", c.Name)
	}
	if c.MaxAge >= 0 {
		t.Fatalf("clear cookie MaxAge = %d, want negative", c.MaxAge)
	}
	if c.Value != "" {
		t.Fatalf("clear cookie must drop value, got %q", c.Value)
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("clear cookie attributes wrong: %+v", c)
	}
}
