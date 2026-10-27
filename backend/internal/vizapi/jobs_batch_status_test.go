package vizapi

// jobs_batch_status_test.go 覆盖 joblist 页批量状态端点：
//   - POST /joblens/jobs_are_monitoring（旧 {status,msg,data}，HTTP 恒 200）
//
// 语义与单作业 job_is_monitoring 的差异：不查 ES（本页只需要「作业当前是否可监视」），
// is_monitoring 取调度器授权结果——调度器命中=true，仅历史授权/不可见=false，
// 调度器故障/证据异常=false + _error=true（前端失败态，不渲染成可监视）。

import (
	"context"
	"errors"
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
	"github.com/joblens/tap/internal/viz/monitor"
)

// newBatchStatusRouter 构造带指定会话用户的 jobs_are_monitoring 测试路由。
// 与 newMonitorRouter 的差别：允许 tweak 调整 Viz 配置（如缓存 TTL），并可选挂载 store。
func newBatchStatusRouter(t *testing.T, user *store.SessionUser, tweak func(*config.Config), configure func(*jobHandler)) *gin.Engine {
	t.Helper()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "disabled"
	cfg.Viz.Normalize()
	if tweak != nil {
		tweak(cfg)
	}
	h := newJobHandler(JobDeps{Config: cfg})
	h.service.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{
			Name: name,
			Type: "condor",
			Tags: []string{"tag"},
			Meta: &model.ClusterMeta{Name: name, Type: "condor", Tags: []string{"tag"}},
		}, nil
	}
	h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
		owner := ""
		if user != nil {
			owner = user.Username
		}
		return &scheduler.Job{JobID: id, Owner: owner, QueueTime: "2020-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": owner}}, nil
	}
	if configure != nil {
		configure(h)
	}
	r := gin.New()
	if user != nil {
		r.Use(func(c *gin.Context) {
			c.Set(authUserContextKey, user)
			c.Next()
		})
	}
	h.register(r.Group("/api/v2"))
	return r
}

// batchStatusPayload 构造单作业批量请求体。
func batchStatusPayload(jobID string) map[string]any {
	return map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": jobID}},
	}
}

// batchStatusOf 从响应中提取指定 jobId 的状态对象。
func batchStatusOf(t *testing.T, body map[string]any, jobID string) map[string]any {
	t.Helper()
	if body["status"] != "200" || body["msg"] != "get jobs monitor" {
		t.Fatalf("body=%v", body)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 缺失：%v", body)
	}
	statuses, ok := data["statuses"].(map[string]any)
	if !ok {
		t.Fatalf("statuses 缺失：%v", body["data"])
	}
	status, ok := statuses[jobID].(map[string]any)
	if !ok {
		t.Fatalf("jobId %s 状态缺失：%v", jobID, statuses)
	}
	return status
}

// TestJobsAreMonitoringLiveSkipsES：调度器命中 → is_monitoring=true，
// 且全程不触发 ES 检查（checker.calls == 0）。
func TestJobsAreMonitoringLiveSkipsES(t *testing.T) {
	checker := &fakeChecker{result: monitor.CheckResult{Code: 0, Data: &monitor.CheckData{Exists: true}}}
	r := newBatchStatusRouter(t, &store.SessionUser{Username: "alice"}, nil, func(h *jobHandler) {
		h.checker = checker
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", batchStatusPayload("123.0"))
	status := batchStatusOf(t, body, "123.0")
	if status["is_monitoring"] != true {
		t.Fatalf("调度器命中的作业应 is_monitoring=true：%v", status)
	}
	if _, hasErr := status["_error"]; hasErr {
		t.Fatalf("成功路径不应携带 _error：%v", status)
	}
	if checker.calls != 0 {
		t.Fatalf("批量端点不应查询 ES：checker.calls=%d", checker.calls)
	}
}

// TestJobsAreMonitoringNotVisible：调度器确认不存在且无存量授权 → is_monitoring=false。
func TestJobsAreMonitoringNotVisible(t *testing.T) {
	r := newBatchStatusRouter(t, &store.SessionUser{Username: "alice"}, nil, func(h *jobHandler) {
		h.service.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
			return nil, nil
		}
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", batchStatusPayload("404.0"))
	status := batchStatusOf(t, body, "404.0")
	if status["is_monitoring"] != false {
		t.Fatalf("不可见作业应 is_monitoring=false：%v", status)
	}
	if _, hasErr := status["_error"]; hasErr {
		t.Fatalf("不可见不是故障，不应携带 _error：%v", status)
	}
}

// TestJobsAreMonitoringSchedulerError：调度器查询失败 → false + _error=true，
// 前端据此展示失败态而非「可监视」。
func TestJobsAreMonitoringSchedulerError(t *testing.T) {
	r := newBatchStatusRouter(t, &store.SessionUser{Username: "alice"}, nil, func(h *jobHandler) {
		h.service.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
			return nil, errors.New("condor_q timeout")
		}
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", batchStatusPayload("123.0"))
	status := batchStatusOf(t, body, "123.0")
	if status["is_monitoring"] != false || status["_error"] != true {
		t.Fatalf("调度器故障应 false + _error：%v", status)
	}
}

// TestJobsAreMonitoringHistoricalGrant：作业已从调度器消失但存量 grant 放行
// （历史授权）→ is_monitoring=false（与调度器命中区分，按钮回蓝色）。
func TestJobsAreMonitoringHistoricalGrant(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "batch.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	grant := store.JobOwnershipGrant{
		JobGrantKey:   store.JobGrantKey{ClusterName: "c", Tag: "tag", JobID: "123.0"},
		Owner:         "alice",
		SubmittedAt:   time.Now().Add(-time.Hour).UTC(),
		VerifiedUntil: time.Now().Add(-time.Minute).UTC(),
	}
	if err := st.SaveJobOwnershipGrant(context.Background(), grant); err != nil {
		t.Fatalf("SaveJobOwnershipGrant: %v", err)
	}

	cfg := &config.Config{}
	cfg.Viz.AuthMode = "disabled"
	cfg.Viz.Normalize()
	h := newJobHandler(JobDeps{Config: cfg, Store: st})
	h.service.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{
			Name: name,
			Type: "condor",
			Tags: []string{"tag"},
			Meta: &model.ClusterMeta{Name: name, Type: "condor", Tags: []string{"tag"}},
		}, nil
	}
	h.service.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
		return nil, nil
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(authUserContextKey, &store.SessionUser{Username: "alice"})
		c.Next()
	})
	h.register(r.Group("/api/v2"))

	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", batchStatusPayload("123.0"))
	status := batchStatusOf(t, body, "123.0")
	if status["is_monitoring"] != false {
		t.Fatalf("仅历史授权应 is_monitoring=false：%v", status)
	}
	if _, hasErr := status["_error"]; hasErr {
		t.Fatalf("历史授权不是故障：%v", status)
	}
}

// TestJobsAreMonitoringCacheReuseAcrossRequests：开启缓存后，30s 内的第二轮
// 批量查询不再触发调度器探测（joblist 每 30s 静默刷新的直接收益）。
func TestJobsAreMonitoringCacheReuseAcrossRequests(t *testing.T) {
	var calls int32
	r := newBatchStatusRouter(t, &store.SessionUser{Username: "alice"}, func(cfg *config.Config) {
		cfg.Viz.VisibilityCacheTTL = 30
	}, func(h *jobHandler) {
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			atomic.AddInt32(&calls, 1)
			return &scheduler.Job{JobID: id, Owner: "alice", QueueTime: "2020-01-01T00:00:00Z"}, nil
		}
	})

	request := map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"jobId": "1.0"}, map[string]any{"jobId": "2.0"}},
	}
	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", request)
	statuses := body["data"].(map[string]any)["statuses"].(map[string]any)
	if len(statuses) != 2 {
		t.Fatalf("statuses=%v", statuses)
	}
	_, body = doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", request)
	statuses = body["data"].(map[string]any)["statuses"].(map[string]any)
	if len(statuses) != 2 {
		t.Fatalf("statuses=%v", statuses)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("第二轮应全部命中缓存：调度器调用 %d 次，want 2（首轮 2 次后不再增加）", got)
	}
}

// TestJobsAreMonitoringValidation：cluster_name / jobs / jobs[].jobId 校验与数量上限。
func TestJobsAreMonitoringValidation(t *testing.T) {
	r := newBatchStatusRouter(t, &store.SessionUser{Username: "alice"}, nil, nil)

	_, body := doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"jobs": []any{map[string]any{"jobId": "1.0"}},
	})
	if body["status"] != "500" || body["msg"] != "Err:'cluster_name'" {
		t.Fatalf("cluster_name 缺失：%v", body)
	}

	_, body = doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", map[string]any{"cluster_name": "c"})
	if body["status"] != "500" || body["msg"] != "Err:'jobs'" {
		t.Fatalf("jobs 缺失：%v", body)
	}

	_, body = doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         []any{map[string]any{"cluster_name": "c"}},
	})
	if body["status"] != "500" || body["msg"] != "Err:'jobs[].jobId'" {
		t.Fatalf("jobId 缺失：%v", body)
	}

	oversized := make([]any, batchJobStatusLimit+1)
	for i := range oversized {
		oversized[i] = map[string]any{"jobId": "1.0"}
	}
	_, body = doPostJSON(t, r, "/api/v2/joblens/jobs_are_monitoring", map[string]any{
		"cluster_name": "c",
		"jobs":         oversized,
	})
	if body["status"] != "500" {
		t.Fatalf("超限应 500：%v", body["msg"])
	}
}
