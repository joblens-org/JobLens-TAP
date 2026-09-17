package store

// share_tokens / agent_tokens 表操作，语义对照 legacy Python backend/db/monitor_db.py。
// 时间戳为 ISO 字符串（pythonISO 生成），与 Python 端字典序比较兼容。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ShareToken 对应 share_tokens 一行；UserGroups 为 canonical JSON 串。
type ShareToken struct {
	ID             int64
	Token          string
	ClusterName    string
	JobID          string
	UserGroups     string
	CreatedBy      string
	CreatedAt      string
	ExpiresAt      string
	Revoked        bool
	AccessCount    int64
	LastAccessedAt sql.NullString
}

const shareTokenColumns = `id, token, cluster_name, job_id, user_groups, created_by,
	created_at, expires_at, revoked, access_count, last_accessed_at`

func scanShareToken(row scanner) (*ShareToken, error) {
	var t ShareToken
	err := row.Scan(&t.ID, &t.Token, &t.ClusterName, &t.JobID, &t.UserGroups,
		&t.CreatedBy, &t.CreatedAt, &t.ExpiresAt, &t.Revoked, &t.AccessCount,
		&t.LastAccessedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan share token: %w", err)
	}
	return &t, nil
}

// CreateShareToken 对照 Python create_share_token：同参数（cluster/job/groups/
// created_by）且未撤销未过期的 token 直接复用（最早一条），否则生成新 token 插入。
func (s *Store) CreateShareToken(ctx context.Context, clusterName, jobID string, userGroups []string, createdBy string, ttlHours int) (*ShareToken, error) {
	canonical := canonicalUserGroups(userGroups)
	now := s.now()
	nowISO := pythonISO(now)
	expiresISO := pythonISO(now.Add(time.Duration(ttlHours) * time.Hour))
	var token string
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		existing, err := scanShareToken(conn.QueryRowContext(ctx, `
			SELECT `+shareTokenColumns+` FROM share_tokens
			WHERE cluster_name = ? AND job_id = ? AND user_groups = ?
				AND created_by = ? AND revoked = 0 AND expires_at > ?
			ORDER BY id ASC LIMIT 1`,
			clusterName, jobID, canonical, createdBy, nowISO))
		if err != nil {
			return err
		}
		if existing != nil {
			token = existing.Token
			return nil
		}
		token, err = tokenURLSafe(32)
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `
			INSERT INTO share_tokens (
				token, cluster_name, job_id, user_groups, created_by, created_at, expires_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			token, clusterName, jobID, canonical, createdBy, nowISO, expiresISO)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create share token: %w", err)
	}
	return s.GetShareTokenByToken(ctx, token)
}

// GetShareTokenByToken 对照 Python get_share_token_by_token。
func (s *Store) GetShareTokenByToken(ctx context.Context, token string) (*ShareToken, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+shareTokenColumns+` FROM share_tokens WHERE token = ?`, token)
	return scanShareToken(row)
}

// TouchShareToken 对照 Python touch_share_token：access_count+1 并记录访问时间。
func (s *Store) TouchShareToken(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE share_tokens
		SET access_count = access_count + 1, last_accessed_at = ?
		WHERE token = ?`, pythonISO(s.now()), token)
	if err != nil {
		return fmt.Errorf("touch share token: %w", err)
	}
	return nil
}

// AgentToken 对应 agent_tokens 一行（username 为主键）。
type AgentToken struct {
	Username    string
	Token       string
	UserGroups  string
	CreatedAt   string
	ExpiresAt   string
	Revoked     bool
	LastUsedAt  sql.NullString
}

const agentTokenColumns = `username, token, user_groups, created_at, expires_at,
	revoked, last_used_at`

func scanAgentToken(row scanner) (*AgentToken, error) {
	var t AgentToken
	err := row.Scan(&t.Username, &t.Token, &t.UserGroups, &t.CreatedAt,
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
// groups 与有效期并清撤销位，否则插入。
func (s *Store) UpsertAgentToken(ctx context.Context, username string, userGroups []string, ttlHours int) (*AgentToken, error) {
	canonical := canonicalUserGroups(userGroups)
	now := s.now()
	nowISO := pythonISO(now)
	expiresISO := pythonISO(now.Add(time.Duration(ttlHours) * time.Hour))
	token, err := tokenURLSafe(32)
	if err != nil {
		return nil, err
	}
	err = s.immTx(ctx, func(conn *sql.Conn) error {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT 1 FROM agent_tokens WHERE username = ?`, username).Scan(&exists); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			_, err := conn.ExecContext(ctx, `
				INSERT INTO agent_tokens (username, token, user_groups, created_at, expires_at)
				VALUES (?, ?, ?, ?, ?)`,
				username, token, canonical, nowISO, expiresISO)
			return err
		}
		_, err := conn.ExecContext(ctx, `
			UPDATE agent_tokens
			SET token = ?, user_groups = ?, created_at = ?, expires_at = ?, revoked = 0
			WHERE username = ?`,
			token, canonical, nowISO, expiresISO, username)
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

// RevokeAgentToken 对照 Python revoke_agent_token：按 username 置撤销位。
func (s *Store) RevokeAgentToken(ctx context.Context, username string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE agent_tokens SET revoked = 1 WHERE username = ?`, username)
	if err != nil {
		return fmt.Errorf("revoke agent token: %w", err)
	}
	return nil
}
