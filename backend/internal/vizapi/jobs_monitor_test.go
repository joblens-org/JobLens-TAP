package vizapi

// jobs_monitor_test.go 移植 legacy/backend/tests/test_job_monitor_data_auth.py 的
// 端点断言，并补充 start_time/jobId 必填与 admin 代查（有效用户组）行为。

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
)

// fakeMonitor 记录调用并返回固定结果。
type fakeMonitor struct {
	result monitor.Result
	calls  int
	last   monitor.Params
}

func (f *fakeMonitor) GetMonitorData(_ context.Context, _ *jobs.ResolvedCluster, p monitor.Params) monitor.Result {
	f.calls++
	f.last = p
	return f.result
}

// newMonitorRouter 构造带指定会话用户的 job_monitor_data 测试路由。
func newMonitorRouter(t *testing.T, user *store.SessionUser, configure func(*jobHandler)) *gin.Engine {
	t.Helper()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "disabled"
	cfg.Viz.Normalize()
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
		owner := auth.FallbackUser("disabled").Username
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

func doPostJSON(t *testing.T, r *gin.Engine, path string, payload map[string]any) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var decoded map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, w.Body.String())
	}
	return w.Code, decoded
}

func jobMonitorPayload() map[string]any {
	return map[string]any{
		"jobId":        "123.0",
		"cluster_name": "c",
		"start_time":   "2026-08-24T10:00:00+08:00",
		"end_time":     "2026-08-24T11:00:00+08:00",
	}
}

// TestJobMonitorDataNonAdminCannotQueryOtherUser 对齐
// test_non_admin_cannot_query_other_user_monitor_data：非 admin 的 target_username /
// user_groups 被忽略，可见性以本人 + 会话组判定，未通过则 403 且不触发监控查询。
func TestJobMonitorDataNonAdminCannotQueryOtherUser(t *testing.T) {
	fake := &fakeMonitor{result: monitor.Result{Status: "200", Msg: "should-not-be-called"}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			return &scheduler.Job{JobID: id, Owner: "bob", QueueTime: "2020-01-01T00:00:00Z"}, nil
		}
		h.monitor = fake
	})

	payload := jobMonitorPayload()
	payload["target_username"] = "bob"
	payload["user_groups"] = []any{"bob-group"}
	code, body := doPostJSON(t, r, "/api/v2/joblens/job_monitor_data", payload)

	if code != http.StatusOK {
		t.Fatalf("code=%d", code)
	}
	if body["status"] != "403" {
		t.Fatalf("status=%v body=%v", body["status"], body)
	}
	if fake.calls != 0 {
		t.Fatalf("403 不应触发监控查询：calls=%d", fake.calls)
	}
}

// TestJobMonitorDataOwnerCanQuery 对齐 test_owner_can_query_own_monitor_data：
// 可见 → 业务结果透传（data 原样）。
func TestJobMonitorDataOwnerCanQuery(t *testing.T) {
	monitorData := map[string]any{
		"job_cpu": map[string]any{"timestamp": []any{"2026-08-24T10:00:00+08:00"}, "value": []any{1}},
	}
	fake := &fakeMonitor{result: monitor.Result{Status: "200", Msg: "Get job monitor data success", Data: monitorData}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.jobVisible = func(context.Context, string, string, string, []string, *string) (bool, error) {
			return true, nil
		}
		h.monitor = fake
	})

	code, body := doPostJSON(t, r, "/api/v2/joblens/job_monitor_data", jobMonitorPayload())
	if code != http.StatusOK || body["status"] != "200" {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data, ok := body["data"].(map[string]any)
	if !ok || data["job_cpu"] == nil {
		t.Fatalf("data=%#v", body["data"])
	}
	if fake.calls != 1 {
		t.Fatalf("calls=%d", fake.calls)
	}
	if fake.last.JobID != "123.0" || fake.last.ClusterName != "c" {
		t.Fatalf("params=%+v", fake.last)
	}
}

// TestJobMonitorDataAdminTargetUsesExplicitGroups：admin + target_username 时代查归属
// 覆盖为 bob，并采用显式 user_groups（对齐 _effective_user_groups 分支 1）。
func TestJobMonitorDataAdminTargetUsesExplicitGroups(t *testing.T) {
	fake := &fakeMonitor{result: monitor.Result{Status: "200", Data: map[string]any{"job_cpu": map[string]any{"timestamp": []any{"t"}, "value": []any{1}}}}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "root", IsAdmin: true}, func(h *jobHandler) {
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			return &scheduler.Job{JobID: id, Owner: "bob", QueueTime: "2020-01-01T00:00:00Z"}, nil
		}
		h.monitor = fake
	})

	payload := jobMonitorPayload()
	payload["target_username"] = "bob"
	payload["user_groups"] = []any{"g1"}
	_, body := doPostJSON(t, r, "/api/v2/joblens/job_monitor_data", payload)
	if body["status"] != "200" {
		t.Fatalf("body=%v", body)
	}
	if len(fake.last.Groups) != 1 || fake.last.Groups[0] != "g1" {
		t.Fatalf("groups=%v", fake.last.Groups)
	}
}

// TestJobMonitorDataValidation：start_time 必填 → 400；jobId 缺失 → 500。
func TestJobMonitorDataValidation(t *testing.T) {
	fake := &fakeMonitor{result: monitor.Result{Status: "200"}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.jobVisible = func(context.Context, string, string, string, []string, *string) (bool, error) {
			return true, nil
		}
		h.monitor = fake
	})

	payload := jobMonitorPayload()
	delete(payload, "start_time")
	_, body := doPostJSON(t, r, "/api/v2/joblens/job_monitor_data", payload)
	if body["status"] != "400" || body["msg"] != "start_time is required" {
		t.Fatalf("body=%v", body)
	}

	missingJob := jobMonitorPayload()
	delete(missingJob, "jobId")
	_, body = doPostJSON(t, r, "/api/v2/joblens/job_monitor_data", missingJob)
	if body["status"] != "500" {
		t.Fatalf("jobId 缺失应 500：%v", body)
	}
}
