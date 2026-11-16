package monitor

// collect_test.go 移植 legacy/backend/tests 中 collect 组合的相关断言：
//   - test_collect_service.py：pre-check 异常仍触发（best-effort 幂等）；
//     already_monitoring 短路不重复触发。
//   - test_collect_migration_readiness.py：旧 CPU 历史不阻止迁移，仅当 new_io 就绪才短路；
//     collectors 串必须含 new_io_usage_collector 且不含已退役的 io_collector。
//
// 并增加路径合并断言：tag 触发保持串行（有界并发）；预检复用聚合版 CheckJob。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
)

// triggerCall 记录一次单 tag 触发。
type triggerCall struct {
	clusterName string
	tag         string
	jobID       string
	collector   string
}

// fakeTrigger 记录调用顺序与并发度，并可注入响应/错误。
type fakeTrigger struct {
	mu          sync.Mutex
	calls       []triggerCall
	inFlight    int
	maxInFlight int
	respond     func(call triggerCall) (*model.TriggerCollectionResponse, error)
}

type directTriggerCall struct {
	clusterName string
	tag         string
	jobID       string
	collector   string
	node        string
	nodes       []string
	slot        string
}

// trigger 作为 CollectTriggerFunc 注入。
func (f *fakeTrigger) trigger(_ context.Context, clusterName, clusterTag, jobID, collector string) (*model.TriggerCollectionResponse, error) {
	call := triggerCall{clusterName: clusterName, tag: clusterTag, jobID: jobID, collector: collector}
	f.mu.Lock()
	f.inFlight++
	if f.inFlight > f.maxInFlight {
		f.maxInFlight = f.inFlight
	}
	f.calls = append(f.calls, call)
	respond := f.respond
	f.mu.Unlock()

	// 留出窗口以检测串行（并发时 inFlight 会 >1）。
	time.Sleep(2 * time.Millisecond)

	f.mu.Lock()
	f.inFlight--
	f.mu.Unlock()

	if respond != nil {
		return respond(call)
	}
	return &model.TriggerCollectionResponse{Status: "success", Message: "ok"}, nil
}

func (f *fakeTrigger) snapshot() (calls []triggerCall, maxInFlight int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]triggerCall(nil), f.calls...), f.maxInFlight
}

func TestTriggerCollectUsesAuthorizedCondorHostWithoutScriptLookup(t *testing.T) {
	// Given：授权阶段已从权威调度器取得 Condor RemoteHost。
	svc, trigger := newCollectService(t, emptyAgg)
	var directCalls []directTriggerCall
	svc.SetDirectCollectTrigger(func(_ context.Context, req *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error) {
		directCalls = append(directCalls, directTriggerCall{
			clusterName: req.ClusterName,
			tag:         req.ClusterTag,
			jobID:       req.JobID,
			collector:   req.Collector,
			node:        req.Node,
			nodes:       append([]string(nil), req.Nodes...),
			slot:        req.Slot,
		})
		return &model.TriggerCollectionResponse{Status: "success", Message: "ok"}, nil
	})

	// When：触发该授权作业的采集。
	result := svc.TriggerCollect(context.Background(), condorCluster("c", "schedd10"), CollectParams{
		ClusterName: "c",
		JobID:       "1.0",
		RawJobID:    "1.0",
		AuthorizedJobs: []map[string]any{{
			"jobId":       "1.0",
			"JobNodeList": "slot11@bws0991.ihep.ac.cn",
		}},
	})

	// Then：直接调用 Agent 路径，旧脚本触发不得执行。
	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if calls, _ := trigger.snapshot(); len(calls) != 0 {
		t.Fatalf("script trigger calls=%v", calls)
	}
	if len(directCalls) != 1 {
		t.Fatalf("direct calls=%v", directCalls)
	}
	call := directCalls[0]
	if call.clusterName != "c" || call.tag != "schedd10" || call.jobID != "1.0" || call.node != "bws0991.ihep.ac.cn" || call.slot != "slot11" {
		t.Fatalf("direct call=%+v", call)
	}
	if !strings.Contains(call.collector, "new_io_usage_collector") {
		t.Fatalf("collectors=%q", call.collector)
	}
}

// Slurm 运行态作业：JobNodeList 已是真实节点名，直接按节点下发，不执行脚本。
func TestTriggerCollectUsesAuthorizedSlurmNodesWithoutScriptLookup(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)
	var directCalls []directTriggerCall
	svc.SetDirectCollectTrigger(func(_ context.Context, req *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error) {
		directCalls = append(directCalls, directTriggerCall{
			clusterName: req.ClusterName,
			tag:         req.ClusterTag,
			jobID:       req.JobID,
			collector:   req.Collector,
			node:        req.Node,
			nodes:       append([]string(nil), req.Nodes...),
			slot:        req.Slot,
		})
		return &model.TriggerCollectionResponse{Status: "success", Message: "ok"}, nil
	})

	result := svc.TriggerCollect(context.Background(), slurmCluster("IHEPSlurm", "slurm_cluster_2"), CollectParams{
		ClusterName: "IHEPSlurm",
		JobID:       "711508",
		RawJobID:    "711508",
		AuthorizedJobs: []map[string]any{{
			"jobId":       "711508",
			"JobNodeList": "gpu034",
		}},
	})

	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if calls, _ := trigger.snapshot(); len(calls) != 0 {
		t.Fatalf("script trigger calls=%v", calls)
	}
	if len(directCalls) != 1 {
		t.Fatalf("direct calls=%v", directCalls)
	}
	call := directCalls[0]
	if call.clusterName != "IHEPSlurm" || call.tag != "slurm_cluster_2" || call.jobID != "711508" {
		t.Fatalf("direct call=%+v", call)
	}
	if call.node != "gpu034" || call.slot != "" {
		t.Fatalf("direct node/slot=%+v", call)
	}
	if len(call.nodes) != 1 || call.nodes[0] != "gpu034" {
		t.Fatalf("direct nodes=%v", call.nodes)
	}
}

// Slurm 压缩 hostlist（accap[004-006]）必须展开为真实主机名后再逐个下发。
func TestTriggerCollectExpandsSlurmCompressedHostlist(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)
	var got []string
	svc.SetDirectCollectTrigger(func(_ context.Context, req *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error) {
		got = append([]string(nil), req.Nodes...)
		return &model.TriggerCollectionResponse{Status: "success", Message: "ok"}, nil
	})

	result := svc.TriggerCollect(context.Background(), slurmCluster("IHEPSlurm", "slurm_cluster_2"), CollectParams{
		ClusterName: "IHEPSlurm",
		JobID:       "716670",
		RawJobID:    "716670",
		AuthorizedJobs: []map[string]any{{
			"jobId":       "716670",
			"JobNodeList": "accap[004-006]",
		}},
	})

	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if calls, _ := trigger.snapshot(); len(calls) != 0 {
		t.Fatalf("script trigger calls=%v", calls)
	}
	want := []string{"accap004", "accap005", "accap006"}
	if len(got) != len(want) {
		t.Fatalf("nodes=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("nodes=%v want=%v", got, want)
		}
	}
}

// Slurm 未分配节点（PENDING）：没有直连目标，回退脚本路径。
func TestTriggerCollectSlurmPendingFallsBackToScript(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)
	svc.SetDirectCollectTrigger(func(context.Context, *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error) {
		t.Fatal("direct trigger must not run without nodes")
		return nil, nil
	})

	result := svc.TriggerCollect(context.Background(), slurmCluster("IHEPSlurm", "slurm_cluster_2"), CollectParams{
		ClusterName: "IHEPSlurm",
		JobID:       "716460",
		RawJobID:    "716460",
		AuthorizedJobs: []map[string]any{{
			"jobId":       "716460",
			"JobNodeList": "",
		}},
	})

	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if calls, _ := trigger.snapshot(); len(calls) != 1 {
		t.Fatalf("script trigger calls=%v", calls)
	}
}

// Slurm 非法 hostlist：直连目标不可信，回退脚本路径而不是猜一个节点。
func TestTriggerCollectSlurmInvalidHostlistFallsBackToScript(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)
	svc.SetDirectCollectTrigger(func(context.Context, *model.DirectTriggerCollectionRequest) (*model.TriggerCollectionResponse, error) {
		t.Fatal("direct trigger must not run with invalid hostlist")
		return nil, nil
	})

	result := svc.TriggerCollect(context.Background(), slurmCluster("IHEPSlurm", "slurm_cluster_2"), CollectParams{
		ClusterName: "IHEPSlurm",
		JobID:       "716460",
		RawJobID:    "716460",
		AuthorizedJobs: []map[string]any{{
			"jobId":       "716460",
			"JobNodeList": "gpu[abc]",
		}},
	})

	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if calls, _ := trigger.snapshot(); len(calls) != 1 {
		t.Fatalf("script trigger calls=%v", calls)
	}
}

// newCollectService 构造 Service：fake searcher 控制预检结果，并注入 fake 触发。
func newCollectService(t *testing.T, respond func(indices []string, query map[string]any) *repository.SearchResult) (*Service, *fakeTrigger) {
	t.Helper()
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	if respond != nil {
		fake := &fakeSearcher{respond: respond}
		svc.searcherFor = func(string) (Searcher, error) { return fake, nil }
	}
	trigger := &fakeTrigger{}
	svc.SetCollectTrigger(trigger.trigger)
	return svc, trigger
}

// emptyAgg 返回无桶的空聚合（预检视为未监控）。
func emptyAgg([]string, map[string]any) *repository.SearchResult { return aggSearchResult() }

// TestTriggerCollectPrecheckExceptionStillTriggers 移植
// test_precheck_exception_still_triggers_collect：预检不可用时仍触发采集。
func TestTriggerCollectPrecheckExceptionStillTriggers(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	svc.searcherFor = func(string) (Searcher, error) { return nil, errors.New("pre-check service down") }
	trigger := &fakeTrigger{}
	svc.SetCollectTrigger(trigger.trigger)

	result := svc.TriggerCollect(context.Background(), condorCluster("cluster-a", "tag1"), CollectParams{
		ClusterName: "cluster-a",
		JobID:       "1.0",
		RawJobID:    "1.0",
	})
	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	calls, _ := trigger.snapshot()
	if len(calls) != 1 {
		t.Fatalf("触发次数=%d，期望 1", len(calls))
	}
}

// TestTriggerCollectAlreadyMonitoringSkipsTrigger 移植 test_already_monitoring_skips_trigger。
func TestTriggerCollectAlreadyMonitoringSkipsTrigger(t *testing.T) {
	svc, trigger := newCollectService(t, func([]string, map[string]any) *repository.SearchResult {
		return aggSearchResult(
			aggBucketSpec{index: "cpumem_collector_2026.09.01", count: 3, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T10:00:42Z"},
			aggBucketSpec{index: "new_io_usage_collector_2026.09.01", count: 2, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T10:00:42Z"},
		)
	})

	result := svc.TriggerCollect(context.Background(), condorCluster("cluster-a", "tag1"), CollectParams{
		ClusterName: "cluster-a",
		JobID:       "1.0",
		RawJobID:    "1.0",
	})
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("data 类型=%T", result.Data)
	}
	if data["already_monitoring"] != true {
		t.Fatalf("already_monitoring=%v", data["already_monitoring"])
	}
	if data["job_id"] != "1.0" {
		t.Fatalf("job_id=%v", data["job_id"])
	}
	if data["time_diff"] != float64(42) {
		t.Fatalf("time_diff=%v，期望 42", data["time_diff"])
	}
	if calls, _ := trigger.snapshot(); len(calls) != 0 {
		t.Fatalf("already monitoring 不应触发：%v", calls)
	}
}

// TestTriggerCollectSerialTagsAndTriggerString 断言 tag 串行触发、顺序保持，
// 且 collectors 串与 legacy trigger_string 一致（含 new_io_usage_collector、不含 io_collector）。
func TestTriggerCollectSerialTagsAndTriggerString(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)

	result := svc.TriggerCollect(context.Background(), condorCluster("c", "a", "b"), CollectParams{
		ClusterName: "c",
		JobID:       "j",
		RawJobID:    "j",
	})
	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	calls, maxInFlight := trigger.snapshot()
	if len(calls) != 2 {
		t.Fatalf("触发次数=%d，期望 2", len(calls))
	}
	if calls[0].tag != "a" || calls[1].tag != "b" {
		t.Fatalf("触发顺序=%v，期望 [a b]（tag 串行保持顺序）", []string{calls[0].tag, calls[1].tag})
	}
	if maxInFlight != 1 {
		t.Fatalf("最大并发=%d，期望 1（tag 触发放宽 agent 并发约束）", maxInFlight)
	}
	wantCollectors := "cpumem_collector,net_collector,gpu_collector,new_io_usage_collector,fs_metadata_collector"
	if calls[0].collector != wantCollectors {
		t.Fatalf("collectors=%q，期望 %q", calls[0].collector, wantCollectors)
	}
	parts := strings.Split(calls[0].collector, ",")
	if !containsString(parts, "new_io_usage_collector") || containsString(parts, "io_collector") {
		t.Fatalf("collectors 串应含 new_io_usage_collector 且不含 io_collector：%v", parts)
	}
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// TestTriggerCollectFailureBranch 断言全失败返回 J02 且 msg/data 对齐 Python。
func TestTriggerCollectFailureBranch(t *testing.T) {
	t.Run("business_failure", func(t *testing.T) {
		svc, _ := newCollectService(t, emptyAgg)
		svc.SetCollectTrigger(func(context.Context, string, string, string, string) (*model.TriggerCollectionResponse, error) {
			return &model.TriggerCollectionResponse{Status: "failed", Message: "boom"}, nil
		})
		result := svc.TriggerCollect(context.Background(), condorCluster("c", "a"), CollectParams{ClusterName: "c", JobID: "j"})
		if result.Status != collectAddErrorStatus {
			t.Fatalf("status=%s，期望 %s", result.Status, collectAddErrorStatus)
		}
		if result.Msg != "collection failed: boom" {
			t.Fatalf("msg=%q", result.Msg)
		}
		envelope, ok := result.Data.(map[string]any)
		if !ok || envelope["code"] != 0 || envelope["message"] != "boom" {
			t.Fatalf("data=%#v，期望完整 TAP 响应信封", result.Data)
		}
	})

	t.Run("transport_error", func(t *testing.T) {
		svc, _ := newCollectService(t, emptyAgg)
		svc.SetCollectTrigger(func(context.Context, string, string, string, string) (*model.TriggerCollectionResponse, error) {
			return nil, errors.New("agent down")
		})
		result := svc.TriggerCollect(context.Background(), condorCluster("c", "a"), CollectParams{ClusterName: "c", JobID: "j"})
		if result.Status != collectAddErrorStatus || !strings.Contains(result.Msg, "agent down") {
			t.Fatalf("status=%s msg=%q", result.Status, result.Msg)
		}
		if result.Data != nil {
			t.Fatalf("无响应时 data 应为 nil：%#v", result.Data)
		}
	})
}

// TestTriggerCollectCpuHistoryOnlySkipsWhenNewIOReady 移植
// test_cpu_history_skips_trigger_only_when_new_io_ready：仅在 new_io 就绪时短路。
func TestTriggerCollectCpuHistoryOnlySkipsWhenNewIOReady(t *testing.T) {
	for _, newIOPresent := range []bool{false, true} {
		name := "new_io_missing"
		if newIOPresent {
			name = "new_io_ready"
		}
		t.Run(name, func(t *testing.T) {
			svc, trigger := newCollectService(t, func([]string, map[string]any) *repository.SearchResult {
				buckets := []aggBucketSpec{
					{index: "cpumem_collector_2026.09.01", count: 7, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
					{index: "io_collector_2026.09.01", count: 7, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
				}
				if newIOPresent {
					buckets = append(buckets, aggBucketSpec{index: "new_io_usage_collector_2026.09.01", count: 7, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"})
				}
				return aggSearchResult(buckets...)
			})

			result := svc.TriggerCollect(context.Background(), condorCluster("c", "tag"), CollectParams{ClusterName: "c", JobID: "1.0", RawJobID: "1.0"})
			if result.Status != collectSuccessStatus {
				t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
			}
			calls, _ := trigger.snapshot()
			if newIOPresent {
				if len(calls) != 0 {
					t.Fatalf("new_io 就绪不应触发：%v", calls)
				}
				data := result.Data.(map[string]any)
				if data["already_monitoring"] != true {
					t.Fatalf("data=%#v", data)
				}
				return
			}
			if len(calls) != 1 {
				t.Fatalf("new_io 缺失应触发 1 次：%v", calls)
			}
			parts := strings.Split(calls[0].collector, ",")
			if !containsString(parts, "new_io_usage_collector") || containsString(parts, "io_collector") {
				t.Fatalf("collectors 串=%v", parts)
			}
		})
	}
}
