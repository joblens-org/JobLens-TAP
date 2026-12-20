// Package auth 提供认证域（session/OIDC/passwd/CSRF），行为与安全约束
// 移植自 legacy Python backend/auth/{state,oidc,passwd,routes}.py。
// 存储复用 internal/store 的表与方法，本包不重复实现 SQL。
package auth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/joblens/tap/internal/store"
)

// AdminPermission 对照 Python state.ADMIN_PERMISSION；用户身份里含该权限即视为管理员。
const AdminPermission = "joblens:admin"

// User 与 store.SessionUser 同一类型（JSON 字段一一对应，互操作契约）。
type User = store.SessionUser

// Store 是 store.Store 的认证域包装：session / login state / oidc state /
// passwd 用户与访问码 / throttle 全部委托底层 store。
type Store struct {
	st *store.Store
}

// Open 打开（或创建）认证库，薄包装 store.Open。
func Open(path string) (*Store, error) {
	st, err := store.Open(path)
	if err != nil {
		return nil, fmt.Errorf("auth open: %w", err)
	}
	return &Store{st: st}, nil
}

// Close 关闭底层存储。
func (s *Store) Close() error { return s.st.Close() }

// CreateSession 对照 Python create_session：返回 session_id 与 csrf_token。
func (s *Store) CreateSession(ctx context.Context, user User, ttl time.Duration) (string, string, error) {
	return s.st.CreateSession(ctx, user, ttl)
}

// GetUser 对照 Python get_user + UserIdentity.from_mapping：过期会话返回 nil，
// 读取时重算 is_admin（ADMIN_PERMISSION 在 permissions 中或 JSON is_admin 为真）。
func (s *Store) GetUser(ctx context.Context, sessionID string) (*User, error) {
	if sessionID == "" {
		return nil, nil
	}
	sess, err := s.st.GetSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("auth get user: %w", err)
	}
	if sess == nil {
		return nil, nil
	}
	u := sess.User
	u.IsAdmin = u.IsAdmin || containsString(u.Permissions, AdminPermission)
	return &u, nil
}

// DeleteSession 对照 Python delete_session。
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	return s.st.DeleteSession(ctx, sessionID)
}

// GetCSRFToken 对照 Python get_csrf_token：验证会话有效并轮换 token。
func (s *Store) GetCSRFToken(ctx context.Context, sessionID string) (string, error) {
	return s.st.GetCSRFToken(ctx, sessionID)
}

// ValidateCSRF 对照 Python validate_csrf：底层为常量时间比较。
func (s *Store) ValidateCSRF(ctx context.Context, sessionID, token string) (bool, error) {
	return s.st.ValidateCSRF(ctx, sessionID, token)
}

// CreateLoginState 对照 Python create_login_state（TTL 5 分钟）。
func (s *Store) CreateLoginState(ctx context.Context, nextPath string) (string, error) {
	return s.st.CreateLoginState(ctx, nextPath)
}

// ConsumeLoginState 对照 Python consume_login_state：一次性消费，无效或过期返回空串。
func (s *Store) ConsumeLoginState(ctx context.Context, state string) (string, error) {
	return s.st.ConsumeLoginState(ctx, state)
}

// CreateOIDCState 对照 Python create_oidc_state：返回 state / verifier / nonce。
func (s *Store) CreateOIDCState(ctx context.Context, nextPath string) (string, string, string, error) {
	return s.st.CreateOIDCState(ctx, nextPath)
}

// ConsumeOIDCState 对照 Python consume_oidc_state：一次性消费，无效或过期返回 nil。
func (s *Store) ConsumeOIDCState(ctx context.Context, state string) (*store.OIDCState, error) {
	return s.st.ConsumeOIDCState(ctx, state)
}

// FallbackUser 对照 Python fallback_user：dev 模式返回内置管理员，
// 其余（disabled 等）返回匿名只读用户。
func FallbackUser(mode string) User {
	if mode == "dev" {
		return User{
			Username:    "dev-user",
			Permissions: []string{AdminPermission, "joblens:read", "joblens:user"},
			Groups:      []string{"dev-group"},
			Identity:    []string{"admin", "user"},
			IsAdmin:     true,
		}
	}
	return User{
		Username:    "anonymous",
		Permissions: []string{"joblens:read", "joblens:user"},
		Groups:      nil,
		Identity:    []string{"anonymous"},
		IsAdmin:     false,
	}
}

// SafeNextPath 对照 Python routes._safe_next_path：登录回跳路径只允许同源相对路径，
// 防开放重定向（CWE-601）——必须以 / 开头，且不得以 // 或 /\ 开头
// （//evil.com 会被浏览器当作协议相对 URL）。
func SafeNextPath(nextPath string) string {
	if nextPath == "" {
		return "/joblens"
	}
	if !strings.HasPrefix(nextPath, "/") ||
		strings.HasPrefix(nextPath, "//") ||
		strings.HasPrefix(nextPath, `/\`) {
		return "/joblens"
	}
	return nextPath
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
