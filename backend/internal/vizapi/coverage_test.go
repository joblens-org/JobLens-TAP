// coverage_test.go 覆盖 coverage 端点：授权窗口裁剪、跨 tag/索引合并与错误码。
package vizapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/viz/share"
)

type fakeCoverageCall struct {
	clusterRef string
	job        string
	from       string
	to         string
}

type fakeCoverageCounter struct {
	fn    func(call fakeCoverageCall) map[string]share.CollectorCoverage
	err   error
	calls []fakeCoverageCall
}

func (f *fakeCoverageCounter) CoverageByCollector(_ context.Context, clusterRef, job, from, to string, _ []string) (map[string]share.CollectorCoverage, error) {
	call := fakeCoverageCall{clusterRef: clusterRef, job: job, from: from, to: to}
	f.calls = append(f.calls, call)
	if f.err != nil {
		return nil, f.err
	}
	if f.fn != nil {
		return f.fn(call), nil
	}
	return map[string]share.CollectorCoverage{}, nil
}

func textPtr(text string) *string { return &text }

func coverageRange(from, to string, count int) share.CollectorCoverage {
	return share.CollectorCoverage{From: textPtr(from), To: textPtr(to), Count: count}
}

// TestCoverageMergesCollectorsAcrossTags：多 tag 各聚合一次，采集器区间取并集、
// 计数相加，顶层 from/to 取全局最早/最晚。
func TestCoverageMergesCollectorsAcrossTags(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"t1", "t2"})})
	token := env.createAgentToken([]string{"grp"}, 168)
	fake := &fakeCoverageCounter{fn: func(call fakeCoverageCall) map[string]share.CollectorCoverage {
		switch call.clusterRef {
		case "c:t1":
			return map[string]share.CollectorCoverage{
				"cpumem": coverageRange("2026-09-20T04:47:03Z", "2026-09-20T05:00:00Z", 5),
			}
		case "c:t2":
			return map[string]share.CollectorCoverage{
				"cpumem": coverageRange("2026-09-20T05:00:00Z", "2026-09-20T07:45:11Z", 3),
				"net":    coverageRange("2026-09-20T06:00:00Z", "2026-09-20T06:10:00Z", 2),
			}
		}
		return nil
	}}
	env.share.coverageCounter = fake

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "c", "j")+"/coverage", nil, nil))
	if body["exists"] != true || numberValue(body["count"]) != 10 {
		t.Fatalf("body=%v", body)
	}
	if body["from"] != "2026-09-20T04:47:03Z" || body["to"] != "2026-09-20T07:45:11Z" {
		t.Fatalf("from/to=%v/%v", body["from"], body["to"])
	}
	if body["job_id"] != "j" || body["cluster_name"] != "c" {
		t.Fatalf("job/cluster=%v/%v", body["job_id"], body["cluster_name"])
	}
	collectors, _ := body["collectors"].(map[string]any)
	cpumem, _ := collectors["cpumem"].(map[string]any)
	if numberValue(cpumem["count"]) != 8 || cpumem["from"] != "2026-09-20T04:47:03Z" || cpumem["to"] != "2026-09-20T07:45:11Z" {
		t.Fatalf("cpumem=%v", cpumem)
	}
	netCoverage, _ := collectors["net"].(map[string]any)
	if numberValue(netCoverage["count"]) != 2 {
		t.Fatalf("net=%v", netCoverage)
	}
	if len(fake.calls) != 2 || fake.calls[0].clusterRef != "c:t1" || fake.calls[1].clusterRef != "c:t2" {
		t.Fatalf("calls=%+v", fake.calls)
	}
	for _, call := range fake.calls {
		if call.job != "j" || call.from != "2020-01-01T00:00:00Z" || call.to == "" {
			t.Fatalf("call=%+v", call)
		}
	}
}

// TestCoverageSlurmSingleAggregation：slurm 仅一次聚合（集群名带 tag 后缀），
// 且请求 from/to 与授权区间取交集后透传。
func TestCoverageSlurmSingleAggregation(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	fake := &fakeCoverageCounter{fn: func(fakeCoverageCall) map[string]share.CollectorCoverage {
		return map[string]share.CollectorCoverage{"cpumem": coverageRange("2026-09-20T04:00:00Z", "2026-09-20T04:10:00Z", 3)}
	}}
	env.share.coverageCounter = fake

	path := jobPath(token, "c", "j") + "/coverage?from=2026-09-20T04:00:00Z&to=2026-09-20T04:30:00Z"
	body := decodeJSONBody(t, env.do(http.MethodGet, path, nil, nil))
	if len(fake.calls) != 1 || fake.calls[0].clusterRef != "c:tag" {
		t.Fatalf("calls=%+v", fake.calls)
	}
	if fake.calls[0].from != "2026-09-20T04:00:00Z" || fake.calls[0].to != "2026-09-20T04:30:00Z" {
		t.Fatalf("window=%+v", fake.calls[0])
	}
	if body["exists"] != true || numberValue(body["count"]) != 3 {
		t.Fatalf("body=%v", body)
	}
}

// TestCoverageEmpty：窗口内无数据 → exists=false、from/to 为 null、collectors 空。
func TestCoverageEmpty(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.coverageCounter = &fakeCoverageCounter{}

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "c", "j")+"/coverage", nil, nil))
	if body["exists"] != false || numberValue(body["count"]) != 0 {
		t.Fatalf("body=%v", body)
	}
	if body["from"] != nil || body["to"] != nil {
		t.Fatalf("from/to 应为 null: %v/%v", body["from"], body["to"])
	}
	collectors, _ := body["collectors"].(map[string]any)
	if len(collectors) != 0 {
		t.Fatalf("collectors=%v", collectors)
	}
}

// TestCoverageWindowOutsideAuthorization422：请求窗口与授权区间无交集 → 422，
// 属于参数错误而非上游故障（不可重试）。
func TestCoverageWindowOutsideAuthorization422(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.coverageCounter = &fakeCoverageCounter{}

	path := jobPath(token, "c", "j") + "/coverage?from=2999-01-01T00:00:00Z&to=2999-01-02T00:00:00Z"
	rec := env.do(http.MethodGet, path, nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
	if detail, _ := decodeJSONBody(t, rec)["detail"].(string); !strings.Contains(detail, "does not overlap") {
		t.Fatalf("detail=%v", detail)
	}
}

// TestCoverageFromWithoutTo400：from/to 未成对 → 400。
func TestCoverageFromWithoutTo400(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.coverageCounter = &fakeCoverageCounter{}

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/coverage?from=2026-09-20T00:00:00Z", nil, nil)
	if rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["error"] != "from and to must be provided together" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestCoverageNoAuthorizedTags403：无已授权 tag → 403。
func TestCoverageNoAuthorizedTags403(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", nil)})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.coverageCounter = &fakeCoverageCounter{}

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/coverage", nil, nil)
	if rec.Code != http.StatusForbidden || decodeJSONBody(t, rec)["detail"] != "job is not visible" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestCoverageUpstreamFailure502：聚合失败 → 502。
func TestCoverageUpstreamFailure502(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.coverageCounter = &fakeCoverageCounter{err: errors.New("es down")}

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/coverage", nil, nil)
	if rec.Code != http.StatusBadGateway || decodeJSONBody(t, rec)["detail"] != "coverage upstream failed" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestCoverageUnknownToken404：token 不存在 → 404（中间件统一 error 体）。
func TestCoverageUnknownToken404(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	rec := env.do(http.MethodGet, jobPath("absent", "c", "j")+"/coverage", nil, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestClusterNameFilterMatchesBothPaths：集群过滤必须覆盖写入端路径
// job_info.clusterName.keyword（过渡期含旧键 job_info.cluster_name.keyword），
// 并兼容历史顶层 cluster_name.keyword。
func TestClusterNameFilterMatchesBothPaths(t *testing.T) {
	raw, err := json.Marshal(clusterNameFilter("IHEPCondor"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(raw)
	for _, want := range []string{
		"job_info.clusterName.keyword",
		"job_info.cluster_name.keyword",
		"cluster_name.keyword",
		"minimum_should_match",
		"IHEPCondor",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("filter 缺少 %q: %s", want, got)
		}
	}
}

// TestParseCollectorCoverage：`_index` 桶按采集器前缀归并；同采集器多索引合并；
// 未请求采集器（如已退役 io）被忽略。
func TestParseCollectorCoverage(t *testing.T) {
	aggs := map[string]any{"collectors": map[string]any{"buckets": []any{
		map[string]any{
			"key": "cpumem_collector_2026.09.20", "doc_count": float64(3),
			"first_seen": map[string]any{"value_as_string": "2026-09-20T04:47:03.000Z", "value": float64(1789870023000)},
			"last_seen":  map[string]any{"value_as_string": "2026-09-20T05:00:00.000Z"},
		},
		map[string]any{
			"key": "cpumem_collector_2026.09.21", "doc_count": float64(4),
			"first_seen": map[string]any{"value": float64(1789862400000)},
			"last_seen":  map[string]any{"value_as_string": "2026-09-21T00:10:00Z"},
		},
		map[string]any{"key": "io_collector_2026.09.20", "doc_count": float64(9)},
	}}}
	registry := model.BuildDefaultRegistry()
	got := parseCollectorCoverage(aggs, []string{"cpumem", "net"}, registry)

	cpumem, ok := got["cpumem"]
	if !ok || cpumem.Count != 7 {
		t.Fatalf("cpumem=%+v", cpumem)
	}
	if cpumem.From == nil || *cpumem.From != "2026-09-20T00:00:00Z" {
		t.Fatalf("from=%v", cpumem.From)
	}
	if cpumem.To == nil || *cpumem.To != "2026-09-21T00:10:00Z" {
		t.Fatalf("to=%v", cpumem.To)
	}
	if _, ok := got["io"]; ok {
		t.Fatal("已退役 io 不应出现在结果中")
	}
	if _, ok := got["net"]; ok {
		t.Fatal("无桶的采集器不应出现在结果中")
	}
}
