package vizapi

import (
	"bufio"
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

// streamPath 与 RegisterStreamRoutes 注册的路径一致（挂 /api/v2 组后）。
const streamPath = "/api/v2/joblens/job_monitor_data/stream"

// validStreamBody 基础合法请求体（legacy 平铺 outputs 路径）。
const validStreamBody = `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","outputs":["job_cpu"]}`

// fakeRecordStream 可注入的进程内上游，替代 QueryService/ES。
type fakeRecordStream struct {
	fn func(ctx context.Context, branches []detail.BranchPlan, yield func(detail.BranchEvent, error) bool)
}

func (f *fakeRecordStream) Messages(ctx context.Context, branches []detail.BranchPlan) iter.Seq2[detail.BranchEvent, error] {
	return func(yield func(detail.BranchEvent, error) bool) {
		f.fn(ctx, branches, yield)
	}
}

// slurmCluster 构造 slurm 集群 scheme（slurm 的 routed_cluster 直接用请求名）。
func slurmCluster(name string) map[string]any {
	return map[string]any{
		"cluster_name": name,
		"cluster_type": "slurm",
		"tags":         []string{"tag"},
		"enabled":      true,
		"extra":        map[string]any{"es_url": "http://es.invalid:9200"},
	}
}

// condorCluster 构造 condor 集群 scheme（tags 决定 routed_cluster 结果）。
func condorCluster(name string, tags []string) map[string]any {
	return map[string]any{
		"cluster_name": name,
		"cluster_type": "condor",
		"tags":         tags,
		"enabled":      true,
		"extra":        map[string]any{"es_url": "http://es.invalid:9200"},
	}
}

// newStreamTestServer 用 fake 集群管理 API 装配路由引擎，返回 handler 供测试注入上游。
func newStreamTestServer(t *testing.T, viz config.VizConfig, clusters []map[string]any) (*gin.Engine, *streamHandler) {
	t.Helper()
	if viz.AuthMode == "" {
		viz.AuthMode = "disabled"
	}
	clusterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": clusters, "total": len(clusters)})
	}))
	t.Cleanup(clusterSrv.Close)

	mgr := cluster.NewManager(clusterSrv.URL, 5*time.Minute)
	if err := mgr.InitialFetch(context.Background()); err != nil {
		t.Fatalf("cluster manager InitialFetch: %v", err)
	}
	h := newStreamHandler(StreamDeps{Config: &config.Config{Viz: viz}, Cluster: mgr})
	h.deps.Jobs = jobs.NewService(h.deps.Config, mgr, nil)
	h.deps.Jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: id, Owner: auth.FallbackUser(viz.AuthMode).Username, QueueTime: "2020-01-01T00:00:00Z", Raw: map[string]any{"jobId": id}}, nil
	}
	// 详情流默认作业可见：测试按需覆盖为不可见以验证 403 分支。
	h.jobVisible = func(context.Context, string, string, string, []string, *string) (bool, error) {
		return true, nil
	}
	engine := gin.New()
	h.register(engine.Group("/api/v2"))
	return engine, h
}

// doneUpstream 返回仅含一个完整 Done 的 fake 上游（meta 由聚合层发出）。
func doneUpstream() *fakeRecordStream {
	return &fakeRecordStream{fn: func(_ context.Context, _ []detail.BranchPlan, yield func(detail.BranchEvent, error) bool) {
		yield(detail.BranchEvent{Done: &detail.StreamDone{Complete: true, StopReason: "exhausted"}}, nil)
	}}
}

func postStream(t *testing.T, engine *gin.Engine, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, streamPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func decodeDetail(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是 JSON 对象: %v\nbody=%q", err, rec.Body.String())
	}
	return body
}

func ndjsonTypes(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	types := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		var frame struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("非 NDJSON 帧: %v\nline=%q", err, line)
		}
		types = append(types, frame.Type)
	}
	return types
}

// TestStreamNoSession401 移植 test_stream_authorized_http 的 401 语义：
// external_ticket 模式无 session cookie → {"detail":"No valid session"}。
func TestStreamNoSession401(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{AuthMode: "external_ticket"}, []map[string]any{slurmCluster("c")})
	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码应为 401, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "No valid session" {
		t.Fatalf("401 detail 不符: %v", detailMsg)
	}
}

// TestStreamInvalidWindow422 移植窗口校验：start >= end → 422 invalid time window。
func TestStreamInvalidWindow422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:01:00Z","end_time":"2026-01-01T00:00:00Z","outputs":["job_cpu"]}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "invalid time window" {
		t.Fatalf("422 detail 不符: %v", detailMsg)
	}
}

// TestStreamDuplicateChartID422 移植 v2 图级校验：重复 chart_id → 422。
func TestStreamDuplicateChartID422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	chart := `{"chart_id":"dup","outputs":{"job_cpu":"resources"},"from":"2026-01-01T00:00:10Z","to":"2026-01-01T00:00:50Z","mode":"raw"}`
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","charts":[` + chart + `,` + chart + `]}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "duplicate chart_id" {
		t.Fatalf("422 detail 不符: %v", detailMsg)
	}
}

// TestStreamChartOutsideWindow422 图窗必须落在 [start_time, end_time] 内。
func TestStreamChartOutsideWindow422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	chart := `{"chart_id":"a","outputs":{"job_cpu":"resources"},"from":"2025-12-31T23:59:00Z","to":"2026-01-01T00:00:50Z","mode":"raw"}`
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","charts":[` + chart + `]}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "chart window outside request window" {
		t.Fatalf("422 detail 不符: %v", detailMsg)
	}
}

// TestStreamEmptySelection422 移植 legacy 路径：sections=[]/outputs=[] → empty selection。
func TestStreamEmptySelection422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","sections":[],"outputs":[]}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "empty selection" {
		t.Fatalf("422 detail 不符: %v", detailMsg)
	}
}

// TestStreamUnknownOutput422 legacy 路径未知 output → unknown or excluded outputs。
func TestStreamUnknownOutput422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","outputs":["invented"]}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "unknown or excluded outputs" {
		t.Fatalf("422 detail 不符: %v", detailMsg)
	}
}

// TestStreamMaxPointsRange422 max_points 超出 2..10000 → 422（对齐 Field(ge=2, le=10000)）。
func TestStreamMaxPointsRange422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","outputs":["job_cpu"],"max_points":1}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestStreamUnknownField422 extra=forbid：未声明字段 → 422。
func TestStreamUnknownField422(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	body := `{"jobId":"j","cluster_name":"c","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","outputs":["job_cpu"],"surprise":1}`
	rec := postStream(t, engine, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("状态码应为 422, got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestStreamForbiddenNoClusterTags condor 集群解析出空 tag → 403 no authorized cluster tags。
func TestStreamForbiddenNoClusterTags(t *testing.T) {
	engine, _ := newStreamTestServer(t, config.VizConfig{}, []map[string]any{condorCluster("c", []string{})})
	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("状态码应为 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "job is not visible" {
		t.Fatalf("403 detail 不符: %v", detailMsg)
	}
}

// TestStreamJobNotVisible403 移植 streaming.py:224-231：集群解析后作业不可见 →
// 流前 403 {"detail":"job is not visible"}（非 error 帧）。
func TestStreamJobNotVisible403(t *testing.T) {
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	h.deps.Jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
		return nil, nil
	}
	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("状态码应为 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	if detailMsg := decodeDetail(t, rec)["detail"]; detailMsg != "job is not visible" {
		t.Fatalf("403 detail 不符: %v", detailMsg)
	}
}

// TestStreamJobVisibleProceeds visible=true 时可见性检查放行，且入参为请求原始
// cluster_name / jobId 与会话归属（disabled 模式 → anonymous）。
func TestStreamJobVisibleProceeds(t *testing.T) {
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	var gotCluster, gotUser, gotJob string
	h.deps.Jobs.LookupJobFunc = func(_ context.Context, rc *jobs.ResolvedCluster, _, jobID string) (*scheduler.Job, error) {
		gotCluster, gotUser, gotJob = rc.Name, "anonymous", jobID
		return &scheduler.Job{JobID: jobID, Owner: "anonymous", QueueTime: "2020-01-01T00:00:00Z"}, nil
	}
	h.newUpstream = func(_ string, _ string) detail.RecordStream { return doneUpstream() }

	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码应为 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if gotCluster != "c" || gotUser != "anonymous" || gotJob != "j" {
		t.Fatalf("可见性入参不符: cluster=%s user=%q job=%s", gotCluster, gotUser, gotJob)
	}
}

func TestStreamCondorClusterNameContainingCommaRemainsSingleUpstream(t *testing.T) {
	// Given：生产中的逻辑 Condor 集群名自身包含逗号。
	const clusterName = "cm01.ihep.ac.cn, schedd04.ihep.ac.cn"
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{condorCluster(clusterName, []string{"schedd10"})})
	seen := []string{}
	h.newUpstream = func(clusterRef string, _ string) detail.RecordStream {
		seen = append(seen, clusterRef)
		return doneUpstream()
	}
	body := `{"jobId":"j","cluster_name":"` + clusterName + `","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T00:01:00Z","outputs":["job_cpu"]}`

	// When：详情流完成一次授权查询。
	rec := postStream(t, engine, body)

	// Then：逗号属于集群名，不得被误拆为两个上游。
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码应为 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	want := []string{clusterName + ":schedd10"}
	if !slices.Equal(seen, want) {
		t.Fatalf("upstreams=%v want=%v", seen, want)
	}
}

// TestStreamAdmission429 流前准入拒绝 → 429 + Retry-After: 2 + {"error":"AdmissionError"}。
func TestStreamAdmission429(t *testing.T) {
	engine, h := newStreamTestServer(t, config.VizConfig{StreamAdmissionTotal: 1}, []map[string]any{slurmCluster("c")})
	filler := detail.QueryIdentity{Subject: "filler", Cluster: "c", Lane: detail.LaneDetail}
	if err := h.admission.Enter(filler); err != nil {
		t.Fatalf("预占准入失败: %v", err)
	}
	defer h.admission.Leave(filler)

	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("状态码应为 429, got %d body=%s", rec.Code, rec.Body.String())
	}
	if ra := rec.Header().Get("Retry-After"); ra != "2" {
		t.Fatalf("Retry-After 应为 2, got %q", ra)
	}
	if errKind := decodeDetail(t, rec)["error"]; errKind != "AdmissionError" {
		t.Fatalf("429 error kind 不符: %v", errKind)
	}
}

// TestStreamSuccessHeadersAndFrames 成功响应：200 + NDJSON 头 + meta/done 帧。
func TestStreamSuccessHeadersAndFrames(t *testing.T) {
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	h.newUpstream = func(_ string, _ string) detail.RecordStream { return doneUpstream() }

	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码应为 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("Content-Type 不符: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control 不符: %q", cc)
	}
	if xab := rec.Header().Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("X-Accel-Buffering 不符: %q", xab)
	}
	types := ndjsonTypes(t, rec)
	if len(types) != 2 || types[0] != "meta" || types[1] != "done" {
		t.Fatalf("帧序列应为 [meta done], got %v\nbody=%s", types, rec.Body.String())
	}
}

// TestStreamScalarSourceFromEnv 移植 test_stream_authorized_http 对
// JOBLENS_STREAM_SCALAR_SOURCE 的依赖：meta.scalar_source 应原样透传。
func TestStreamScalarSourceFromEnv(t *testing.T) {
	t.Setenv("JOBLENS_STREAM_SCALAR_SOURCE", "timeseries")
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	h.newUpstream = func(_ string, _ string) detail.RecordStream { return doneUpstream() }

	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码应为 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	first := strings.SplitN(strings.TrimSpace(rec.Body.String()), "\n", 2)[0]
	var meta struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(first), &meta); err != nil {
		t.Fatalf("meta 帧解析失败: %v", err)
	}
	if got := meta.Data["scalar_source"]; got != "timeseries" {
		t.Fatalf("meta.scalar_source 应为 timeseries, got %v", got)
	}
}

// TestStreamPostStartErrorFrame 流已开始后上游失败：HTTP 200 + error 帧后终止。
func TestStreamPostStartErrorFrame(t *testing.T) {
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	h.newUpstream = func(_ string, _ string) detail.RecordStream {
		return &fakeRecordStream{fn: func(_ context.Context, _ []detail.BranchPlan, yield func(detail.BranchEvent, error) bool) {
			yield(detail.BranchEvent{}, &detail.ProtocolError{Kind: "logical_request_budget"})
		}}
	}

	rec := postStream(t, engine, validStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("流已开始后状态应保持 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "{\"type\": \"error\", \"data\": {\"kind\": \"logical_request_budget\", \"message\": \"stream incomplete\"}}") {
		t.Fatalf("缺少 error 帧或形状不符:\n%s", body)
	}
	types := ndjsonTypes(t, rec)
	if types[len(types)-1] != "error" {
		t.Fatalf("最后一帧应为 error, got %v", types)
	}
}

// TestStreamDisconnectCancelsPipeline 客户端断连必须取消管线（ctx 传播）且无残留 goroutine。
func TestStreamDisconnectCancelsPipeline(t *testing.T) {
	engine, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{slurmCluster("c")})
	canceled := make(chan struct{})
	var closed atomic.Bool
	h.newUpstream = func(_ string, _ string) detail.RecordStream {
		return &fakeRecordStream{fn: func(ctx context.Context, _ []detail.BranchPlan, _ func(detail.BranchEvent, error) bool) {
			<-ctx.Done()
			if closed.CompareAndSwap(false, true) {
				close(canceled)
			}
		}}
	}

	srv := httptest.NewServer(engine)
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	baseline := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+streamPath, strings.NewReader(validStreamBody))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("读取首帧失败: %v", err)
	}
	if !strings.Contains(line, `"type":"meta"`) {
		t.Fatalf("首帧应为 meta, got %q", line)
	}

	// 客户端断连：取消请求上下文并关闭连接。
	cancel()
	_ = resp.Body.Close()

	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("管线未观察到客户端取消（ctx 未传播）")
	}

	// goroutine 泄漏检查：等待处理 goroutine 退出（容忍测试框架自身波动）。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+3 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("疑似 goroutine 泄漏: baseline=%d now=%d", baseline, runtime.NumGoroutine())
}

// TestChartOutputOrder PreserveJSONKeyOrder 图级 outputs 键序应从原始 JSON 提取，
// 以对齐 Python dict 插入序（DecodeChartRequest 解码成 map 会丢失）。
func TestChartOutputOrder(t *testing.T) {
	raw := []byte(`{"chart_id":"a","outputs":{"job_mem":"resources","job_cpu":"resources"},"from":"2026-01-01T00:00:00Z","to":"2026-01-01T00:01:00Z"}`)
	order := chartOutputOrder(raw)
	want := []string{"job_mem", "job_cpu"}
	if len(order) != len(want) {
		t.Fatalf("键序长度不符: %v", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("键序不符: got=%v want=%v", order, want)
		}
	}
}
