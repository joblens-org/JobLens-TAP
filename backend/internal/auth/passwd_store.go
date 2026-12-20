// passwd 认证域：管理员账号、访问码（access code）与登录防爆破，
// 语义对照 legacy backend/auth/passwd.py 的 PasswdStore 与 passwd_login 端点，
// 存储全部委托 internal/store（表 auth_users / auth_access_codes / auth_login_throttle）。
package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/joblens/tap/internal/store"
)

const (
	adminUsername  = "admin"
	accessCodePfx  = "jl_"
	accessCodeRand = 18
)

// DefaultAdminPermissions 对照 Python DEFAULT_ADMIN_PERMISSIONS。
var DefaultAdminPermissions = []string{"joblens:admin", "joblens:user", "joblens:read"}

// 登录哨兵错误：ErrLocked 对照 HTTP 429（连续失败锁定），ErrInvalidCredentials 对照 401。
var (
	ErrLocked             = errors.New("too many attempts")
	ErrInvalidCredentials = errors.New("invalid username or password")
)

// SeedAdminIfEmpty 对照 Python seed_admin_if_empty：库中无 admin 时建号；
// adminPassword 为空则随机生成并返回明文（仅此一次，调用方负责展示与告警）。
func (s *Store) SeedAdminIfEmpty(ctx context.Context, adminPassword string) (string, error) {
	existing, err := s.st.GetUserByUsername(ctx, adminUsername)
	if err != nil {
		return "", fmt.Errorf("seed admin lookup: %w", err)
	}
	if existing != nil {
		return "", nil
	}
	password := adminPassword
	generated := false
	if password == "" {
		pw, err := tokenURLSafe(15)
		if err != nil {
			return "", err
		}
		password = pw
		generated = true
	}
	hash, err := HashPassword(password)
	if err != nil {
		return "", err
	}
	if err := s.st.UpsertUser(ctx, adminUsername, hash, DefaultAdminPermissions); err != nil {
		return "", fmt.Errorf("seed admin insert: %w", err)
	}
	if !generated {
		return "", nil
	}
	return password, nil
}

// AuthenticateUser 对照 Python authenticate_user：用户名 + 密码校验，
// 失败返回 nil（不区分「用户不存在」与「密码错误」）。
func (s *Store) AuthenticateUser(ctx context.Context, username, password string) (*User, error) {
	u, err := s.st.GetUserByUsername(ctx, username)
	if err != nil {
		return nil, fmt.Errorf("auth get user: %w", err)
	}
	if u == nil {
		return nil, nil
	}
	ok, err := VerifyPassword(password, u.PasswordHash)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	identity := []string{"user"}
	if username == adminUsername {
		identity = []string{"admin"}
	}
	return &User{
		Username:    u.Username,
		Permissions: u.Permissions,
		Groups:      nil,
		Identity:    identity,
		IsAdmin:     containsString(u.Permissions, AdminPermission),
	}, nil
}

// UpdateAdminPassword 对照 Python update_admin_password：当前密码正确才更新。
func (s *Store) UpdateAdminPassword(ctx context.Context, current, new string) (bool, error) {
	u, err := s.st.GetUserByUsername(ctx, adminUsername)
	if err != nil {
		return false, fmt.Errorf("update admin lookup: %w", err)
	}
	if u == nil {
		return false, nil
	}
	ok, err := VerifyPassword(current, u.PasswordHash)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	hash, err := HashPassword(new)
	if err != nil {
		return false, err
	}
	return true, s.st.UpsertUser(ctx, adminUsername, hash, u.Permissions)
}

// CreateAccessCode 对照 Python create_access_code：生成 jl_ 前缀明文码
// （仅返回一次），库中只存 scrypt 哈希；ttlHours 为 nil 时永不过期。
func (s *Store) CreateAccessCode(ctx context.Context, label string, permissions []string, linkedUsername *string, createdBy string, ttlHours *float64) (string, error) {
	code := accessCodePfx + mustTokenURLSafe(accessCodeRand)
	hash, err := HashPassword(code)
	if err != nil {
		return "", err
	}
	_, err = s.st.CreateAccessCode(ctx, hash, label, permissions, linkedUsername, createdBy, ttlHours)
	if err != nil {
		return "", fmt.Errorf("auth create access code: %w", err)
	}
	return code, nil
}

// AuthenticateAccessCode 对照 Python authenticate_access_code：遍历未吊销、
// 未过期的码逐一验证（库中只有哈希）；username 派生顺序 linked → label → code-{id}。
func (s *Store) AuthenticateAccessCode(ctx context.Context, code string) (*User, error) {
	codes, err := s.st.ListAccessCodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth list access codes: %w", err)
	}
	now := float64(time.Now().UnixNano()) / 1e9
	for _, c := range codes {
		if c.Revoked {
			continue
		}
		if c.ExpiresAt.Valid && c.ExpiresAt.Float64 <= now {
			continue
		}
		if ok, _ := VerifyPassword(code, c.CodeHash); ok {
			username := ""
			if c.LinkedUsername.Valid && c.LinkedUsername.String != "" {
				username = c.LinkedUsername.String
			} else if c.Label != "" {
				username = c.Label
			} else {
				username = "code-" + strconv.FormatInt(c.ID, 10)
			}
			return &User{
				Username:    username,
				Permissions: c.Permissions,
				Groups:      nil,
				Identity:    []string{"user"},
				IsAdmin:     false,
			}, nil
		}
	}
	return nil, nil
}

// ListAccessCodes 透传 store（供管理端点列举；不含明文码）。
func (s *Store) ListAccessCodes(ctx context.Context) ([]store.AccessCode, error) {
	return s.st.ListAccessCodes(ctx)
}

// RevokeAccessCode 透传 store：仅未撤销的码可吊销。
func (s *Store) RevokeAccessCode(ctx context.Context, codeID int64) (bool, error) {
	return s.st.RevokeAccessCode(ctx, codeID)
}

// RecordFailure / ResetThrottle / IsLocked 透传 store 的防爆破三件套。
func (s *Store) RecordFailure(ctx context.Context, key string) error {
	return s.st.ThrottleFail(ctx, key)
}

func (s *Store) ResetThrottle(ctx context.Context, key string) error {
	return s.st.ThrottleReset(ctx, key)
}

func (s *Store) IsLocked(ctx context.Context, key string) (bool, error) {
	return s.st.IsLocked(ctx, key)
}

// PasswdLogin 对照 Python passwd_login 端点的核心流程：throttle 前置 →
// admin 密码认证 → access code 认证兜底 → 成功清零 / 失败计数。
// cookie/origin 处理归 HTTP 层。
func (s *Store) PasswdLogin(ctx context.Context, username, password, clientHost string) (*User, error) {
	key := throttleKey(username, clientHost)
	locked, err := s.IsLocked(ctx, key)
	if err != nil {
		return nil, err
	}
	if locked {
		return nil, ErrLocked
	}
	var u *User
	if username == adminUsername {
		if u, err = s.AuthenticateUser(ctx, username, password); err != nil {
			return nil, err
		}
	}
	if u == nil {
		if u, err = s.AuthenticateAccessCode(ctx, password); err != nil {
			return nil, err
		}
	}
	if u == nil {
		if err := s.RecordFailure(ctx, key); err != nil {
			return nil, err
		}
		return nil, ErrInvalidCredentials
	}
	if err := s.ResetThrottle(ctx, key); err != nil {
		return nil, err
	}
	return u, nil
}

// throttleKey 对照 Python f"{(username or 'code')[:64]}:{host}"（按字符截断）。
func throttleKey(username, clientHost string) string {
	name := username
	if name == "" {
		name = "code"
	}
	if runes := []rune(name); len(runes) > 64 {
		name = string(runes[:64])
	}
	return name + ":" + clientHost
}

// tokenURLSafe 对照 Python secrets.token_urlsafe(n)。
func tokenURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func mustTokenURLSafe(n int) string {
	s, err := tokenURLSafe(n)
	if err != nil {
		panic(err) // crypto/rand 失败属不可恢复环境故障
	}
	return s
}
