// availability_test.go 移植 legacy/backend/tests/test_current_availability.py 与
// test_stream_authorized_http.py 的 availability 断言（单次聚合 + 错误码）。
package vizapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/viz/share"
)

func (f *fakeAvailabilityCounter) CountWindow(ctx context.Context, window availabilityWindow) (map[string]int, error) {
	if window.From == "" || window.To == "" {
		return nil, errors.New("missing authorized window")
	}
	return f.CountByCollector(ctx, window.ClusterRef, window.JobID, window.Collectors)
}

// slurmTagged 构造带 tag 的 slurm 集群（availability 需要非空已授权 tag 才继续）。
func slurmTagged(name string) map[string]any {
	return map[string]any{
		"cluster_name": name,
		"cluster_type": "slurm",
		"tags":         []string{"tag"},
		"enabled":      true,
		"extra":        map[string]any{"es_url": "http://es.invalid:9200"},
	}
}

// TestAvailabilitySingleAggregationPerTag：condor 多 tag → 每 tag 一次聚合
// （替代 legacy 的 tags×5 次 /data/raw 请求）。
func TestAvailabilitySingleAggregationPerTag(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"t1", "t2"})})
	token := env.createAgentToken([]string{"grp"}, 168)
	fake := &fakeAvailabilityCounter{counts: map[string]int{"cpumem": 7}}
	env.share.availabilityCounter = fake

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSONBody(t, rec)
	// 两个 tag 各计一次 7 → count 累加为 14（对齐 legacy 逐 scope 累加）。
	if body["exists"] != true || numberValue(body["count"]) != 14 ||
		body["job_id"] != "j" || body["cluster_name"] != "c" {
		t.Fatalf("body=%v", body)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("聚合调用=%d want=2（每 tag 一次）", len(fake.calls))
	}
	if fake.calls[0].clusterRef != "c:t1" || fake.calls[1].clusterRef != "c:t2" {
		t.Fatalf("calls=%+v", fake.calls)
	}
}

// TestAvailabilitySlurmSingleAggregation：slurm 仅一次聚合（集群名，无 tag 后缀）。
func TestAvailabilitySlurmSingleAggregation(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	fake := &fakeAvailabilityCounter{counts: map[string]int{"cpumem": 7}}
	env.share.availabilityCounter = fake

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil))
	if len(fake.calls) != 1 || fake.calls[0].clusterRef != "c:tag" {
		t.Fatalf("calls=%+v", fake.calls)
	}
	if body["exists"] != true || numberValue(body["count"]) != 7 {
		t.Fatalf("body=%v", body)
	}
}

// TestAvailabilityCountsOnlyCurrentCollectors 对齐
// test_availability_counts_only_current_collectors：已退役 io 的计数不参与。
func TestAvailabilityCountsOnlyCurrentCollectors(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	// 反向聚合结果里混入 io（已退役）：求和时被忽略。
	env.share.availabilityCounter = &fakeAvailabilityCounter{counts: map[string]int{"cpumem": 7, "io": 100}}

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil))
	if numberValue(body["count"]) != 7 || body["exists"] != true {
		t.Fatalf("body=%v", body)
	}
}

// TestAvailabilityOmittedTotalZero：空聚合（省略零桶）→ count 0 / exists false。
func TestAvailabilityOmittedTotalZero(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.availabilityCounter = &fakeAvailabilityCounter{counts: map[string]int{}}

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil))
	if body["exists"] != false || numberValue(body["count"]) != 0 {
		t.Fatalf("body=%v", body)
	}
}

// TestAvailabilityUnknownToken404：token 不存在 → 404（中间件统一 error 体）。
func TestAvailabilityUnknownToken404(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	rec := env.do(http.MethodGet, jobPath("absent", "c", "j")+"/availability", nil, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestAvailabilityExpiredToken410：过期 token → 410。
func TestAvailabilityExpiredToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, -1)
	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("status=%d", rec.Code)
	}
}

// TestAvailabilityNoAuthorizedTags403：无已授权 tag → 403 "no authorized tags"。
func TestAvailabilityNoAuthorizedTags403(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", nil)})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.availabilityCounter = &fakeAvailabilityCounter{counts: map[string]int{"cpumem": 7}}

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil)
	if rec.Code != http.StatusForbidden || decodeJSONBody(t, rec)["detail"] != "job is not visible" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestAvailabilityUpstreamFailure502：聚合失败 → 502 "availability upstream failed"。
func TestAvailabilityUpstreamFailure502(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)
	env.share.availabilityCounter = &fakeAvailabilityCounter{err: errors.New("es down")}

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/availability", nil, nil)
	if rec.Code != http.StatusBadGateway || decodeJSONBody(t, rec)["detail"] != "availability upstream failed" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestParseCollectorAggregation：`_index` 桶按采集器前缀归并；未请求采集器被忽略。
func TestParseCollectorAggregation(t *testing.T) {
	aggs := map[string]any{"collectors": map[string]any{"buckets": []any{
		map[string]any{"key": "cpumem_collector_2026.04.02", "doc_count": float64(3)},
		map[string]any{"key": "cpumem_collector_2026.04.03", "doc_count": float64(4)},
		map[string]any{"key": "net_collector_2026.04.02", "doc_count": float64(5)},
		map[string]any{"key": "io_collector_2026.04.02", "doc_count": float64(9)},
	}}}
	registry := model.BuildDefaultRegistry()
	requested := []string{"cpumem", "net"}
	counts := parseCollectorAggregation(aggs, requested, registry)
	if counts["cpumem"] != 7 || counts["net"] != 5 {
		t.Fatalf("counts=%v", counts)
	}
	// io 已退役且不在请求集合：其桶不参与求和。
	if got := share.SumCollectorCounts(counts, requested); got != 12 {
		t.Fatalf("sum=%d want=12", got)
	}
}
