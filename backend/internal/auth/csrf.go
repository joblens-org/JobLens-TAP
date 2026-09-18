// CSRF 域：写方法（状态改变操作）的 CSRF 校验。注意：仅做 CSRF 校验，
// 不含 admin 校验——Python 的 _require_admin_csrf（passwd.py:416-422）是
// admin + CSRF 一体，admin 部分归 HTTP handler 层，接盘者勿视为等价。
// CSRF 只用于 POST/PUT 等写方法，GET 无副作用不验。
package auth

import (
	"context"
	"errors"
)

// ErrCSRF 对照 HTTP 403 "CSRF validation failed"。
var ErrCSRF = errors.New("csrf validation failed")

// isWriteMethod 无副作用方法放行（读语义）；其余一律视为写。
func isWriteMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "OPTIONS":
		return false
	default:
		return true
	}
}

// CheckWrite 校验写方法请求的 CSRF token（header 携带，会话内常量时间比较）；
// 读方法直接放行。失败返回 ErrCSRF。
func (s *Store) CheckWrite(ctx context.Context, method, sessionID, token string) error {
	if !isWriteMethod(method) {
		return nil
	}
	ok, err := s.ValidateCSRF(ctx, sessionID, token)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCSRF
	}
	return nil
}
