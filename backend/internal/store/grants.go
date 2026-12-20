package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type JobGrantKey struct {
	ClusterName string
	Tag         string
	JobID       string
}

// JobOwnershipGrant 只能来自权威查询；提交时间区分同 ID 的不同实例。
type JobOwnershipGrant struct {
	JobGrantKey
	Owner         string
	SubmittedAt   time.Time
	VerifiedUntil time.Time
}

var ErrStaleJobObservation = errors.New("stale job ownership observation")

func (s *Store) SaveJobOwnershipGrant(ctx context.Context, grant JobOwnershipGrant) error {
	if grant.ClusterName == "" || grant.JobID == "" || grant.Owner == "" || grant.SubmittedAt.IsZero() || grant.VerifiedUntil.Before(grant.SubmittedAt) {
		return fmt.Errorf("invalid job ownership grant")
	}
	// 补齐小数秒后比较观测版本，兼容已有 RFC3339Nano 的可变精度。
	result, err := s.db.ExecContext(ctx, `INSERT INTO job_ownership_grants
 (cluster_name,tag,job_id,owner,submitted_at,verified_until) VALUES (?,?,?,?,?,?)
 ON CONFLICT(cluster_name,tag,job_id) DO UPDATE SET owner=excluded.owner,
	 submitted_at=excluded.submitted_at,verified_until=excluded.verified_until
 WHERE substr(replace(replace(excluded.verified_until,'.',''),'Z','') || '000000000',1,28)
 >= substr(replace(replace(job_ownership_grants.verified_until,'.',''),'Z','') || '000000000',1,28)
 AND substr(replace(replace(excluded.submitted_at,'.',''),'Z','') || '000000000',1,28)
 >= substr(replace(replace(job_ownership_grants.submitted_at,'.',''),'Z','') || '000000000',1,28)
 AND (excluded.verified_until != job_ownership_grants.verified_until
 OR excluded.submitted_at != job_ownership_grants.submitted_at
 OR excluded.owner = job_ownership_grants.owner)`,
		grant.ClusterName, grant.Tag, grant.JobID, grant.Owner, grant.SubmittedAt.UTC().Format(time.RFC3339Nano), grant.VerifiedUntil.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("save job ownership grant: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("ownership observation result: %w", err)
	}
	if changed == 0 {
		return ErrStaleJobObservation
	}
	return nil
}

func (s *Store) GetJobOwnershipGrant(ctx context.Context, key JobGrantKey) (*JobOwnershipGrant, error) {
	grant := JobOwnershipGrant{JobGrantKey: key}
	var submitted, verified string
	err := s.db.QueryRowContext(ctx, `SELECT owner,submitted_at,verified_until FROM job_ownership_grants WHERE cluster_name=? AND tag=? AND job_id=?`, key.ClusterName, key.Tag, key.JobID).Scan(&grant.Owner, &submitted, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get job ownership grant: %w", err)
	}
	grant.SubmittedAt, err = time.Parse(time.RFC3339Nano, submitted)
	if err != nil {
		return nil, fmt.Errorf("parse grant submission: %w", err)
	}
	grant.VerifiedUntil, err = time.Parse(time.RFC3339Nano, verified)
	if err != nil {
		return nil, fmt.Errorf("parse grant verification: %w", err)
	}
	return &grant, nil
}
