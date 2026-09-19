package vizapi

// jobs_opt_test.go 覆盖 Phase 3 Task 5 的两条端点：
//   - POST /joblens/job_is_monitoring（旧 {status,msg,data}，恒 200）
//   - POST /joblens/job_opt（公开路由，旧 {status,msg,data}，恒 200）
// 移植基线：legacy/backend/api/joblens.py L249-277 / L528-576。

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
)

// fakeChecker 记录 CheckJob 调用并返回固定结果。
type fakeChecker struct {
	result monitor.CheckResult
	calls  int
	last   monitor.CheckParams
}

func (f *fakeChecker) CheckJob(_ context.Context, _ *jobs.ResolvedCluster, p monitor.CheckParams) monitor.CheckResult {
	f.calls++
	f.last = p
	return f.result
}

// fakeCollectorSvc 记录 TriggerCollect 调用并返回固定结果。
type fakeCollectorSvc struct {
	result monitor.CollectResult
	calls  int
	last   monitor.CollectParams
}

func (f *fakeCollectorSvc) TriggerCollect(_ context.Context, _ *jobs.ResolvedCluster, p monitor.CollectParams) monitor.CollectResult {
	f.calls++
	f.last = p
	return f.result
}

// TestJobIsMonitoringResponseShape 断言成功响应形态与字段名（time_diff=duration_sec）。
func TestJobIsMonitoringResponseShape(t *testing.T) {
	checker := &fakeChecker{result: monitor.CheckResult{
		Code: 0,
		Data: &monitor.CheckData{Exists: true, NewIOReady: true, Count: 3, JobID: "123.0",
			Time: &monitor.CheckTime{DurationSec: 42}},
	}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.checker = checker
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/job_is_monitoring", map[string]any{
		"jobId":        "123.0",
		"cluster_name": "c",
		"user_groups":  []any{"g1"},
	})
	if body["status"] != "200" || body["msg"] != "get job monitor" {
		t.Fatalf("body=%v", body)
	}
	data, ok := body["data"].(map[string]any)
	if !ok || data["is_monitoring"] != true || data["time_diff"] != float64(42) {
		t.Fatalf("data=%#v", body["data"])
	}
	if checker.calls != 1 || checker.last.JobID != "123.0" || len(checker.last.Groups) != 0 || checker.last.From == "" || checker.last.To == "" {
		t.Fatalf("checker calls=%d params=%+v", checker.calls, checker.last)
	}
}

// TestJobIsMonitoringNonZeroCode：code!=0 → is_monitoring=false / time_diff=null。
func TestJobIsMonitoringNonZeroCode(t *testing.T) {
	checker := &fakeChecker{result: monitor.CheckResult{Code: 502, Message: "collector presence query failed"}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.checker = checker
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/job_is_monitoring", map[string]any{
		"jobId":        "123.0",
		"cluster_name": "c",
	})
	data := body["data"].(map[string]any)
	if body["status"] != "200" || data["is_monitoring"] != false || data["time_diff"] != nil {
		t.Fatalf("body=%v", body)
	}
}

// TestJobIsMonitoringValidation：jobId 缺失 → 500 'jobId'；集群解析失败 → 500 前缀。
func TestJobIsMonitoringValidation(t *testing.T) {
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, nil)

	_, body := doPostJSON(t, r, "/api/v2/joblens/job_is_monitoring", map[string]any{"cluster_name": "c"})
	if body["status"] != "500" || body["msg"] != "Failed to check job is monitoring: 'jobId'" {
		t.Fatalf("body=%v", body)
	}

	r = newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.service.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return nil, errors.New("Cluster 'x' not found in API")
		}
	})
	_, body = doPostJSON(t, r, "/api/v2/joblens/job_is_monitoring", map[string]any{"jobId": "1", "cluster_name": "x"})
	if body["status"] != "500" || body["msg"] != "Failed to check job is monitoring: Cluster 'x' not found in API" {
		t.Fatalf("body=%v", body)
	}
}

// TestJobOptCollectResult：job_opt 公开路由，透传 collect 组合的 {status,msg,data}。
func TestJobOptCollectResult(t *testing.T) {
	collector := &fakeCollectorSvc{result: monitor.CollectResult{
		Status: "200",
		Msg:    "collection triggered (1/1)",
		Data:   map[string]any{"status": "success"},
	}}
	r := newMonitorRouter(t, nil, func(h *jobHandler) {
		h.collector = collector
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/job_opt", map[string]any{
		"cluster_name": "c",
		"jobId":        12345.0,
		"user_groups":  []any{"g1"},
	})
	if body["status"] != "200" || body["msg"] != "collection triggered (1/1)" {
		t.Fatalf("body=%v", body)
	}
	if collector.calls != 1 || collector.last.ClusterName != "c" || collector.last.JobID != "12345" {
		t.Fatalf("collector calls=%d params=%+v", collector.calls, collector.last)
	}
	if collector.last.RawJobID != json.Number("12345") {
		t.Fatalf("RawJobID=%#v，期望保留 JSON 原始数值 12345", collector.last.RawJobID)
	}
}

// TestJobOptAlreadyMonitoring：短路响应透传 already_monitoring 数据。
func TestJobOptAlreadyMonitoring(t *testing.T) {
	collector := &fakeCollectorSvc{result: monitor.CollectResult{
		Status: "200",
		Msg:    "already monitoring, collection not re-triggered",
		Data:   map[string]any{"already_monitoring": true, "job_id": "1.0", "time_diff": 42.0},
	}}
	r := newMonitorRouter(t, nil, func(h *jobHandler) {
		h.collector = collector
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/job_opt", map[string]any{"cluster_name": "c", "jobId": "1.0"})
	data := body["data"].(map[string]any)
	if data["already_monitoring"] != true {
		t.Fatalf("body=%v", body)
	}
}

// TestJobOptValidation：jobId 缺失 → 500 Err:'jobId'；集群解析失败 → 500 Err:<e>。
func TestJobOptValidation(t *testing.T) {
	r := newMonitorRouter(t, nil, nil)
	_, body := doPostJSON(t, r, "/api/v2/joblens/job_opt", map[string]any{"cluster_name": "c"})
	if body["status"] != "500" || body["msg"] != "Err:'jobId'" || body["data"] != nil {
		t.Fatalf("body=%v", body)
	}

	r = newMonitorRouter(t, nil, func(h *jobHandler) {
		h.service.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return nil, errors.New("Cluster 'x' not found in API")
		}
	})
	_, body = doPostJSON(t, r, "/api/v2/joblens/job_opt", map[string]any{"cluster_name": "x", "jobId": "1"})
	if body["status"] != "500" || body["msg"] != "Err:Cluster 'x' not found in API" || body["data"] != nil {
		t.Fatalf("body=%v", body)
	}
}
