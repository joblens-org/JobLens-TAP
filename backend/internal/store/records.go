package store

// job_monitor_records 表操作，语义对照 legacy Python backend/db/monitor_db.py。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Record 对应 job_monitor_records 一行；可空列用 sql.NullString 表达。
type Record struct {
	ID               int64
	Owner            string
	JobID            string
	ClusterName      sql.NullString
	NodeIP           sql.NullString
	StartTime        sql.NullString
	MonitorStartTime sql.NullString
	UserGroups       sql.NullString
	CreatedAt        sql.NullString
	Note             string
	Archived         bool
}

// created_at 显式 CAST 为 TEXT：该列声明为 TIMESTAMP，驱动会解析成 time.Time，
// 经 database/sql 赋给 string 时按 RFC3339 字符串化，与 Python dict(row) 的库内原文不一致。
const recordColumns = `id, owner, jobId, cluster_name, nodeIp, startTime,
	monitorStartTime, user_groups, CAST(created_at AS TEXT) AS created_at, note, archived`

func scanRecord(row scanner) (*Record, error) {
	var r Record
	err := row.Scan(&r.ID, &r.Owner, &r.JobID, &r.ClusterName, &r.NodeIP,
		&r.StartTime, &r.MonitorStartTime, &r.UserGroups, &r.CreatedAt, &r.Note, &r.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan record: %w", err)
	}
	return &r, nil
}

// AddRecord 新增监控记录：直接 INSERT，不做库层去重；幂等按
// owner+jobId+cluster_name+user_groups 由调用方（records.Service）判定。
// 与 Python add_record 的差异：Python 校验 nodeIp/startTime/monitorStartTime
// 必填，Go 端交由上层校验（DB 约束仅 owner/jobId 非空）。
func (s *Store) AddRecord(ctx context.Context, rec Record) (int64, error) {
	var id int64
	err := s.immTx(ctx, func(conn *sql.Conn) error {
		// user_groups 默认空串，对照 Python record.get('user_groups', '')
		userGroups := rec.UserGroups
		if !userGroups.Valid {
			userGroups = sql.NullString{String: "", Valid: true}
		}
		res, err := conn.ExecContext(ctx, `
			INSERT INTO job_monitor_records (
				owner, jobId, cluster_name, nodeIp, startTime, monitorStartTime, user_groups
			) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			rec.Owner, rec.JobID, rec.ClusterName, rec.NodeIP,
			rec.StartTime, rec.MonitorStartTime, userGroups)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("add record: %w", err)
	}
	return id, nil
}

// RecordQuery 对照 Python get_record_by_job_id 的可选过滤参数（零值 = 不过滤）。
type RecordQuery struct {
	Owner       string
	ClusterName *string
	UserGroups  *string
}

// GetRecordByJobID 对照 Python get_record_by_job_id：按 jobId 查询，可选过滤。
func (s *Store) GetRecordByJobID(ctx context.Context, jobID string, q RecordQuery) (*Record, error) {
	where := "jobId = ?"
	args := []any{jobID}
	if q.Owner != "" {
		where += " AND owner = ?"
		args = append(args, q.Owner)
	}
	if q.ClusterName != nil {
		where += " AND cluster_name = ?"
		args = append(args, *q.ClusterName)
	}
	if q.UserGroups != nil {
		where += " AND user_groups = ?"
		args = append(args, *q.UserGroups)
	}
	row := s.db.QueryRowContext(ctx,
		"SELECT "+recordColumns+" FROM job_monitor_records WHERE "+where, args...)
	return scanRecord(row)
}

// GetUserRecords 对照 Python get_user_records：按 monitorStartTime 倒序。
// Python 的 limit 参数未参与 SQL（fetchall 全量），此处保持一致。
func (s *Store) GetUserRecords(ctx context.Context, owner string) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+recordColumns+` FROM job_monitor_records
		WHERE owner = ? ORDER BY monitorStartTime DESC`, owner)
	if err != nil {
		return nil, fmt.Errorf("query user records: %w", err)
	}
	defer rows.Close()
	var recs []Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		recs = append(recs, *r)
	}
	return recs, rows.Err()
}

// GetRecordByID 对照 Python get_record_by_id。
func (s *Store) GetRecordByID(ctx context.Context, recordID int64) (*Record, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+recordColumns+` FROM job_monitor_records WHERE id = ?`, recordID)
	return scanRecord(row)
}

// UpdateRecordNote 仅允许属主修改备注；返回是否命中记录。
func (s *Store) UpdateRecordNote(ctx context.Context, id int64, owner, note string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE job_monitor_records SET note = ? WHERE id = ? AND owner = ?`, note, id, owner)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// UpdateRecordArchive 仅允许属主修改归档状态；返回是否命中记录。
func (s *Store) UpdateRecordArchive(ctx context.Context, id int64, owner string, archived bool) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE job_monitor_records SET archived = ? WHERE id = ? AND owner = ?`, archived, id, owner)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// GetAllRecords 对照 Python get_all_records：按 monitorStartTime 倒序，限量。
func (s *Store) GetAllRecords(ctx context.Context, limit int) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+recordColumns+` FROM job_monitor_records
		ORDER BY monitorStartTime DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("query all records: %w", err)
	}
	defer rows.Close()
	var recs []Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		recs = append(recs, *r)
	}
	return recs, rows.Err()
}
