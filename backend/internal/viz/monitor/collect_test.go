package monitor

// collect_test.go 覆盖采集命令组合：
//   - 触发前不查询 ES，历史 new_io_usage 样本不再短路；
//   - already_monitoring 由 Agent 的 durable binding 回答；
//   - Agent 的失败/未收敛原因进入汇总 message；
//   - tag 触发保持串行；collectors 串含 new_io_usage_collector 且不含已退役的 io_collector。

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

// newCollectService 构造 Service：注入 fake 触发；searcher 只保留给
// “TriggerCollect 不查询 ES”的回归断言使用。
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

// emptyAgg 返回无桶的空聚合；A 方案下 TriggerCollect 不再读取它。
func emptyAgg([]string, map[string]any) *repository.SearchResult { return aggSearchResult() }

// TestTriggerCollectDoesNotQueryESBeforeTrigger 固化 A 方案：
// 采集命令前不再做 ES 预检，ES 不可用也不影响下发。
func TestTriggerCollectDoesNotQueryESBeforeTrigger(t *testing.T) {
	cfg := testConfig(t)
	svc := NewService(cfg, service.NewQueryService(cfg, nil, nil), nil)
	searched := false
	svc.searcherFor = func(string) (Searcher, error) {
		searched = true
		return nil, errors.New("pre-check service down")
	}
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
	if searched {
		t.Fatal("collect 不应在触发前查询 ES")
	}
	calls, _ := trigger.snapshot()
	if len(calls) != 1 {
		t.Fatalf("触发次数=%d，期望 1", len(calls))
	}
}

// TestTriggerCollectAlreadyMonitoringFromAgent 覆盖 Agent 返回 durable binding
// 已一致时的短路：命令仍然下发，但结果标记 already_monitoring。
func TestTriggerCollectAlreadyMonitoringFromAgent(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)
	trigger.respond = func(triggerCall) (*model.TriggerCollectionResponse, error) {
		return &model.TriggerCollectionResponse{
			Status:            "success",
			AlreadyMonitoring: true,
			Message:           "already monitoring, collection not re-triggered",
			AgentResp:         map[string]any{"changed": false},
		}, nil
	}

	result := svc.TriggerCollect(context.Background(), condorCluster("cluster-a", "tag1"), CollectParams{
		ClusterName: "cluster-a",
		JobID:       "1.0",
		RawJobID:    "1.0",
	})
	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if result.Msg != "already monitoring, collection not re-triggered" {
		t.Fatalf("msg=%q", result.Msg)
	}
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
	if _, ok := data["agent_response"]; !ok {
		t.Fatalf("data 应透传 agent_response：%#v", data)
	}
	calls, _ := trigger.snapshot()
	if len(calls) != 1 {
		t.Fatalf("命令应下发一次，实际 %d 次", len(calls))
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

	t.Run("partial_success_keeps_failure_reason", func(t *testing.T) {
		svc, _ := newCollectService(t, emptyAgg)
		svc.SetCollectTrigger(func(_ context.Context, _, tag, _, _ string) (*model.TriggerCollectionResponse, error) {
			if tag == "b" {
				return &model.TriggerCollectionResponse{Status: "failed", Message: "node b down"}, nil
			}
			return &model.TriggerCollectionResponse{Status: "success"}, nil
		})
		result := svc.TriggerCollect(context.Background(), condorCluster("c", "a", "b"), CollectParams{ClusterName: "c", JobID: "j"})
		if result.Status != collectSuccessStatus || !strings.Contains(result.Msg, "node b down") {
			t.Fatalf("status=%s msg=%q", result.Status, result.Msg)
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

// TestTriggerCollectIgnoresHistoricalNewIOSamples 固化 A 方案：
// ES 里已有 new_io_usage 历史样本不再短路，命令必须下发到 Agent。
// TestTriggerCollectPassesAgentWarnings 确认 Agent 接受命令但未完全收敛时，
// 原因不会在 Spectra 的汇总 message 里丢失。
func TestTriggerCollectPassesAgentWarnings(t *testing.T) {
	svc, trigger := newCollectService(t, emptyAgg)
	trigger.respond = func(triggerCall) (*model.TriggerCollectionResponse, error) {
		return &model.TriggerCollectionResponse{
			Status:   "success",
			Changed:  true,
			Warnings: []string{"node1: not_converged: runtime has not applied the desired set yet"},
		}, nil
	}

	result := svc.TriggerCollect(context.Background(), condorCluster("c", "tag"), CollectParams{ClusterName: "c", JobID: "1.0", RawJobID: "1.0"})
	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if !strings.Contains(result.Msg, "not_converged") {
		t.Fatalf("msg=%q 未透传 not_converged", result.Msg)
	}
}

func TestTriggerCollectIgnoresHistoricalNewIOSamples(t *testing.T) {
	svc, trigger := newCollectService(t, func([]string, map[string]any) *repository.SearchResult {
		return aggSearchResult(
			aggBucketSpec{index: "cpumem_collector_2026.09.01", count: 7, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
			aggBucketSpec{index: "new_io_usage_collector_2026.09.01", count: 7, firstSeen: "2026-09-01T10:00:00Z", lastSeen: "2026-09-01T11:00:00Z"},
		)
	})

	result := svc.TriggerCollect(context.Background(), condorCluster("c", "tag"), CollectParams{ClusterName: "c", JobID: "1.0", RawJobID: "1.0"})
	if result.Status != collectSuccessStatus {
		t.Fatalf("status=%s msg=%s", result.Status, result.Msg)
	}
	if result.Msg == "already monitoring, collection not re-triggered" {
		t.Fatal("历史 ES 样本不应触发 already_monitoring")
	}
	calls, _ := trigger.snapshot()
	if len(calls) != 1 {
		t.Fatalf("历史样本不应阻止下发，触发次数=%d", len(calls))
	}
	parts := strings.Split(calls[0].collector, ",")
	if !containsString(parts, "new_io_usage_collector") || containsString(parts, "io_collector") {
		t.Fatalf("collectors 串=%v", parts)
	}
}
