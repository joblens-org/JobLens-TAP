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

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/scheduler"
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

// TestJobIsMonitoringResponseShape 断言成功响应形态与字段名
// （time_diff=duration_sec，first_seen/last_seen 供 STOP 作业自适应时间范围）。
func TestJobIsMonitoringResponseShape(t *testing.T) {
	checker := &fakeChecker{result: monitor.CheckResult{
		Code: 0,
		Data: &monitor.CheckData{Exists: true, NewIOReady: true, Count: 3, JobID: "123.0", ObservedHosts: []string{"node-a", "node-b"},
			Time: &monitor.CheckTime{
				FirstSeen:   "2026-05-03T23:20:03Z",
				LastSeen:    "2026-05-04T00:30:00Z",
				DurationSec: 42,
			}},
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
	if data["first_seen"] != "2026-05-03T23:20:03Z" || data["last_seen"] != "2026-05-04T00:30:00Z" {
		t.Fatalf("监控首末样本时间字段=%#v", body["data"])
	}
	if hosts, ok := data["observed_hosts"].([]any); !ok || len(hosts) != 2 || hosts[0] != "node-a" || hosts[1] != "node-b" {
		t.Fatalf("观测节点=%#v", data["observed_hosts"])
	}
	if checker.calls != 1 || checker.last.JobID != "123.0" || len(checker.last.Groups) != 0 || checker.last.From == "" || checker.last.To == "" {
		t.Fatalf("checker calls=%d params=%+v", checker.calls, checker.last)
	}
}

// TestJobIsMonitoringNonZeroCode：code!=0 → is_monitoring=false / time_diff=null / 首末时间 null。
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
	if _, hasFirst := data["first_seen"]; !hasFirst {
		t.Fatalf("code!=0 时 first_seen 字段应存在（null）：%#v", body["data"])
	}
	if _, hasLast := data["last_seen"]; !hasLast {
		t.Fatalf("code!=0 时 last_seen 字段应存在（null）：%#v", body["data"])
	}
	if data["first_seen"] != nil || data["last_seen"] != nil {
		t.Fatalf("code!=0 时首末时间应为 null：%#v", body["data"])
	}
}

// TestJobIsMonitoringMissingTime：code=0 但 Time 缺失（作业无监控样本）
// → is_monitoring=false / time_diff=null / 首末时间 null，且字段存在。
func TestJobIsMonitoringMissingTime(t *testing.T) {
	checker := &fakeChecker{result: monitor.CheckResult{
		Code: 0,
		Data: &monitor.CheckData{Exists: false, NewIOReady: true, Count: 0, JobID: "123.0"},
	}}
	r := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.checker = checker
	})

	_, body := doPostJSON(t, r, "/api/v2/joblens/job_is_monitoring", map[string]any{
		"jobId":        "123.0",
		"cluster_name": "c",
	})
	data := body["data"].(map[string]any)
	if data["is_monitoring"] != false || data["time_diff"] != nil {
		t.Fatalf("body=%v", body)
	}
	if _, hasFirst := data["first_seen"]; !hasFirst {
		t.Fatalf("Time 缺失时 first_seen 字段应存在（null）：%#v", body["data"])
	}
	if _, hasLast := data["last_seen"]; !hasLast {
		t.Fatalf("Time 缺失时 last_seen 字段应存在（null）：%#v", body["data"])
	}
	if data["first_seen"] != nil || data["last_seen"] != nil {
		t.Fatalf("Time 缺失时首末时间应为 null：%#v", body["data"])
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

func TestJobOptPassesAuthorizedSchedulerEvidenceToCollector(t *testing.T) {
	// Given：权威授权查询返回当前作业的实际 Condor 槽位。
	collector := &fakeCollectorSvc{result: monitor.CollectResult{Status: "200", Msg: "ok"}}
	r := newMonitorRouter(t, nil, func(h *jobHandler) {
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			return &scheduler.Job{
				JobID:     id,
				Owner:     auth.FallbackUser("disabled").Username,
				QueueTime: "2020-01-01T00:00:00Z",
				Raw:       map[string]any{"jobId": id, "JobNodeList": "slot11@bws0991.ihep.ac.cn"},
			}, nil
		}
		h.collector = collector
	})

	// When：job_opt 进入采集组合。
	_, body := doPostJSON(t, r, "/api/v2/joblens/job_opt", map[string]any{
		"cluster_name": "c",
		"jobId":        "123.0",
	})

	// Then：采集参数携带授权阶段的原始作业证据。
	if body["status"] != "200" || collector.calls != 1 {
		t.Fatalf("body=%v calls=%d", body, collector.calls)
	}
	if len(collector.last.AuthorizedJobs) != 1 || collector.last.AuthorizedJobs[0]["JobNodeList"] != "slot11@bws0991.ihep.ac.cn" {
		t.Fatalf("authorized jobs=%v", collector.last.AuthorizedJobs)
	}
}

// TestJobOptAlreadyMonitoring：Agent 确认已监控时透传 already_monitoring 数据。
func TestJobOptAlreadyMonitoring(t *testing.T) {
	collector := &fakeCollectorSvc{result: monitor.CollectResult{
		Status: "200",
		Msg:    "already monitoring, collection not re-triggered",
		Data:   map[string]any{"already_monitoring": true, "job_id": "1.0", "agent_response": map[string]any{"changed": false}},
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
