package store

// agent_tokens 表操作，语义对照 legacy Python backend/db/monitor_db.py。
// 时间戳为 ISO 字符串（pythonISO 生成），与 Python 端字典序比较兼容。
// share_tokens 的 Go 读写已随统一令牌模型移除（DDL 保留以兼容 Python 基线，
// Phase 5 再清理）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// AgentToken 对应 agent_tokens 一行（username 为主键）。
type AgentToken struct {
	Username   string
	Token      string
	UserGroups string
	IsAdmin    bool
	CreatedAt  string
	ExpiresAt  string
	Revoked    bool
	LastUsedAt sql.NullString
}

const agentTokenColumns = `username, token, user_groups, is_admin, created_at, expires_at,
	revoked, last_used_at`

func scanAgentToken(row scanner) (*AgentToken, error) {
	var t AgentToken
	err := row.Scan(&t.Username, &t.Token, &t.UserGroups, &t.IsAdmin, &t.CreatedAt,
		&t.ExpiresAt, &t.Revoked, &t.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan agent token: %w", err)
	}
	return &t, nil
}

// UpsertAgentToken 对照 Python upsert_agent_token：存在则轮换 token、更新
// groups 与有效期并清撤销位，否则插入。isAdmin 为创建/轮换时会话的
// 管理员快照，数据面按快照放行，撤权须撤销或轮换令牌。
func (s *Store) UpsertAgentToken(ctx context.Context, username string, userGroups []string, ttlHours int, isAdmin bool) (*AgentToken, error) {
	canonical := canonicalUserGroups(userGroups)
	now := s.now()
	nowISO := pythonISO(now)
	expiresISO := pythonISO(now.Add(time.Duration(ttlHours) * time.Hour))
	token, err := tokenURLSafe(32)
	if err != nil {
		return nil, err
	}
	adminFlag := 0
	if isAdmin {
		adminFlag = 1
	}
	err = s.immTx(ctx, func(conn *sql.Conn) error {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT 1 FROM agent_tokens WHERE username = ?`, username).Scan(&exists); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			_, err := conn.ExecContext(ctx, `
				INSERT INTO agent_tokens (username, token, user_groups, is_admin, created_at, expires_at)
				VALUES (?, ?, ?, ?, ?, ?)`,
				username, token, canonical, adminFlag, nowISO, expiresISO)
			return err
		}
		_, err := conn.ExecContext(ctx, `
			UPDATE agent_tokens
			SET token = ?, user_groups = ?, is_admin = ?, created_at = ?, expires_at = ?, revoked = 0
			WHERE username = ?`,
			token, canonical, adminFlag, nowISO, expiresISO, username)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("upsert agent token: %w", err)
	}
	return s.GetAgentToken(ctx, username)
}

// GetAgentToken 对照 Python get_agent_token：按 username 查询。
func (s *Store) GetAgentToken(ctx context.Context, username string) (*AgentToken, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+agentTokenColumns+` FROM agent_tokens WHERE username = ?`, username)
	return scanAgentToken(row)
}

// GetAgentTokenByToken 对照 Python get_agent_token_by_token：按 token 查询。
func (s *Store) GetAgentTokenByToken(ctx context.Context, token string) (*AgentToken, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+agentTokenColumns+` FROM agent_tokens WHERE token = ?`, token)
	return scanAgentToken(row)
}

// TouchAgentToken 对照 Python touch_agent_token：记录最近使用时间。
func (s *Store) TouchAgentToken(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE agent_tokens SET last_used_at = ? WHERE token = ?`,
		pythonISO(s.now()), token)
	if err != nil {
		return fmt.Errorf("touch agent token: %w", err)
	}
	return nil
}

// RenewAgentToken 令牌面自续期：不轮换 token 值、不改 user_groups/is_admin
// 快照，仅把 expires_at 推进到 max(既有值, now+ttlHours)——TTL 调小或更长
// TTL 签发的存量令牌不会被续期反向缩短。撤销行不更新（返回撤销后的现状，
// 由调用方按 410 拒绝）。对照 Renew 语义见 agent-api.md §2。
func (s *Store) RenewAgentToken(ctx context.Context, token string, ttlHours int) (*AgentToken, error) {
	current, err := s.GetAgentTokenByToken(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("renew agent token: %w", err)
	}
	if current == nil {
		return nil, nil
	}
	expiresISO := pythonISO(s.now().Add(time.Duration(ttlHours) * time.Hour))
	if current.ExpiresAt >= expiresISO {
		// 既有有效期不早于新值：保持不变（不缩短），仍返回现状。
		return current, nil
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE agent_tokens SET expires_at = ? WHERE token = ? AND revoked = 0`,
		expiresISO, token); err != nil {
		return nil, fmt.Errorf("renew agent token: %w", err)
	}
	return s.GetAgentTokenByToken(ctx, token)
}

// RevokeAgentToken 对照 Python revoke_agent_token：按 username 置撤销位。
func (s *Store) RevokeAgentToken(ctx context.Context, username string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE agent_tokens SET revoked = 1 WHERE username = ?`, username)
	if err != nil {
		return fmt.Errorf("revoke agent token: %w", err)
	}
	return nil
}
