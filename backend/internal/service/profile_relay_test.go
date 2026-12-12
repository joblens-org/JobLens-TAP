package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

	listQuery  string
	detailPath string
	streamPath string
	streamQs   string
	tokens     []string
}

func (f *fakeProfileNode) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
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

func TestProfileRelayMapsUpstreamFailures(t *testing.T) {
	tests := []struct {
		upstream   int
		wantStatus int
		wantCode   string
	}{
		{http.StatusConflict, http.StatusConflict, "profile_unavailable"},
		{http.StatusUnauthorized, http.StatusServiceUnavailable, "dependency_unavailable"},
		{http.StatusNotFound, http.StatusServiceUnavailable, "dependency_unavailable"},
		{http.StatusTooManyRequests, http.StatusTooManyRequests, "rate_limited"},
		{http.StatusLocked, http.StatusConflict, "lease_conflict"},
		{http.StatusUnprocessableEntity, http.StatusNotFound, "profile_not_found"},
		{http.StatusFailedDependency, http.StatusConflict, "profile_unavailable"},
		{http.StatusGatewayTimeout, http.StatusGatewayTimeout, "upstream_timeout"},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.upstream), func(t *testing.T) {
			node := &fakeProfileNode{streamStatus: tt.upstream}
			srv := node.server(t)
			_, err := NewProfileRelay().OpenStream(context.Background(), srv.URL, "", "41", "exec-A", "basic_profile", "ndjson")
			relayErr, ok := err.(*ProfileRelayError)
			if !ok {
				t.Fatalf("error = %v, want ProfileRelayError", err)
			}
			if relayErr.Status != tt.wantStatus || relayErr.Code != tt.wantCode {
				t.Fatalf("mapped = %d/%s, want %d/%s", relayErr.Status, relayErr.Code, tt.wantStatus, tt.wantCode)
			}
		})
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
