package difftest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// stubJSON 起一个回显固定响应体的 httptest 桩。
// FetchCase 按用例 expect 字段决定 JSON/NDJSON 解析方式，不依赖响应 Content-Type。
func stubJSON(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func baseOpts(b, tg string, vars map[string]string) Options {
	return Options{Baseline: b, Target: tg, Vars: vars, Timeout: 5 * time.Second}
}

// 场景①：两侧响应一致 → PASS。
func TestRunIdenticalResponsesPass(t *testing.T) {
	body := `{"data":{"host":"n1","cpu":1.5},"meta":{}}`
	rep := Run([]Case{{Name: "c1", Face: "frontend", Method: "GET", Path: "/api/v2/joblens/health", Expect: "json"}},
		baseOpts(stubJSON(t, body).URL, stubJSON(t, body).URL, nil))

	if len(rep.Cases) != 1 {
		t.Fatalf("cases = %d, want 1", len(rep.Cases))
	}
	c := rep.Cases[0]
	if c.Status != StatusPass {
		t.Fatalf("status = %q (err=%s diff=%+v), want pass", c.Status, c.Error, c.FirstDiff)
	}
	if c.BaselineStatus != 200 || c.TargetStatus != 200 {
		t.Fatalf("status codes = %d/%d, want 200/200", c.BaselineStatus, c.TargetStatus)
	}
	if c.FramesBaseline != 1 || c.FramesTarget != 1 {
		t.Fatalf("frames = %d/%d, want 1/1", c.FramesBaseline, c.FramesTarget)
	}
	if rep.HasBlocking() {
		t.Fatal("HasBlocking = true, want false")
	}
}

// 场景②：字段值差异 → FAIL，且报告首个差异的路径与两侧值。
func TestRunFieldDifferenceFails(t *testing.T) {
	b := stubJSON(t, `{"data":{"a":1,"nested":{"x":"keep"}},"meta":{}}`)
	tg := stubJSON(t, `{"data":{"a":2,"nested":{"x":"keep"}},"meta":{}}`)
	rep := Run([]Case{{Name: "c2", Face: "frontend", Path: "/x", Expect: "json"}}, baseOpts(b.URL, tg.URL, nil))

	c := rep.Cases[0]
	if c.Status != StatusFail {
		t.Fatalf("status = %q, want fail", c.Status)
	}
	if c.FirstDiff == nil {
		t.Fatal("first_diff = nil, want present")
	}
	if c.FirstDiff.Path != "frames[0].data.a" {
		t.Fatalf("first_diff.path = %q, want frames[0].data.a", c.FirstDiff.Path)
	}
	if c.FirstDiff.Baseline != "1" || c.FirstDiff.Target != "2" {
		t.Fatalf("first_diff values = %q vs %q, want 1 vs 2", c.FirstDiff.Baseline, c.FirstDiff.Target)
	}
	if !rep.HasBlocking() {
		t.Fatal("HasBlocking = false, want true")
	}
}

// 场景③：键序不同 + 白名单字段（默认 id/cursor/duration_ms/timestamp 及 extra_whitelist）值不同 → 归一化后 PASS。
func TestRunKeyOrderAndWhitelistPasses(t *testing.T) {
	b := stubJSON(t, `{"meta":{"duration_ms":11,"timestamp":"2026-09-18T01:00:00Z"},"data":{"items":[{"id":"aaa","v":1},{"id":"bbb","v":2}],"cursor":"c-1","request_id":"req-9"},"extra_field":{"trace":"t1"}}`)
	tg := stubJSON(t, `{"extra_field":{"trace":"t1"},"data":{"cursor":"c-999","items":[{"v":1,"id":"zzz"},{"v":2,"id":"yyy"}],"request_id":"req-9"},"meta":{"timestamp":"2026-09-18T09:00:00Z","duration_ms":42}}`)
	rep := Run([]Case{{
		Name: "c3", Face: "agent", Path: "/y", Expect: "json",
		ExtraWhitelist: []string{"request_id"},
	}}, baseOpts(b.URL, tg.URL, nil))

	c := rep.Cases[0]
	if c.Status != StatusPass {
		t.Fatalf("status = %q (diff=%+v), want pass after normalization", c.Status, c.FirstDiff)
	}
}

// 场景④：NDJSON 帧数不一致 → FAIL，first_diff 指向多出的第一帧。
func TestRunNDJSONFrameCountMismatchFails(t *testing.T) {
	b := stubJSON(t, "{\"type\":\"meta\"}\n{\"type\":\"records\",\"records\":[{\"host\":\"n1\"}]}\n{\"type\":\"done\",\"id\":\"cur-1\"}\n")
	tg := stubJSON(t, "{\"type\":\"meta\"}\n{\"type\":\"records\",\"records\":[{\"host\":\"n1\"}]}\n")
	rep := Run([]Case{{Name: "c4", Face: "thirdparty", Path: "/data/raw/stream", Expect: "ndjson"}},
		baseOpts(b.URL, tg.URL, nil))

	c := rep.Cases[0]
	if c.Status != StatusFail {
		t.Fatalf("status = %q, want fail", c.Status)
	}
	if c.FramesBaseline != 3 || c.FramesTarget != 2 {
		t.Fatalf("frames = %d/%d, want 3/2", c.FramesBaseline, c.FramesTarget)
	}
	if c.FirstDiff == nil || c.FirstDiff.Path != "frames[2]" {
		t.Fatalf("first_diff = %+v, want path frames[2]", c.FirstDiff)
	}
	if c.FirstDiff.Baseline == "<no frame>" || c.FirstDiff.Target != "<no frame>" {
		t.Fatalf("first_diff values = %q vs %q, want done-frame vs <no frame>", c.FirstDiff.Baseline, c.FirstDiff.Target)
	}
}

// 场景④补充：NDJSON 逐帧键序不同 + 白名单字段不同 → 归一化后 PASS。
func TestRunNDJSONFrameNormalizationPasses(t *testing.T) {
	b := stubJSON(t, "{\"type\":\"records\",\"id\":\"a1\",\"data\":{\"host\":\"n1\",\"cpu\":3}}\n{\"type\":\"done\",\"id\":\"c1\"}\n")
	tg := stubJSON(t, "{\"id\":\"b2\",\"data\":{\"cpu\":3,\"host\":\"n1\"},\"type\":\"records\"}\n{\"id\":\"c2\",\"type\":\"done\"}\n")
	rep := Run([]Case{{Name: "c4b", Face: "agent", Path: "/share/t/stream", Expect: "ndjson"}},
		baseOpts(b.URL, tg.URL, nil))

	if c := rep.Cases[0]; c.Status != StatusPass {
		t.Fatalf("status = %q (diff=%+v), want pass after per-frame normalization", c.Status, c.FirstDiff)
	}
}

// 场景⑤a：占位符缺失（未提供 -token）→ skip 并给出原因，不阻断整体。
func TestRunMissingPlaceholderSkips(t *testing.T) {
	srv := stubJSON(t, `{}`)
	rep := Run([]Case{
		{Name: "c5-token", Face: "agent", Path: "/api/v2/share/{token}", Expect: "json"},
		{Name: "c5-both", Face: "thirdparty", Path: "/data/raw", Query: map[string]string{"cluster": "{cluster}", "job": "{job}"}, Expect: "json"},
	}, baseOpts(srv.URL, srv.URL, map[string]string{"job": "172.0"}))

	if rep.Cases[0].Status != StatusSkip {
		t.Fatalf("case0 status = %q, want skip", rep.Cases[0].Status)
	}
	if !strings.Contains(rep.Cases[0].SkipReason, "{token}") {
		t.Fatalf("skip_reason = %q, want mention {token}", rep.Cases[0].SkipReason)
	}
	if rep.Cases[1].Status != StatusSkip {
		t.Fatalf("case1 status = %q, want skip", rep.Cases[1].Status)
	}
	if rep.Summary.Skip != 2 || rep.Summary.Total != 2 {
		t.Fatalf("summary = %+v, want skip=2 total=2", rep.Summary)
	}
	if rep.HasBlocking() {
		t.Fatal("skip 不应阻断：HasBlocking = true, want false")
	}
}

// 场景⑤b：占位符齐全 → 正常执行（{token} 展开进 path）。
func TestRunPlaceholderExpanded(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	rep := Run([]Case{{Name: "c5c", Face: "agent", Path: "/api/v2/share/{token}", Expect: "json"}},
		baseOpts(srv.URL, srv.URL, map[string]string{"token": "tk-42"}))

	if rep.Cases[0].Status != StatusPass {
		t.Fatalf("status = %q, want pass", rep.Cases[0].Status)
	}
	if gotPath != "/api/v2/share/tk-42" {
		t.Fatalf("request path = %q, want /api/v2/share/tk-42", gotPath)
	}
}

// HTTP 状态码不一致 → FAIL，first_diff.path = http_status。
func TestRunStatusMismatchFails(t *testing.T) {
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":null,"meta":{}}`))
	}))
	t.Cleanup(b.Close)
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"code":"upstream","message":"bad gateway"}}`))
	}))
	t.Cleanup(tg.Close)

	rep := Run([]Case{{Name: "c6", Path: "/z", Expect: "json"}}, baseOpts(b.URL, tg.URL, nil))
	c := rep.Cases[0]
	if c.Status != StatusFail || c.FirstDiff == nil || c.FirstDiff.Path != "http_status" {
		t.Fatalf("result = %+v, want fail with first_diff.path=http_status", c)
	}
}

// 基线不可达 → error（区别于 fail），整体 HasBlocking。
func TestRunBaselineUnreachableErrors(t *testing.T) {
	tg := stubJSON(t, `{}`)
	rep := Run([]Case{{Name: "c7", Path: "/z", Expect: "json"}},
		baseOpts("http://127.0.0.1:1", tg.URL, nil))

	c := rep.Cases[0]
	if c.Status != StatusError {
		t.Fatalf("status = %q, want error", c.Status)
	}
	if !strings.Contains(c.Error, "baseline") {
		t.Fatalf("error = %q, want mention baseline", c.Error)
	}
}

// NDJSON 单行超上限（8MiB）→ 报错而非吞帧。
func TestRunNDJSONLineTooLongErrors(t *testing.T) {
	huge := `{"type":"records","padding":"` + strings.Repeat("x", MaxLineBytes) + `"}`
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(huge + "\n"))
	}))
	t.Cleanup(tg.Close)
	b := stubJSON(t, "{}\n")

	rep := Run([]Case{{Name: "c8", Path: "/s", Expect: "ndjson"}}, baseOpts(b.URL, tg.URL, nil))
	if rep.Cases[0].Status != StatusError {
		t.Fatalf("status = %q (err=%s), want error", rep.Cases[0].Status, rep.Cases[0].Error)
	}
}

// POST 用例带 JSON body：两侧收到相同 body 且响应一致 → PASS。
func TestRunPostBodyPasses(t *testing.T) {
	var bodies []string
	handler := func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(buf))
		_, _ = w.Write([]byte(`{"data":{"ok":true},"meta":{}}`))
	}
	b := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(b.Close)
	tg := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(tg.Close)

	rep := Run([]Case{{
		Name: "c9", Face: "frontend", Method: "POST", Path: "/api/v2/joblens/job_is_monitoring",
		Body: []byte(`{"job":"{job}","cluster":"htcondor01"}`), Expect: "json",
	}}, baseOpts(b.URL, tg.URL, map[string]string{"job": "172.0"}))

	if rep.Cases[0].Status != StatusPass {
		t.Fatalf("status = %q (diff=%+v), want pass", rep.Cases[0].Status, rep.Cases[0].FirstDiff)
	}
	if len(bodies) != 2 || bodies[0] != bodies[1] || bodies[0] != `{"job":"172.0","cluster":"htcondor01"}` {
		t.Fatalf("bodies = %q, want both sides identical expanded body", bodies)
	}
}

// -target 缺省时指向 baseline 自检（Phase 0 模式）。
func TestRunTargetDefaultsToBaseline(t *testing.T) {
	srv := stubJSON(t, `{"data":1,"meta":{}}`)
	rep := Run([]Case{{Name: "c10", Path: "/h", Expect: "json"}},
		Options{Baseline: srv.URL, Vars: nil, Timeout: 5 * time.Second})

	if rep.Target != srv.URL {
		t.Fatalf("report.target = %q, want baseline %q", rep.Target, srv.URL)
	}
	if rep.Cases[0].Status != StatusPass {
		t.Fatalf("status = %q, want pass", rep.Cases[0].Status)
	}
}
