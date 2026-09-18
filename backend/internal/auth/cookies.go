// cookie 契约：名称与属性对照 legacy state.py 常量与 routes.py _set_cookie
// （httponly=True, samesite="lax", path="/"，secure 由 JOBLENS_AUTH_COOKIE_SECURE 决定）。
package auth

import "net/http"

// Cookie 名与 Python 端逐字一致：__Host- 前缀要求 Secure + Path=/ + 无 Domain，
// 浏览器据此保证 cookie 只在 HTTPS 同站请求上携带。
const (
	SessionCookieName = "__Host-joblens_session"
	CSRFCookieName    = "__Host-joblens_csrf"
)

// SessionCookie 构造会话/CSRF cookie（对照 _set_cookie：max_age=TTL、
// httponly、secure、samesite=lax、path=/）。
func SessionCookie(name, value string, secure bool, maxAgeSeconds int) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		MaxAge:   maxAgeSeconds,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Path:     "/",
	}
}

// ClearCookie 构造删除 cookie（对照 _clear_cookie：属性一致、即刻过期、无值）。
func ClearCookie(name string, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    "",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Path:     "/",
	}
}
