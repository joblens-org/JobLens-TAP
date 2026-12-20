package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeProfileNode 为 profile 中继提供最小节点面：jobs/list、jobs/get、v1 relay。
type fakeProfileNode struct {
	mu           sync.Mutex
	listBody     string
	detailBody   string
	detailStatus int
	listStatus   int
	streamStatus int
	streamHeader string
	streamBody   string
	// streamErrorBody 是流前失败时节点返回的正文（v1 relay 的 {code,message}）。
	streamErrorBody string
	// capabilitiesBody / collectorsBody / routesBody 供能力发现接口使用。
	capabilitiesBody string
	collectorsBody   string
	routesBody       string

	listQuery  string
	detailPath string
	streamPath string
	streamQs   string
	tokens     []string
}

func (f *fakeProfileNode) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/joblens/v2/profile/routes", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tokens = append(f.tokens, r.Header.Get(AgentTokenHeader))
		body := f.routesBody
		f.mu.Unlock()
		if body == "" {
			body = `{"status":"ok","routes":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("/joblens/v2/capabilities", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tokens = append(f.tokens, r.Header.Get(AgentTokenHeader))
		body := f.capabilitiesBody
		f.mu.Unlock()
		if body == "" {
			body = `{"status":"ok","profile_stream_ready":true,"profile_stream_version":1}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("/joblens/collectors/status", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tokens = append(f.tokens, r.Header.Get(AgentTokenHeader))
		body := f.collectorsBody
		f.mu.Unlock()
		if body == "" {
			body = `{"status":"ok","collectors":[
				{"name":"basic_profile","scope":"job","state":"idle","has_error":false,"job_count":0,"period_ms":1000,"last_error":""},
				{"name":"cpumem_collector","scope":"job","state":"running","has_error":false,"job_count":1,"period_ms":1000}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("/joblens/v2/captures/capabilities", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tokens = append(f.tokens, r.Header.Get(AgentTokenHeader))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok","protocol_version":1,"capture_protocol_version":1,"limits":{"max_active":4,"max_slots":16,"max_records":64,"max_record_bytes":65536,"retention_seconds":300},"follow_supported":true,"follow_max_readers":2}`)
	})
	mux.HandleFunc("/joblens/v2/jobs", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.listQuery = r.URL.RawQuery
		f.tokens = append(f.tokens, r.Header.Get(AgentTokenHeader))
		status := f.listStatus
		body := f.listBody
		f.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("/joblens/v2/jobs/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tokens = append(f.tokens, r.Header.Get(AgentTokenHeader))
		if strings.HasSuffix(r.URL.Path, "/profile/stream") {
			f.streamPath = r.URL.Path
			f.streamQs = r.URL.RawQuery
			status := f.streamStatus
			if status == 0 {
				status = http.StatusOK
			}
			if status == http.StatusOK {
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.Header().Set("X-JobLens-Stream-Id", f.streamHeader)
			}
			w.WriteHeader(status)
			if status == http.StatusOK {
				_, _ = io.WriteString(w, f.streamBody)
			} else if f.streamErrorBody != "" {
				_, _ = io.WriteString(w, f.streamErrorBody)
			}
			f.mu.Unlock()
			return
		}
		f.detailPath = r.URL.Path
		status := f.detailStatus
		body := f.detailBody
		f.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestProfileRelayResolvesNativeJobToLocalExecution(t *testing.T) {
	node := &fakeProfileNode{
		listBody: `{"status":"ok","records":[
			{"JobID":"41","JobNativeID":"517.0","scheduler_type":"condor"},
			{"JobID":"42","JobNativeID":"517.1","scheduler_type":"condor"}]}`,
		detailBody: `{"JobID":"41","JobNativeID":"517.0","execution_id":"aabbcc"}`,
	}
	srv := node.server(t)

	ref, err := NewProfileRelay().ResolveJob(context.Background(), srv.URL, "tok", "condor", "517.0")
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if ref.JobID != "41" || ref.ExecutionID != "aabbcc" {
		t.Fatalf("resolved ref = %+v", ref)
	}
	if !strings.Contains(node.listQuery, "JobNativeID=517.0") ||
		!strings.Contains(node.listQuery, "scheduler_type=condor") ||
		!strings.Contains(node.listQuery, "state=active") {
		t.Fatalf("jobs/list query lost the selector: %s", node.listQuery)
	}
	if node.detailPath != "/joblens/v2/jobs/41" {
		t.Fatalf("jobs/get path = %s", node.detailPath)
	}
	for _, token := range node.tokens {
		if token != "tok" {
			t.Fatalf("X-JobLens-Token not injected on every call: %v", node.tokens)
		}
	}
}

func TestProfileRelayRefusesUnverifiedOrAmbiguousExecution(t *testing.T) {
	tests := []struct {
		name       string
		listBody   string
		detailBody string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "zero target",
			listBody:   `{"status":"ok","records":[]}`,
			wantStatus: http.StatusConflict,
			wantCode:   "execution_unverified",
		},
		{
			name: "two targets",
			listBody: `{"status":"ok","records":[
				{"JobID":"41","JobNativeID":"517.0"},
				{"JobID":"42","JobNativeID":"517.0"}]}`,
			wantStatus: http.StatusConflict,
			wantCode:   "ambiguous_target",
		},
		{
			name:       "execution id missing",
			listBody:   `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0"}]}`,
			detailBody: `{"JobID":"41","JobNativeID":"517.0"}`,
			wantStatus: http.StatusConflict,
			wantCode:   "execution_unverified",
		},
		{
			name:       "execution changed mid-resolution",
			listBody:   `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0"}]}`,
			detailBody: `{"JobID":"41","JobNativeID":"517.9","execution_id":"aabbcc"}`,
			wantStatus: http.StatusConflict,
			wantCode:   "execution_unverified",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &fakeProfileNode{listBody: tt.listBody, detailBody: tt.detailBody}
			srv := node.server(t)
			_, err := NewProfileRelay().ResolveJob(context.Background(), srv.URL, "", "condor", "517.0")
			relayErr, ok := err.(*ProfileRelayError)
			if !ok {
				t.Fatalf("error = %v, want ProfileRelayError", err)
			}
			if relayErr.Status != tt.wantStatus || relayErr.Code != tt.wantCode {
				t.Fatalf("error = %d/%s, want %d/%s", relayErr.Status, relayErr.Code, tt.wantStatus, tt.wantCode)
			}
		})
	}
}

func TestProfileRelayStreamsNDJSONWithIdentityHeader(t *testing.T) {
	node := &fakeProfileNode{
		streamHeader: "s_abc",
		streamBody:   `{"type":"meta","job_id":"41"}` + "\n" + `{"type":"profile","sequence":1}` + "\n",
	}
	srv := node.server(t)

	resp, err := NewProfileRelay().OpenStream(context.Background(), srv.URL, "tok", "41", "exec-A", "basic_profile", "ndjson")
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if got, want := string(body), node.streamBody; got != want {
		t.Fatalf("relayed bytes = %q, want %q", got, want)
	}
	if node.streamPath != "/joblens/v2/jobs/41/profile/stream" {
		t.Fatalf("stream path = %s", node.streamPath)
	}
	for _, want := range []string{"execution_id=exec-A", "collector_name=basic_profile", "format=ndjson"} {
		if !strings.Contains(node.streamQs, want) {
			t.Fatalf("stream query %q lost %q", node.streamQs, want)
		}
	}
	if node.tokens[len(node.tokens)-1] != "tok" {
		t.Fatalf("stream X-JobLens-Token = %v", node.tokens)
	}
	if resp.Header.Get("X-JobLens-Stream-Id") != "s_abc" {
		t.Fatalf("stream id header lost")
	}
}

// v1 relay 的真实状态码与正文 code 组合（J:trigger/api/profile_stream.py:43-55
// 的 _CORE_ERROR_HTTP 与 register 内 _error 调用点）。Spectra 必须按 code 区分
// “实例/作业不存在”“路由未配置”“采样源被占”“节点不可用”，不能只看状态码。
func TestProfileRelayMapsUpstreamFailures(t *testing.T) {
	tests := []struct {
		name       string
		upstream   int
		body       string
		wantStatus int
		wantCode   string
		retryable  bool
	}{
		{"invalid_request", http.StatusBadRequest, `{"code":"invalid_request","message":"invalid_request"}`, http.StatusBadRequest, "invalid_request", false},
		{"handler auth", http.StatusUnauthorized, `{"code":"unauthorized","message":"unauthorized"}`, http.StatusServiceUnavailable, "dependency_unavailable", false},
		{"bad method", http.StatusMethodNotAllowed, `{"code":"method_not_allowed","message":"method_not_allowed"}`, http.StatusServiceUnavailable, "dependency_unavailable", false},
		{"unknown collector", http.StatusNotFound, `{"code":"not_found","message":"not_found"}`, http.StatusNotFound, "profile_not_found", false},
		{"old node unknown route", http.StatusNotFound, `<html>404 Not Found</html>`, http.StatusServiceUnavailable, "dependency_unavailable", false},
		{"route unconfigured", http.StatusConflict, `{"code":"stream_route_unconfigured","message":"stream_route_unconfigured"}`, http.StatusConflict, "profile_unavailable", false},
		{"source busy", http.StatusConflict, `{"code":"stream_busy","message":"stream_busy"}`, http.StatusConflict, "lease_conflict", true},
		{"execution mismatch", http.StatusConflict, `{"code":"execution_mismatch","message":"execution_mismatch"}`, http.StatusConflict, "execution_unverified", false},
		{"execution unverified", http.StatusConflict, `{"code":"execution_unverified","message":"execution_unverified"}`, http.StatusConflict, "execution_unverified", false},
		{"stream expired", http.StatusConflict, `{"code":"stream_expired","message":"stream_expired"}`, http.StatusGone, "lease_expired", false},
		{"quota", http.StatusTooManyRequests, `{"code":"profile_quota_exceeded","message":"profile_quota_exceeded"}`, http.StatusTooManyRequests, "rate_limited", true},
		{"invalid meta", http.StatusBadGateway, `{"code":"invalid_stream_meta","message":"invalid_stream_meta"}`, http.StatusBadGateway, "invalid_upstream", false},
		{"stream unavailable", http.StatusServiceUnavailable, `{"code":"stream_unavailable","message":"stream_unavailable"}`, http.StatusServiceUnavailable, "dependency_unavailable", false},
		{"capacity", http.StatusServiceUnavailable, `{"code":"profile_capacity_unavailable","message":"profile_capacity_unavailable"}`, http.StatusServiceUnavailable, "dependency_unavailable", false},
		{"reader not ready", http.StatusServiceUnavailable, `{"code":"reader_not_ready","message":"reader_not_ready"}`, http.StatusServiceUnavailable, "dependency_unavailable", false},
		{"handshake timeout", http.StatusGatewayTimeout, `{"code":"stream_handshake_timeout","message":"stream_handshake_timeout"}`, http.StatusGatewayTimeout, "upstream_timeout", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &fakeProfileNode{streamStatus: tt.upstream, streamErrorBody: tt.body}
			srv := node.server(t)
			_, err := NewProfileRelay().OpenStream(context.Background(), srv.URL, "", "41", "exec-A", "basic_profile", "ndjson")
			relayErr, ok := err.(*ProfileRelayError)
			if !ok {
				t.Fatalf("error = %v, want ProfileRelayError", err)
			}
			if relayErr.Status != tt.wantStatus || relayErr.Code != tt.wantCode || relayErr.Retryable != tt.retryable {
				t.Fatalf("mapped = %d/%s/%v, want %d/%s/%v",
					relayErr.Status, relayErr.Code, relayErr.Retryable, tt.wantStatus, tt.wantCode, tt.retryable)
			}
			// 上游正文绝不进入对外错误。
			if strings.Contains(relayErr.Message, "stream_") || strings.Contains(relayErr.Message, "<html>") {
				t.Fatalf("upstream body leaked into the public message: %q", relayErr.Message)
			}
		})
	}
}

// 两个客户端都不能跟随重定向：节点令牌只允许发给经核准的节点。
func TestProfileRelayNeverFollowsRedirects(t *testing.T) {
	var leaked atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(AgentTokenHeader) != "" {
			leaked.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()

	relay := NewProfileRelay()
	if _, err := relay.ResolveJob(context.Background(), redirector.URL, "tok", "condor", "517.0"); err == nil {
		t.Fatal("control request followed a redirect instead of failing")
	}
	if _, err := relay.OpenStream(context.Background(), redirector.URL, "tok", "41", "exec-A", "basic_profile", "ndjson"); err == nil {
		t.Fatal("stream request followed a redirect instead of failing")
	}
	if got := leaked.Load(); got != 0 {
		t.Fatalf("redirect target received %d requests carrying X-JobLens-Token", got)
	}
}

func TestProfileRelayReadsProfileRoutes(t *testing.T) {
	node := &fakeProfileNode{routesBody: `{"status":"ok","routes":[{
		"name":"profile_wired","type":"PointCountCollector","scope":"job","trigger":"periodic",
		"config_name":"profile_wired_config","route_ok":true,"route_error":"",
		"channels":[
			{"name":"document","kind":"document","carries_observation_window":true,
			 "writers":[{"name":"profile_stream","type":"StreamWriter"}],
			 "direct_writer":"profile_stream","stream":true,"formats":["ndjson"]},
			{"name":"text","kind":"text","carries_observation_window":false,
			 "writers":[{"name":"file_writer","type":"FileWriter"}],
			 "direct_writer":null,"stream":false,"formats":[]}]}]}`}
	srv := node.server(t)

	routes, err := NewProfileRelay().ProfileRoutes(context.Background(), srv.URL, "tok")
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	if len(routes) != 1 || routes[0].Name != "profile_wired" || !routes[0].RouteOK {
		t.Fatalf("routes = %+v", routes)
	}
	doc := routes[0].Channels[0]
	if !doc.Stream || doc.DirectWriter == nil || *doc.DirectWriter != "profile_stream" ||
		len(doc.Formats) != 1 || doc.Formats[0] != "ndjson" || !doc.CarriesObservationWindow {
		t.Fatalf("document channel = %+v", doc)
	}
	if text := routes[0].Channels[1]; text.Stream || text.DirectWriter != nil || len(text.Formats) != 0 {
		t.Fatalf("text channel = %+v", text)
	}
	if got := node.tokens[len(node.tokens)-1]; got != "tok" {
		t.Fatalf("X-JobLens-Token on routes = %q", got)
	}
}

func TestProfileRelayReadsNodeCapabilitiesAndCollectors(t *testing.T) {
	node := &fakeProfileNode{
		capabilitiesBody: `{"status":"ok","profile_stream_ready":true,"profile_stream_version":1}`,
		collectorsBody: `{"status":"ok","collectors":[
			{"name":"basic_profile","scope":"job","state":"idle","has_error":false,"job_count":0,"period_ms":1000,"last_error":""}]}`,
	}
	srv := node.server(t)
	relay := NewProfileRelay()

	caps, err := relay.Capabilities(context.Background(), srv.URL, "tok")
	if err != nil {
		t.Fatalf("capabilities: %v", err)
	}
	if !caps.ProfileStreamReady || caps.ProfileStreamVersion != 1 {
		t.Fatalf("capabilities = %+v", caps)
	}
	collectors, err := relay.CollectorStatus(context.Background(), srv.URL, "tok")
	if err != nil {
		t.Fatalf("collectors: %v", err)
	}
	if len(collectors) != 1 || collectors[0].Name != "basic_profile" || collectors[0].PeriodMS != 1000 {
		t.Fatalf("collectors = %+v", collectors)
	}
	for _, token := range node.tokens {
		if token != "tok" {
			t.Fatalf("X-JobLens-Token not injected on capability reads: %v", node.tokens)
		}
	}
}

// 成功状态却没带 X-JobLens-Stream-Id：绝不能把无身份的上游当成可中继的流。
func TestProfileRelayRejectsStreamWithoutIdentityHeader(t *testing.T) {
	node := &fakeProfileNode{streamBody: "{}\n"}
	srv := node.server(t)

	_, err := NewProfileRelay().OpenStream(context.Background(), srv.URL, "", "41", "exec-A", "basic_profile", "ndjson")
	relayErr, ok := err.(*ProfileRelayError)
	if !ok {
		t.Fatalf("error = %v, want ProfileRelayError", err)
	}
	if relayErr.Status != http.StatusBadGateway || relayErr.Code != "invalid_upstream" {
		t.Fatalf("error = %d/%s", relayErr.Status, relayErr.Code)
	}
}
