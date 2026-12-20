package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AdminBatchRecord 保存批次元数据与包含逐节点结果的 JSON 检查点。
// 存储层不解释载荷结构和状态流转，避免依赖管理员服务包。
type AdminBatchRecord struct {
	ID             string
	Actor          string
	IdempotencyKey string
	RequestHash    string
	ClusterName    string
	Status         string
	Payload        json.RawMessage
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ErrAdminBatchConflict 表示同一操作者的幂等键已用于不同请求。
var ErrAdminBatchConflict = errors.New("admin batch idempotency key conflicts with request")

const adminBatchColumns = `id, actor, idempotency_key, request_hash, cluster_name, status, payload, created_at, updated_at`

// 固定小数秒精度保证 SQLite 文本排序与时间顺序一致。
const adminBatchTimeLayout = "2006-01-02T15:04:05.000000000Z"

// CreateAdminBatch 在写事务内查重并插入，跨连接、跨 Store 仍只创建一个批次。
func (s *Store) CreateAdminBatch(ctx context.Context, record AdminBatchRecord) (AdminBatchRecord, bool, error) {
	for _, required := range []string{record.ID, record.Actor, record.IdempotencyKey, record.RequestHash, record.ClusterName, record.Status} {
		if strings.TrimSpace(required) == "" {
			return AdminBatchRecord{}, false, fmt.Errorf("invalid admin batch metadata")
		}
	}
	if !json.Valid(record.Payload) {
		return AdminBatchRecord{}, false, fmt.Errorf("invalid admin batch payload JSON")
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = s.now()
	}
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = record.CreatedAt
	}
	record.CreatedAt, record.UpdatedAt = record.CreatedAt.UTC(), record.UpdatedAt.UTC()
	result, created := record, false
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		existing, err := scanAdminBatch(conn.QueryRowContext(ctx,
			`SELECT `+adminBatchColumns+` FROM admin_batches WHERE actor = ? AND idempotency_key = ?`, record.Actor, record.IdempotencyKey))
		if err != nil {
			return err
		}
		if existing != nil {
			result = *existing
			if existing.RequestHash != record.RequestHash {
				return ErrAdminBatchConflict
			}
			return nil
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO admin_batches
			(id, actor, idempotency_key, request_hash, cluster_name, status, payload, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			record.ID, record.Actor, record.IdempotencyKey, record.RequestHash, record.ClusterName, record.Status,
			string(record.Payload), record.CreatedAt.Format(adminBatchTimeLayout), record.UpdatedAt.Format(adminBatchTimeLayout))
		if err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return result, false, fmt.Errorf("create admin batch: %w", err)
	}
	return result, created, nil
}

// GetAdminBatch 返回指定批次，不存在时返回 nil。
func (s *Store) GetAdminBatch(ctx context.Context, id string) (*AdminBatchRecord, error) {
	return scanAdminBatch(s.db.QueryRowContext(ctx,
		`SELECT `+adminBatchColumns+` FROM admin_batches WHERE id = ?`, id))
}

// FindAdminBatchByKey 幂等键仅在操作者范围内生效。
func (s *Store) FindAdminBatchByKey(ctx context.Context, actor, key string) (*AdminBatchRecord, error) {
	return scanAdminBatch(s.db.QueryRowContext(ctx,
		`SELECT `+adminBatchColumns+` FROM admin_batches WHERE actor = ? AND idempotency_key = ?`, actor, key))
}

// ListAdminBatches 按创建时间倒序列出有限历史，更新检查点不会改变创建顺序。
func (s *Store) ListAdminBatches(ctx context.Context, limit int) ([]AdminBatchRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+adminBatchColumns+` FROM admin_batches ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list admin batches: %w", err)
	}
	defer rows.Close()
	result := []AdminBatchRecord{}
	for rows.Next() {
		record, err := scanAdminBatch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *record)
	}
	return result, rows.Err()
}

// ListActiveAdminBatches 以稳定 ID 游标遍历全部未结束批次，不复用界面历史上限。
// 调用方用末条记录的 ID 续页直至空页；中途完成的记录不会令后续页跳项。
// completed/interrupted 是终态，仍在观测样本的批次应保留 waiting_samples 状态。
func (s *Store) ListActiveAdminBatches(ctx context.Context, afterID string, limit int) ([]AdminBatchRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+adminBatchColumns+` FROM admin_batches
		WHERE status NOT IN ('completed', 'interrupted') AND id > ?
		ORDER BY id ASC LIMIT ?`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list active admin batches: %w", err)
	}
	defer rows.Close()
	result := []AdminBatchRecord{}
	for rows.Next() {
		record, err := scanAdminBatch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *record)
	}
	return result, rows.Err()
}

// UpdateAdminBatch 仅写状态、载荷与更新时间；批次身份和创建时间不可变。
func (s *Store) UpdateAdminBatch(ctx context.Context, record AdminBatchRecord) error {
	if strings.TrimSpace(record.ID) == "" || strings.TrimSpace(record.Status) == "" || !json.Valid(record.Payload) {
		return fmt.Errorf("invalid admin batch checkpoint")
	}
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = s.now()
	}
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE admin_batches SET status = ?, payload = ?, updated_at = ? WHERE id = ?`,
			record.Status, string(record.Payload), record.UpdatedAt.UTC().Format(adminBatchTimeLayout), record.ID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("update admin batch: %w", err)
	}
	return nil
}

func scanAdminBatch(row scanner) (*AdminBatchRecord, error) {
	var record AdminBatchRecord
	var payload, created, updated string
	err := row.Scan(&record.ID, &record.Actor, &record.IdempotencyKey, &record.RequestHash, &record.ClusterName,
		&record.Status, &payload, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan admin batch: %w", err)
	}
	if !json.Valid([]byte(payload)) {
		return nil, fmt.Errorf("invalid stored admin batch payload JSON")
	}
	record.Payload = json.RawMessage(payload)
	record.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return nil, fmt.Errorf("parse admin batch creation time: %w", err)
	}
	record.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return nil, fmt.Errorf("parse admin batch update time: %w", err)
	}
	return &record, nil
}
