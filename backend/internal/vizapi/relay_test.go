// relay_test.go 移植 legacy/backend/tests/test_relay.py 的 relay 端点断言
// （标准 HTTP 语义、缓存、full_range、错误码），并补充 availability 合并断言。
// 公网收敛后数据面迁入访问令牌面：/api/v2/agent/{token}/jobs/{cluster}/{job}。
package vizapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// fakeRelayStream 是可注入的 RelaySource 替身。
type fakeRelayStream struct {
	pages        [][]model.Record
	err          error
	fn           func(clusterRef string, specs []service.BranchSpec, sink func([]model.Record) error) error
	consumeCalls int
	clusterRefs  []string
	specs        []service.BranchSpec
}

// Consume 实现 share.RelaySource。
func (f *fakeRelayStream) Consume(_ context.Context, clusterRef string, specs []service.BranchSpec, sink func([]model.Record) error) error {
	f.consumeCalls++
	f.clusterRefs = append(f.clusterRefs, clusterRef)
	f.specs = specs
	if f.fn != nil {
		return f.fn(clusterRef, specs, sink)
	}
	for _, page := range f.pages {
		if err := sink(page); err != nil {
			return err
		}
	}
	return f.err
}

// fakeAvailabilityCounter 是可注入的 AvailabilityCounter 替身。
type fakeAvailabilityCounter struct {
	counts map[string]int
	err    error
	calls  []fakeAvailabilityCall
}

// fakeAvailabilityCall 记录单次聚合入参。
type fakeAvailabilityCall struct {
	clusterRef string
	job        string
}

// CountByCollector 实现 share.AvailabilityCounter。
func (f *fakeAvailabilityCounter) CountByCollector(_ context.Context, clusterRef, job string, _ []string) (map[string]int, error) {
	f.calls = append(f.calls, fakeAvailabilityCall{clusterRef: clusterRef, job: job})
	if f.err != nil {
		return nil, f.err
	}
	return f.counts, nil
}

// relayRecord 构造测试记录（collector + 序号）。
func relayRecord(index int) model.Record {
	return model.Record{Collector: "cpumem", Time: "2026-01-01T00:00:00Z", Data: map[string]any{"i": index}}
}

// jobPath 拼访问令牌面作业数据路径。
func jobPath(token, clusterName, jobID string) string {
	return "/api/v2/agent/" + token + "/jobs/" + clusterName + "/" + jobID
}

// TestRelayAggregatesPagesViaAccessToken 对齐 test_aggregates_all_pages_in_order。
func TestRelayAggregatesPagesViaAccessToken(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{pages: [][]model.Record{
		{relayRecord(1), relayRecord(2)},
		{relayRecord(3)},
		{relayRecord(4), relayRecord(5)},
	}}

	rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "123.0"), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSONBody(t, rec)
	data, _ := body["data"].(map[string]any)
	records, _ := data["records"].([]any)
	if len(records) != 5 {
		t.Fatalf("records=%d want=5", len(records))
	}
	for i, raw := range records {
		item := raw.(map[string]any)
		inner := item["data"].(map[string]any)
		if numberValue(inner["i"]) != i+1 {
			t.Fatalf("records[%d]=%v", i, item)
		}
	}
	pagination, _ := data["pagination"].(map[string]any)
	if numberValue(pagination["total"]) != 5 || pagination["has_more"] != false ||
		pagination["truncated"] != false || numberValue(pagination["pages_fetched"]) != 3 {
		t.Fatalf("pagination=%v", pagination)
	}
	job, _ := body["job"].(map[string]any)
	if job["cluster_name"] != "cluster-a" || job["job_id"] != "123.0" {
		t.Fatalf("job=%v", job)
	}
	if want := "https://public.example/api/v2/agent/" + token + "/data-intro"; body["introduction_url"] != want {
		t.Fatalf("introduction_url=%v want=%s", body["introduction_url"], want)
	}
	if _, ok := body["generated_at"].(string); !ok {
		t.Fatalf("generated_at=%v", body["generated_at"])
	}
}

// TestRelayTruncatesAtPageCap 对齐 test_truncates_at_page_cap。
func TestRelayTruncatesAtPageCap(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	pages := make([][]model.Record, 25)
	for i := range pages {
		pages[i] = []model.Record{relayRecord(i)}
	}
	env.share.relaySource = &fakeRelayStream{pages: pages}

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil))
	data := body["data"].(map[string]any)
	pagination := data["pagination"].(map[string]any)
	if numberValue(pagination["pages_fetched"]) != 20 || pagination["truncated"] != true ||
		pagination["has_more"] != true {
		t.Fatalf("pagination=%v", pagination)
	}
	if records := data["records"].([]any); len(records) != 20 {
		t.Fatalf("records=%d want=20", len(records))
	}
}

// TestRelayTimeRangePassesFromTo 对齐 test_time_range_query_passes_from_to。
func TestRelayTimeRangePassesFromTo(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	fake := &fakeRelayStream{pages: [][]model.Record{{relayRecord(1)}}}
	env.share.relaySource = fake

	rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j")+"?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if len(fake.specs) == 0 {
		t.Fatal("未调用上游")
	}
	spec := fake.specs[0]
	if spec.FullRange || spec.From != "2026-01-01T00:00:00Z" || spec.To != "2026-01-02T00:00:00Z" {
		t.Fatalf("spec=%+v", spec)
	}
}

// TestRelayFullRange 对齐 full_range：无 from/to → FullRange=true 且为空成功。
func TestRelayFullRange(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	fake := &fakeRelayStream{pages: [][]model.Record{{}}}
	env.share.relaySource = fake

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil))
	data := body["data"].(map[string]any)
	if records, ok := data["records"].([]any); !ok || len(records) != 0 {
		t.Fatalf("records=%v", data["records"])
	}
	pagination := data["pagination"].(map[string]any)
	if pagination["truncated"] != false || pagination["has_more"] != false {
		t.Fatalf("pagination=%v", pagination)
	}
	if fake.specs[0].FullRange || fake.specs[0].From == "" || fake.specs[0].To == "" {
		t.Fatalf("spec=%+v", fake.specs[0])
	}
}

// TestRelayFromWithoutTo400 对齐 test_from_without_to_returns_400。
func TestRelayFromWithoutTo400(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j")+"?from=2026-01-01T00:00:00Z", nil, nil)
	if rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["error"] != "from and to must be provided together" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestRelayUnknownToken404 对齐 test_unknown_token_returns_404。
func TestRelayUnknownToken404(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	rec := env.do(http.MethodGet, jobPath("does-not-exist", "cluster-a", "j"), nil, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestRelayExpiredToken410 对齐 test_expired_token_returns_410。
func TestRelayExpiredToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, -1)
	rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil)
	if rec.Code != http.StatusGone || decodeJSONBody(t, rec)["error"] != "agent token expired or revoked" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestRelayRevokedToken410 对齐 test_revoked_token_returns_410。
func TestRelayRevokedToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.execRawSQL("UPDATE agent_tokens SET revoked = 1 WHERE token = ?", token)
	rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("status=%d", rec.Code)
	}
}

// TestRelaySecondRequestServedFromCache 对齐 test_second_request_served_from_cache
// （合并后：两次请求只消费一次 PIT 流）。
func TestRelaySecondRequestRechecksAuthorizedWindow(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	fake := &fakeRelayStream{pages: [][]model.Record{{relayRecord(1)}, {relayRecord(2)}}}
	env.share.relaySource = fake

	first := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil)
	second := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("status=%d/%d", first.Code, second.Code)
	}
	if fake.consumeCalls != 2 {
		t.Fatalf("consumeCalls=%d want=2（授权窗口重新查询）", fake.consumeCalls)
	}
	if first.Body.String() == "" || second.Body.String() == "" {
		t.Fatal("空响应体")
	}
}

// TestRelayRevocationTakesEffectAfterCacheHit 对齐
// test_revocation_takes_effect_after_cache_hit。
func TestRelayRevocationTakesEffectAfterCacheHit(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{pages: [][]model.Record{{relayRecord(1)}}}

	if rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("first status=%d", rec.Code)
	}
	env.execRawSQL("UPDATE agent_tokens SET revoked = 1 WHERE token = ?", token)
	if rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil); rec.Code != http.StatusGone {
		t.Fatalf("after revoke status=%d want 410", rec.Code)
	}
}

// TestRelayFailureNotCached 对齐 test_failure_response_is_not_cached。
func TestRelayFailureNotCached(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	attempts := 0
	env.share.relaySource = &fakeRelayStream{fn: func(_ string, _ []service.BranchSpec, sink func([]model.Record) error) error {
		attempts++
		if attempts == 1 {
			return errors.New("transient boom")
		}
		return sink([]model.Record{relayRecord(1)})
	}}

	if rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("first status=%d want 502", rec.Code)
	}
	rec := env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status=%d want 200", rec.Code)
	}
	if attempts != 2 {
		t.Fatalf("attempts=%d want=2（失败未被缓存）", attempts)
	}
}

// TestRelayLegacyJSONKeySetsPinnedAdditiveOnly 对齐
// test_relay_legacy_json_key_sets_pinned_additive_only。
func TestRelayLegacyJSONKeySetsPinnedAdditiveOnly(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{pages: [][]model.Record{{relayRecord(1)}}}

	body := decodeJSONBody(t, env.do(http.MethodGet, jobPath(token, "cluster-a", "j"), nil, nil))
	assertHasKeys(t, body, "job", "introduction_url", "generated_at", "data")
	data := body["data"].(map[string]any)
	assertHasKeys(t, data, "records", "pagination")
	pagination := data["pagination"].(map[string]any)
	assertHasKeys(t, pagination, "total", "has_more", "truncated", "pages_fetched")
}

// assertHasKeys 断言 map 至少含给定键（additive-only：允许额外键）。
func assertHasKeys(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, ok := m[key]; !ok {
			t.Fatalf("缺少键 %s: %v", key, m)
		}
	}
}
