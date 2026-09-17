package store

// 认证用户域：auth_users / auth_access_codes / auth_login_throttle，
// 语义对照 legacy Python backend/auth/passwd.py。
// 时间戳为 unix 秒（REAL）。密码哈希策略（Python 的 scrypt hash_password）
// 归上层认证代码，本层只存取——故 CreateAccessCode 接受调用方算好的 code_hash。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// throttleMaxFails / throttleLockSeconds 对照 Python _MAX_FAILS / _LOCK_SECONDS。
const (
	throttleMaxFails    = 5
	throttleLockSeconds = 900
)

// User 对应 auth_users 一行；Permissions 为 JSON 数组解析结果。
type User struct {
	Username     string
	PasswordHash string
	Permissions  []string
	CreatedAt    float64
	UpdatedAt    float64
}

// GetUserByUsername 对照 Python authenticate_user 的读取部分（不含密码校验）。
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	var u User
	var perms string
	err := s.db.QueryRowContext(ctx, `
		SELECT username, password_hash, permissions, created_at, updated_at
		FROM auth_users WHERE username = ?`, username).
		Scan(&u.Username, &u.PasswordHash, &perms, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	if err := json.Unmarshal([]byte(perms), &u.Permissions); err != nil {
		return nil, fmt.Errorf("unmarshal permissions: %w", err)
	}
	return &u, nil
}

// UpsertUser 对照 Python seed_admin_if_empty / update_admin_password 的组合：
// 存在则更新密码哈希、权限与 updated_at，否则插入新行。
func (s *Store) UpsertUser(ctx context.Context, username, passwordHash string, permissions []string) error {
	perms, err := json.Marshal(permissions)
	if err != nil {
		return fmt.Errorf("marshal permissions: %w", err)
	}
	now := unixSeconds(s.now())
	return s.immTx(ctx, func(conn *sql.Conn) error {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT 1 FROM auth_users WHERE username = ?`, username).Scan(&exists); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			_, err := conn.ExecContext(ctx, `
				INSERT INTO auth_users (username, password_hash, permissions, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?)`,
				username, passwordHash, string(perms), now, now)
			return err
		}
		_, err := conn.ExecContext(ctx, `
			UPDATE auth_users SET password_hash = ?, permissions = ?, updated_at = ?
			WHERE username = ?`, passwordHash, string(perms), now, username)
		return err
	})
}

// AccessCode 对应 auth_access_codes 一行；列表查询不返回 code_hash（对照 Python）。
type AccessCode struct {
	ID             int64
	CodeHash       string
	Label          string
	Permissions    []string
	LinkedUsername sql.NullString
	CreatedBy      string
	CreatedAt      float64
	ExpiresAt      sql.NullFloat64
	Revoked        bool
}

// CreateAccessCode 对照 Python create_access_code 的存储部分：插入访问码记录，
// 返回 id。code_hash 由调用方生成（明文码不落库，Python 端同样只存哈希）。
// ttlHours 为 nil 时永不过期。
func (s *Store) CreateAccessCode(ctx context.Context, codeHash, label string, permissions []string, linkedUsername *string, createdBy string, ttlHours *float64) (int64, error) {
	perms, err := json.Marshal(permissions)
	if err != nil {
		return 0, fmt.Errorf("marshal permissions: %w", err)
	}
	now := s.now()
	var expires sql.NullFloat64
	if ttlHours != nil {
		expires = sql.NullFloat64{
			Float64: unixSeconds(now.Add(time.Duration(*ttlHours * float64(time.Hour)))),
			Valid:   true,
		}
	}
	var id int64
	err = s.immTx(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `
			INSERT INTO auth_access_codes (
				code_hash, label, permissions, linked_username, created_by,
				created_at, expires_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			codeHash, label, string(perms), linkedUsername, createdBy,
			unixSeconds(now), expires)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("create access code: %w", err)
	}
	return id, nil
}

// ListAccessCodes 对照 Python list_access_codes：按 id 倒序。
func (s *Store) ListAccessCodes(ctx context.Context) ([]AccessCode, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, code_hash, label, permissions, linked_username, created_by,
			created_at, expires_at, revoked
		FROM auth_access_codes ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list access codes: %w", err)
	}
	defer rows.Close()
	var out []AccessCode
	for rows.Next() {
		var c AccessCode
		var perms string
		if err := rows.Scan(&c.ID, &c.CodeHash, &c.Label, &perms,
			&c.LinkedUsername, &c.CreatedBy, &c.CreatedAt, &c.ExpiresAt, &c.Revoked); err != nil {
			return nil, fmt.Errorf("scan access code: %w", err)
		}
		if err := json.Unmarshal([]byte(perms), &c.Permissions); err != nil {
			return nil, fmt.Errorf("unmarshal permissions: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RevokeAccessCode 对照 Python revoke_access_code：仅对未撤销记录生效，
// 返回是否实际吊销。
func (s *Store) RevokeAccessCode(ctx context.Context, codeID int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE auth_access_codes SET revoked = 1 WHERE id = ? AND revoked = 0`, codeID)
	if err != nil {
		return false, fmt.Errorf("revoke access code: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected: %w", err)
	}
	return n > 0, nil
}

// ThrottleFail 对照 Python record_failure：失败计数 +1，达到 5 次锁定 900 秒
// （BEGIN IMMEDIATE 保证计数原子）。
func (s *Store) ThrottleFail(ctx context.Context, key string) error {
	now := s.now()
	return s.immTx(ctx, func(conn *sql.Conn) error {
		var prev sql.NullInt64
		err := conn.QueryRowContext(ctx,
			`SELECT fails FROM auth_login_throttle WHERE key = ?`, key).Scan(&prev)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		fails := 1
		if prev.Valid {
			fails = int(prev.Int64) + 1
		}
		var lockedUntil sql.NullFloat64
		if fails >= throttleMaxFails {
			lockedUntil = sql.NullFloat64{
				Float64: unixSeconds(now.Add(throttleLockSeconds * time.Second)),
				Valid:   true,
			}
		}
		_, err = conn.ExecContext(ctx, `
			INSERT INTO auth_login_throttle (key, fails, locked_until) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET
				fails = excluded.fails, locked_until = excluded.locked_until`,
			key, fails, lockedUntil)
		return err
	})
}

// ThrottleReset 对照 Python record_success：清零该 key 的计数。
func (s *Store) ThrottleReset(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM auth_login_throttle WHERE key = ?`, key)
	if err != nil {
		return fmt.Errorf("throttle reset: %w", err)
	}
	return nil
}

// IsLocked 对照 Python check_throttle：锁定窗口内返回 true。
func (s *Store) IsLocked(ctx context.Context, key string) (bool, error) {
	var lockedUntil sql.NullFloat64
	err := s.db.QueryRowContext(ctx,
		`SELECT locked_until FROM auth_login_throttle WHERE key = ?`, key).
		Scan(&lockedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check throttle: %w", err)
	}
	return lockedUntil.Valid && lockedUntil.Float64 > unixSeconds(s.now()), nil
}
