package vizapi

// jobs_batch_status_snapshot_test.go 覆盖 jobs_are_monitoring 的快照快速路径：
//   - 与 query_job 同源 jobCache 的快照能直接回答页内作业（is_monitoring=true），
//     全程零 LookupJob 调度器探测；
//   - 快照未覆盖的作业回退逐作业探测（旧路径语义不变）；
//   - 快照命中同样推进 grant（VerifiedUntil 前移，与 AuthorizeJob live 分支一致）；
//   - 快照与 query_job 共享缓存：同组连续请求不再触发第二次调度器取数。

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

// snapshotRow 构造 query_user_jobs 形态的快照行（键名对齐 scheduler.Job.Raw）。
func snapshotRow(jobID, owner, group, submitTime string) map[string]any {
	return map[string]any{
		"jobId":            jobID,
		"jobStatus":        "RUNNING",
		"jobSubmitTime":    submitTime,
		"owner":            owner,
		"_cluster_tag":     "tag",
		"HepJob_RealGroup": group,
	}
}

// snapshotSubmitTime 返回一定早于当前的提交时间（RFC3339 UTC，与 QueueTime 同形态）。
func snapshotSubmitTime() string {
	return time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
}

// newSnapshotRouter 构造注入快照取数与逐作业探测双重桩的批量状态路由。
// snapshotRows 为 QueryUserJobs 返回行；lookupOwner 非 nil 时探测命中并返回该属主。
func newSnapshotRouter(t *testing.T, user *store.SessionUser, snapshotRows []map[string]any, lookupOwner *string) (*gin.Engine, *int32, *int32) {
	t.Helper()
	queryJobsCalls := new(int32)
	lookupCalls := new(int32)
	owner := ""
	if lookupOwner != nil {
		owner = *lookupOwner
	}
	router := newBatchStatusRouter(t, user, nil, func(h *jobHandler) {
		h.service.QueryUserJobs = func(_ context.Context, _ *jobs.ResolvedCluster, _ string, _ []string) ([]map[string]any, bool, error) {
			atomic.AddInt32(queryJobsCalls, 1)
			return snapshotRows, false, nil
		}
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			atomic.AddInt32(lookupCalls, 1)
			return &scheduler.Job{JobID: id, Owner: owner, QueueTime: "2020-01-01T00:00:00Z"}, nil
		}
	})
	return router, queryJobsCalls, lookupCalls
}

// TestJobsAreMonitoringSnapshotAnswersWithoutProbes：页内作业在快照中 →
// is_monitoring=true 且零 LookupJob 探测（快速路径直接命中）。
func TestJobsAreMonitoringSnapshotAnswersWithoutProbes(t *testing.T) {
	alice := "alice"
	router, queryJobsCalls, lookupCalls := newSnapshotRouter(t,
		&store.SessionUser{Username: "alice"},
		[]map[string]any{snapshotRow("1.0", "alice", "juno", snapshotSubmitTime())},
		&alice,
	)

	_, body := doPostJSON(t, router, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": "1.0"}},
	})
	status := batchStatusOf(t, body, "1.0")
	if status["is_monitoring"] != true {
		t.Fatalf("快照命中应 is_monitoring=true：%v", status)
	}
	if got := atomic.LoadInt32(lookupCalls); got != 0 {
		t.Fatalf("快照快速路径不应触发逐作业探测：LookupJob 调用 %d 次，want 0", got)
	}
	if got := atomic.LoadInt32(queryJobsCalls); got != 1 {
		t.Fatalf("快照取数应恰好一次：%d", got)
	}
}

// TestJobsAreMonitoringSnapshotMissFallsBack：不在快照中的作业回退逐作业探测，
// 旧路径语义（探测命中 → true）不变。
func TestJobsAreMonitoringSnapshotMissFallsBack(t *testing.T) {
	alice := "alice"
	router, _, lookupCalls := newSnapshotRouter(t,
		&store.SessionUser{Username: "alice"},
		[]map[string]any{snapshotRow("1.0", "alice", "juno", snapshotSubmitTime())},
		&alice,
	)

	_, body := doPostJSON(t, router, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": "1.0"}, map[string]any{"jobId": "9.9"}},
	})
	if status := batchStatusOf(t, body, "9.9"); status["is_monitoring"] != true {
		t.Fatalf("回退探测命中应 true：%v", status)
	}
	if got := atomic.LoadInt32(lookupCalls); got != 1 {
		t.Fatalf("仅快照外作业应探测：LookupJob 调用 %d 次，want 1", got)
	}
}

// TestJobsAreMonitoringSnapshotForeignOwner：快照中出现他人作业（仅 admin 视角可能）
// 且请求方非 admin → is_monitoring=false，无需探测。
func TestJobsAreMonitoringSnapshotForeignOwner(t *testing.T) {
	alice := "alice"
	router, _, lookupCalls := newSnapshotRouter(t,
		&store.SessionUser{Username: "alice"},
		[]map[string]any{snapshotRow("2.0", "bob", "juno", snapshotSubmitTime())},
		&alice,
	)

	_, body := doPostJSON(t, router, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": "2.0"}},
	})
	status := batchStatusOf(t, body, "2.0")
	if status["is_monitoring"] != false {
		t.Fatalf("非 admin 查他人作业应 false：%v", status)
	}
	if _, hasErr := status["_error"]; hasErr {
		t.Fatalf("属主不匹配不是故障：%v", status)
	}
	if got := atomic.LoadInt32(lookupCalls); got != 0 {
		t.Fatalf("属主不匹配应直接判定，不探测：%d", got)
	}
}

// TestJobsAreMonitoringSnapshotAdvancesGrant：快照命中推进 grant 的
// VerifiedUntil（与 AuthorizeJob live 分支同语义），SQLite 写频受去重窗口约束。
func TestJobsAreMonitoringSnapshotAdvancesGrant(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "snapshot.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	submitted := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	old := submitted.Add(30 * time.Minute)
	if err := st.SaveJobOwnershipGrant(context.Background(), store.JobOwnershipGrant{
		JobGrantKey:   store.JobGrantKey{ClusterName: "c", Tag: "tag", JobID: "1.0"},
		Owner:         "alice",
		SubmittedAt:   submitted,
		VerifiedUntil: old,
	}); err != nil {
		t.Fatalf("SaveJobOwnershipGrant: %v", err)
	}

	cfg := &config.Config{}
	cfg.Viz.AuthMode = "disabled"
	cfg.Viz.Normalize()
	h := newJobHandler(JobDeps{Config: cfg, Store: st})
	h.service.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{
			Name: name, Type: "condor", Tags: []string{"tag"},
			Meta: &model.ClusterMeta{Name: name, Type: "condor", Tags: []string{"tag"}},
		}, nil
	}
	h.service.QueryUserJobs = func(_ context.Context, _ *jobs.ResolvedCluster, _ string, _ []string) ([]map[string]any, bool, error) {
		return []map[string]any{snapshotRow("1.0", "alice", "juno", submitted.Format(time.RFC3339))}, false, nil
	}
	var lookupCalls int32
	h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, _ string) (*scheduler.Job, error) {
		atomic.AddInt32(&lookupCalls, 1)
		return nil, nil
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(authUserContextKey, &store.SessionUser{Username: "alice"})
		c.Next()
	})
	h.register(r.Group("/api/v2"))

	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": "1.0"}},
	})
	if status := batchStatusOf(t, body, "1.0"); status["is_monitoring"] != true {
		t.Fatalf("快照命中应 true：%v", status)
	}
	if atomic.LoadInt32(&lookupCalls) != 0 {
		t.Fatalf("快照路径不应探测：%d", lookupCalls)
	}
	grant, err := st.GetJobOwnershipGrant(context.Background(), store.JobGrantKey{ClusterName: "c", Tag: "tag", JobID: "1.0"})
	if err != nil || grant == nil {
		t.Fatalf("grant 读取失败：%v %v", grant, err)
	}
	if !grant.VerifiedUntil.After(old) {
		t.Fatalf("VerifiedUntil 应被快照命中推进：old=%v now=%v", old, grant.VerifiedUntil)
	}
}

// TestJobsAreMonitoringSnapshotSharesQueryJobCache：query_job 先行取数后，
// 同用户的批量请求直接命中 jobCache，不产生第二次调度器取数。
func TestJobsAreMonitoringSnapshotSharesQueryJobCache(t *testing.T) {
	queryJobsCalls := new(int32)
	router := newBatchStatusRouter(t, &store.SessionUser{Username: "alice"}, func(cfg *config.Config) {
		// 直构 config 不走 env 默认值，显式开启 jobCache（与生产 envDefault:20 同效）。
		cfg.Viz.JobQueryCacheTTL = 60
	}, func(h *jobHandler) {
		h.service.QueryUserJobs = func(_ context.Context, _ *jobs.ResolvedCluster, _ string, _ []string) ([]map[string]any, bool, error) {
			atomic.AddInt32(queryJobsCalls, 1)
			return []map[string]any{snapshotRow("1.0", "alice", "juno", snapshotSubmitTime())}, false, nil
		}
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, _ string) (*scheduler.Job, error) {
			return nil, nil
		}
	})

	code, body := doGet(t, router, "/api/v2/joblens/query_job?cluster_name=c&page=1&limit=20")
	if code != 200 || body["status"] != "200" {
		t.Fatalf("query_job 失败：code=%d body=%v", code, body)
	}
	_, body = doPostJSON(t, router, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": "1.0"}},
	})
	batchStatusOf(t, body, "1.0")
	if got := atomic.LoadInt32(queryJobsCalls); got != 1 {
		t.Fatalf("批量请求应命中 query_job 写入的缓存：QueryUserJobs 调用 %d 次，want 1", got)
	}
}
