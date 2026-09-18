package store

// 会话与登录态存储：joblens_sessions / joblens_login_states / joblens_oidc_states，
// 语义对照 legacy Python backend/auth/state.py。
// 时间戳为 unix 秒（REAL），一次性消费（login/oidc state）以 BEGIN IMMEDIATE
// 事务内「读+删」保证原子。

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// loginStateTTL / oidcStateTTL 对照 Python 中的固定值（5 分钟 / 300 秒）。
const (
	loginStateTTL = 5 * time.Minute
	oidcStateTTL  = 300 * time.Second
)

// SessionUser 与 Python UserIdentity.to_dict 的 JSON 字段一一对应（互操作契约）。
type SessionUser struct {
	Username    string   `json:"username"`
	Permissions []string `json:"permissions"`
	Groups      []string `json:"groups"`
	Identity    []string `json:"identity"`
	IsAdmin     bool     `json:"is_admin"`
}

// Session 是一条有效会话。
type Session struct {
	User      SessionUser
	CSRFToken string
	ExpiresAt time.Time
}

// CreateSession 对照 Python create_session：生成 session_id 与 csrf_token，
// 顺带清理过期会话。TTL 由调用方传入（Python 端来自配置）。
func (s *Store) CreateSession(ctx context.Context, user SessionUser, ttl time.Duration) (string, string, error) {
	sessionID, err := tokenURLSafe(32)
	if err != nil {
		return "", "", err
	}
	csrfToken, err := tokenURLSafe(32)
	if err != nil {
		return "", "", err
	}
	now := s.now()
	// json.Marshal 默认不转义非 ASCII，与 Python ensure_ascii=False 一致
	userJSON, err := json.Marshal(user)
	if err != nil {
		return "", "", fmt.Errorf("marshal user: %w", err)
	}
	err = s.immTx(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx,
			`DELETE FROM joblens_sessions WHERE expires_at <= ?`, unixSeconds(now)); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `
			INSERT INTO joblens_sessions (session_id, user_json, csrf_token, expires_at)
			VALUES (?, ?, ?, ?)`,
			sessionID, string(userJSON), csrfToken, unixSeconds(now.Add(ttl)))
		return err
	})
	if err != nil {
		return "", "", fmt.Errorf("create session: %w", err)
	}
	return sessionID, csrfToken, nil
}

// GetSession 对照 Python get_user：按 session_id 读取；已过期则删除并返回 nil。
func (s *Store) GetSession(ctx context.Context, sessionID string) (*Session, error) {
	var userJSON, csrf string
	var expires float64
	err := s.db.QueryRowContext(ctx, `
		SELECT user_json, csrf_token, expires_at FROM joblens_sessions
		WHERE session_id = ?`, sessionID).Scan(&userJSON, &csrf, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get session: %w", err)
	}
	expiresAt := time.Unix(0, int64(expires*1e9)).UTC()
	if !expiresAt.After(s.now()) {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM joblens_sessions WHERE session_id = ?`, sessionID); err != nil {
			return nil, fmt.Errorf("delete expired session: %w", err)
		}
		return nil, nil
	}
	var user SessionUser
	if err := json.Unmarshal([]byte(userJSON), &user); err != nil {
		return nil, fmt.Errorf("unmarshal user_json: %w", err)
	}
	return &Session{User: user, CSRFToken: csrf, ExpiresAt: expiresAt}, nil
}

// GetCSRFToken 对照 Python get_csrf_token：单条 UPDATE 完成「会话有效性验证 +
// token 轮换」；无效会话返回空串并顺带清理过期会话。
func (s *Store) GetCSRFToken(ctx context.Context, sessionID string) (string, error) {
	newToken, err := tokenURLSafe(32)
	if err != nil {
		return "", err
	}
	now := unixSeconds(s.now())
	res, err := s.db.ExecContext(ctx, `
		UPDATE joblens_sessions SET csrf_token = ?
		WHERE session_id = ? AND expires_at > ?`, newToken, sessionID, now)
	if err != nil {
		return "", fmt.Errorf("rotate csrf: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM joblens_sessions WHERE expires_at <= ?`, now); err != nil {
			return "", fmt.Errorf("purge expired sessions: %w", err)
		}
		return "", nil
	}
	return newToken, nil
}

// ValidateCSRF 对照 Python validate_csrf：常量时间比较。
func (s *Store) ValidateCSRF(ctx context.Context, sessionID, token string) (bool, error) {
	if sessionID == "" || token == "" {
		return false, nil
	}
	var expected string
	err := s.db.QueryRowContext(ctx, `
		SELECT csrf_token FROM joblens_sessions
		WHERE session_id = ? AND expires_at > ?`,
		sessionID, unixSeconds(s.now())).Scan(&expected)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("validate csrf: %w", err)
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(token)) == 1, nil
}

// DeleteSession 对照 Python delete_session。
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM joblens_sessions WHERE session_id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// CreateLoginState 对照 Python create_login_state：TTL 5 分钟，顺带清理过期态。
func (s *Store) CreateLoginState(ctx context.Context, nextPath string) (string, error) {
	state, err := tokenURLSafe(32)
	if err != nil {
		return "", err
	}
	now := s.now()
	err = s.immTx(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx,
			`DELETE FROM joblens_login_states WHERE expires_at <= ?`, unixSeconds(now)); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `
			INSERT INTO joblens_login_states (state, next_path, expires_at)
			VALUES (?, ?, ?)`,
			state, nextPath, unixSeconds(now.Add(loginStateTTL)))
		return err
	})
	if err != nil {
		return "", fmt.Errorf("create login state: %w", err)
	}
	return state, nil
}

// ConsumeLoginState 对照 Python consume_login_state：一次性消费，
// BEGIN IMMEDIATE 内「读+删」原子；不存在或过期返回空串。
func (s *Store) ConsumeLoginState(ctx context.Context, state string) (string, error) {
	if state == "" {
		return "", nil
	}
	now := unixSeconds(s.now())
	var nextPath string
	var expires float64
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, `
			SELECT next_path, expires_at FROM joblens_login_states WHERE state = ?`,
			state).Scan(&nextPath, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx,
			`DELETE FROM joblens_login_states WHERE state = ?`, state)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("consume login state: %w", err)
	}
	if nextPath == "" || expires <= now {
		return "", nil
	}
	return nextPath, nil
}

// OIDCState 是一次性 OIDC 登录态（PKCE）。
type OIDCState struct {
	CodeVerifier string
	Nonce        string
	NextPath     string
}

// CreateOIDCState 对照 Python create_oidc_state：TTL 300 秒，返回
// state / code_verifier / nonce 三元组。
func (s *Store) CreateOIDCState(ctx context.Context, nextPath string) (string, string, string, error) {
	state, err := tokenURLSafe(32)
	if err != nil {
		return "", "", "", err
	}
	codeVerifier, err := tokenURLSafe(48)
	if err != nil {
		return "", "", "", err
	}
	nonce, err := tokenURLSafe(24)
	if err != nil {
		return "", "", "", err
	}
	now := s.now()
	err = s.immTx(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx,
			`DELETE FROM joblens_oidc_states WHERE expires_at <= ?`, unixSeconds(now)); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `
			INSERT INTO joblens_oidc_states (state, code_verifier, nonce, next_path, expires_at)
			VALUES (?, ?, ?, ?, ?)`,
			state, codeVerifier, nonce, nextPath, unixSeconds(now.Add(oidcStateTTL)))
		return err
	})
	if err != nil {
		return "", "", "", fmt.Errorf("create oidc state: %w", err)
	}
	return state, codeVerifier, nonce, nil
}

// ConsumeOIDCState 对照 Python consume_oidc_state：一次性消费；
// 不存在或过期返回 nil。
func (s *Store) ConsumeOIDCState(ctx context.Context, state string) (*OIDCState, error) {
	if state == "" {
		return nil, nil
	}
	now := unixSeconds(s.now())
	var st OIDCState
	var expires float64
	found := false
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, `
			SELECT code_verifier, nonce, next_path, expires_at
			FROM joblens_oidc_states WHERE state = ?`,
			state).Scan(&st.CodeVerifier, &st.Nonce, &st.NextPath, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		_, err = conn.ExecContext(ctx,
			`DELETE FROM joblens_oidc_states WHERE state = ?`, state)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("consume oidc state: %w", err)
	}
	if !found || expires <= now {
		return nil, nil
	}
	return &st, nil
}
