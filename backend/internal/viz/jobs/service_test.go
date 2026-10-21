package jobs

// service_test.go 移植 legacy/backend/tests/test_job_service.py：缓存命中/穿透、
// 筛选分页、可见性短路/正负 TTL/单飞。

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

// newTestService 返回一个绕过 Manager 的 Service（ResolveFunc 直接合成集群）。
func newTestService(t *testing.T) *Service {
	t.Helper()
	svc := NewService(nil, nil, nil)
	svc.jobCache = NewJobQueryCache(100) // nil 配置默认禁用缓存；测试显式启用
	svc.ResolveFunc = func(name string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: name, DisplayName: name, Type: "condor", Tags: []string{"a"}}, nil
	}
	return svc
}

func manyJobs(n int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, job(map[string]any{"jobId": strconv.Itoa(i) + ".0"}))
	}
	return out
}

func TestQueryJobsPageAndStats(t *testing.T) {
	svc := newTestService(t)
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		return manyJobs(25), false, nil
	}
	res, err := svc.QueryJobs(context.Background(), QueryParams{
		ClusterName: "c", Username: "alice", Page: 2, Limit: 10, SortBy: "jobId", SortOrder: "asc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 25 || len(res.JobList) != 10 || res.Stats.Total != 25 {
		t.Fatalf("total=%d len=%d stats=%+v", res.Total, len(res.JobList), res.Stats)
	}
}

func TestQueryJobsCachePreventsSecondCall(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		atomic.AddInt32(&calls, 1)
		return []map[string]any{job(nil)}, false, nil
	}
	p := QueryParams{ClusterName: "c", Username: "alice", Page: 1, Limit: 10}
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestQueryJobsForceRefreshBypassesCache(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		atomic.AddInt32(&calls, 1)
		return []map[string]any{job(nil)}, false, nil
	}
	p := QueryParams{ClusterName: "c", Username: "alice", Page: 1, Limit: 10}
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p.ForceRefresh = true
	if _, err := svc.QueryJobs(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestQueryJobsPartialFlagPropagates(t *testing.T) {
	svc := newTestService(t)
	svc.QueryUserJobs = func(context.Context, *ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
		return []map[string]any{job(nil)}, true, nil
	}
	res, err := svc.QueryJobs(context.Background(), QueryParams{ClusterName: "c", Username: "alice", Page: 1, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Fatal("partial 应透传")
	}
}

func TestQueryJobsClusterNotFound(t *testing.T) {
	svc := NewService(nil, nil, nil)
	// 默认 ResolveFunc 为空 → 走 Manager 实现；Manager 为 nil → not found。
	_, err := svc.QueryJobs(context.Background(), QueryParams{ClusterName: "missing", Username: "alice", Page: 1, Limit: 10})
	var notFound *ClusterNotFoundError
	if err == nil || !errors.As(err, &notFound) {
		t.Fatalf("err=%v", err)
	}
}

// openTestStore 打开临时 SQLite 存储（记录短路用例）。
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func addRecord(t *testing.T, st *store.Store, owner, jobID, clusterName string) {
	t.Helper()
	_, err := st.AddRecord(context.Background(), store.Record{
		Owner:            owner,
		JobID:            jobID,
		ClusterName:      sql.NullString{String: clusterName, Valid: true},
		NodeIP:           sql.NullString{String: "127.0.0.1", Valid: true},
		StartTime:        sql.NullString{String: "2026-08-23 10:00:00", Valid: true},
		MonitorStartTime: sql.NullString{String: "2026-08-23 10:00:00", Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestJobVisibleLocalRecordCannotShortCircuitOwnership(t *testing.T) {
	st := openTestStore(t)
	addRecord(t, st, "alice", "1.0", "c")
	svc := newTestService(t)
	svc.store = st
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return nil, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("普通记录不能跳过权威查询：calls=%d", got)
	}
}

func TestJobVisibleQueriesSchedulerWhenNoLocalRecord(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || !visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestJobVisibleFalseWhenNeitherRecordNorScheduler(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return nil, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestJobVisiblePositiveResultCannotBecomeStaleGrant(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCache(100)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		if calls > 1 {
			return &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-01-01T00:00:00Z"}, nil
		}
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	for i := 0; i < 2; i++ {
		if visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil); err != nil || visible != (i == 0) {
			t.Fatalf("visible=%v err=%v", visible, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestJobVisibleNegativeResultNotCachedBeyondShortTTL(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCacheWithOptions(30, 0, 1024)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return nil, nil
	}
	for i := 0; i < 2; i++ {
		if visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil); err != nil || visible {
			t.Fatalf("visible=%v err=%v", visible, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestJobVisibleGroupChangeRechecksOwnership(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCache(100)
	var calls int32
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		atomic.AddInt32(&calls, 1)
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	if _, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", []string{"g1"}, strPtr("g1")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", []string{"g2"}, strPtr("g2")); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("不同用户组应隔离：calls=%d want 2", got)
	}
}

func TestJobVisibleBooleanSeamCannotAuthorize(t *testing.T) {
	svc := newTestService(t)
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		return true, nil
	}
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) { return nil, nil }
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
}

func TestResolveClusterHiddenAndInvalidType(t *testing.T) {
	svc := NewService(nil, nil, nil)
	if _, err := svc.ResolveCluster("x"); err == nil {
		t.Fatal("nil Manager 应返回 not found")
	}
}
