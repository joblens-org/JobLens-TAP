package store

// joblens_dashboards 表操作，语义对照 legacy Python backend/db/monitor_db.py。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Dashboard 对应 joblens_dashboards 一行。
type Dashboard struct {
	ID        int64
	UID       string
	Title     string
	Config    string
	Owner     string
	IsPublic  bool
	Version   int64
	CreatedAt sql.NullString
	UpdatedAt sql.NullString
}

const dashboardColumns = `id, uid, title, config, owner, is_public, version,
	created_at, updated_at`

func scanDashboard(row scanner) (*Dashboard, error) {
	var d Dashboard
	err := row.Scan(&d.ID, &d.UID, &d.Title, &d.Config, &d.Owner, &d.IsPublic,
		&d.Version, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan dashboard: %w", err)
	}
	return &d, nil
}

// UpsertDashboard 对照 Python upsert_dashboard：存在则更新并 version+1
// （updated_at 由 SQL datetime('now','localtime') 生成），否则插入。
func (s *Store) UpsertDashboard(ctx context.Context, uid, title, config, owner string) (*Dashboard, error) {
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT 1 FROM joblens_dashboards WHERE uid = ?`, uid).Scan(&exists); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			_, err := conn.ExecContext(ctx, `
				INSERT INTO joblens_dashboards (uid, title, config, owner)
				VALUES (?, ?, ?, ?)`, uid, title, config, owner)
			return err
		}
		_, err := conn.ExecContext(ctx, `
			UPDATE joblens_dashboards
			SET title = ?, config = ?, owner = ?,
				version = version + 1,
				updated_at = datetime('now', 'localtime')
			WHERE uid = ?`, title, config, owner, uid)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("upsert dashboard: %w", err)
	}
	return s.GetDashboard(ctx, uid)
}

// GetDashboard 对照 Python get_dashboard。
func (s *Store) GetDashboard(ctx context.Context, uid string) (*Dashboard, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+dashboardColumns+` FROM joblens_dashboards WHERE uid = ?`, uid)
	return scanDashboard(row)
}

// DeleteDashboard 对照 Python delete_dashboard：返回是否实际删除。
func (s *Store) DeleteDashboard(ctx context.Context, uid string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM joblens_dashboards WHERE uid = ?`, uid)
	if err != nil {
		return false, fmt.Errorf("delete dashboard: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected: %w", err)
	}
	return n > 0, nil
}

// ListDashboards 对照 Python list_dashboards：owner 非 nil 时按属主过滤，
// 按 updated_at 倒序。
func (s *Store) ListDashboards(ctx context.Context, owner *string) ([]Dashboard, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if owner != nil {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+dashboardColumns+` FROM joblens_dashboards
			WHERE owner = ? ORDER BY updated_at DESC`, *owner)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+dashboardColumns+` FROM joblens_dashboards
			ORDER BY updated_at DESC`)
	}
	if err != nil {
		return nil, fmt.Errorf("list dashboards: %w", err)
	}
	defer rows.Close()
	var out []Dashboard
	for rows.Next() {
		d, err := scanDashboard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}
