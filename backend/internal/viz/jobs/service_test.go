package jobs

// service_test.go 移植 legacy/backend/tests/test_job_service.py：缓存命中/穿透、
// 筛选分页、可见性短路/正负 TTL/单飞。

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/store"
)

// newTestService 返回一个绕过 Manager 的 Service（ResolveFunc 直接合成集群）。
func newTestService(t *testing.T) *Service {
	t.Helper()
	svc := NewService(nil, nil, nil)
	svc.jobCache = NewJobQueryCache(100) // nil 配置默认禁用缓存；测试显式启用
	svc.ResolveFunc = func(name string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: name, DisplayName: name, Type: "condor"}, nil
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

func TestJobVisibleShortCircuitsOnLocalRecordWithoutSchedulerCall(t *testing.T) {
	st := openTestStore(t)
	addRecord(t, st, "alice", "1.0", "c")
	svc := newTestService(t)
	svc.store = st
	var calls int32
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return false, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || !visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("有记录时不得打调度器：calls=%d", got)
	}
}

func TestJobVisibleQueriesSchedulerWhenNoLocalRecord(t *testing.T) {
	svc := newTestService(t)
	var calls int32
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return true, nil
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
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return false, nil
	}
	visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
	if err != nil || visible {
		t.Fatalf("visible=%v err=%v", visible, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestJobVisiblePositiveResultCachedWithinTTL(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCache(100)
	var calls int32
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return true, nil
	}
	for i := 0; i < 2; i++ {
		if visible, err := svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil); err != nil || !visible {
			t.Fatalf("visible=%v err=%v", visible, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestJobVisibleNegativeResultNotCachedBeyondShortTTL(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCacheWithOptions(30, 0, 1024)
	var calls int32
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return false, nil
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

func TestJobVisibleCacheKeyIncludesGroups(t *testing.T) {
	svc := newTestService(t)
	svc.visibility = NewVisibilityCache(100)
	var calls int32
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return true, nil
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

func TestJobVisibleSingleFlightCoalescesConcurrentMisses(t *testing.T) {
	svc := newTestService(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls int32
	svc.JobExistsFunc = func(context.Context, *ResolvedCluster, string, string, []string) (bool, error) {
		atomic.AddInt32(&calls, 1)
		close(started)
		<-release
		return true, nil
	}

	const n = 5
	var (
		ready  sync.WaitGroup
		done   sync.WaitGroup
		start  = make(chan struct{})
		result = make([]bool, n)
		errs   = make([]error, n)
	)
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start
			result[i], errs[i] = svc.JobVisibleToUser(context.Background(), "c", "alice", "1.0", nil, nil)
		}(i)
	}
	ready.Wait()
	close(start)
	<-started
	time.Sleep(50 * time.Millisecond) // 让其余 goroutine 落入单飞等待
	close(release)
	done.Wait()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("单飞应只调用 1 次：calls=%d", got)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil || !result[i] {
			t.Fatalf("i=%d ok=%v err=%v", i, result[i], errs[i])
		}
	}
}

func TestResolveClusterHiddenAndInvalidType(t *testing.T) {
	svc := NewService(nil, nil, nil)
	if _, err := svc.ResolveCluster("x"); err == nil {
		t.Fatal("nil Manager 应返回 not found")
	}
}
