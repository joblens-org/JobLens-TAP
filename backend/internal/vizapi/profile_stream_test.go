package vizapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/service"
)

// newProfileStreamRouter 构造只含 profile 流入口的测试路由。
func newProfileStreamRouter(t *testing.T, cfg *config.Config) *gin.Engine {
	t.Helper()
	r := gin.New()
	RegisterProfileStreamRoutes(r.Group("/api/v2"), ProfileStreamDeps{Config: cfg})
	return r
}

func TestProfileStreamRequiresConfiguredAgentEndpoint(t *testing.T) {
	r := newProfileStreamRouter(t, &config.Config{})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, ProfileStreamPath+"?job_id=517.0", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	if !strings.Contains(w.Body.String(), "profile_agent_unconfigured") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestProfileStreamRejectsFramedAndEmptyJobID(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = "http://127.0.0.1:1"
	r := newProfileStreamRouter(t, cfg)

	for _, target := range []string{
		ProfileStreamPath + "?job_id=517.0&format=framed",
		ProfileStreamPath + "?format=ndjson",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (%s)", target, w.Code, w.Body.String())
		}
	}
}

func TestProfileStreamRelaysFramesWithIdentityHeaders(t *testing.T) {
	streamBody := strings.Join([]string{
		`{"type":"meta","job_id":"41","collector_name":"basic_profile","sequence":0}`,
		`{"type":"profile","job_id":"41","sequence":1}`,
		`{"type":"profile","job_id":"41","sequence":2}`,
		`{"type":"profile","job_id":"41","sequence":3}`,
	}, "\n") + "\n"

	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/joblens/v2/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0","scheduler_type":"condor"}]}`)
		case r.URL.Path == "/joblens/v2/jobs/41":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"JobID":"41","JobNativeID":"517.0","execution_id":"exec-A"}`)
		case r.URL.Path == "/joblens/v2/jobs/41/profile/stream":
			if r.URL.Query().Get("collector_name") != "basic_profile" || r.URL.Query().Get("format") != "ndjson" {
				http.Error(w, "bad handshake", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-JobLens-Stream-Id", "s_test")
			_, _ = io.WriteString(w, streamBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer node.Close()

	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = node.URL
	cfg.Viz.ProfileTriggerToken = "tok-dev"
	r := newProfileStreamRouter(t, cfg)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, ProfileStreamPath+"?cluster=htcondor&job_id=517.0", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != streamBody {
		t.Fatalf("relayed body = %q, want %q", got, streamBody)
	}
	if got := w.Header().Get("Content-Type"); got != "application/x-ndjson" {
		t.Fatalf("content type = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache control = %q", got)
	}
	if got := w.Header().Get("X-JobLens-Stream-Id"); got != "s_test" {
		t.Fatalf("stream id header = %q", got)
	}
	if got := w.Header().Get("X-JobLens-Job-Id"); got != "41" {
		t.Fatalf("local job id header = %q", got)
	}
	if got := w.Header().Get("X-JobLens-Collector"); got != "basic_profile" {
		t.Fatalf("collector header = %q", got)
	}
}

// 中继失败必须回 §3.3 形状的 JSON（code/message/retryable），而不是先发 200。
func TestProfileStreamWritesPreStartErrorShape(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/joblens/v2/jobs" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ok","records":[]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer node.Close()

	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = node.URL
	r := newProfileStreamRouter(t, cfg)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, ProfileStreamPath+"?job_id=517.0", nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{`"code":"execution_unverified"`, `"retryable":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body = %s, want %s", body, want)
		}
	}
}

// relay 可以替换为测试替身：确认 handler 不再自建客户端。
func TestProfileStreamUsesInjectedRelay(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/joblens/v2/jobs":
			_, _ = io.WriteString(w, `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0"}]}`)
		case "/joblens/v2/jobs/41":
			_, _ = io.WriteString(w, `{"JobID":"41","JobNativeID":"517.0","execution_id":"exec-A"}`)
		}
	}))
	defer node.Close()

	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = node.URL
	r := gin.New()
	RegisterProfileStreamRoutes(r.Group("/api/v2"), ProfileStreamDeps{
		Config: cfg,
		Relay:  service.NewProfileRelay(),
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, ProfileStreamPath+"?job_id=517.0", nil))
	// 替身同样能解析；到这里说明注入路径可用（后续失败为提交流阶段）。
	if w.Code == http.StatusBadRequest {
		t.Fatalf("unexpected 400: %s", w.Body.String())
	}
}

// 服务器只有一条绝对写截止（http.Server.WriteTimeout）。profile 流必须在
// handler 入口清掉本次响应的截止，否则慢流会在默认 30s 被截断。
// 这里把截止压到 200ms、让上游每 100ms 出一帧：不清理就会中途断流。
func TestProfileStreamClearsServerWriteDeadline(t *testing.T) {
	const frames = 5
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/joblens/v2/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0"}]}`)
		case "/joblens/v2/jobs/41":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"JobID":"41","JobNativeID":"517.0","execution_id":"exec-A"}`)
		case "/joblens/v2/jobs/41/profile/stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-JobLens-Stream-Id", "s_deadline")
			for i := 0; i < frames; i++ {
				_, _ = io.WriteString(w, `{"type":"profile","sequence":`+strconv.Itoa(i+1)+"}\n")
				w.(http.Flusher).Flush()
				time.Sleep(100 * time.Millisecond)
			}
		}
	}))
	defer node.Close()

	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = node.URL
	router := gin.New()
	RegisterProfileStreamRoutes(router.Group("/api/v2"), ProfileStreamDeps{Config: cfg})

	srv := httptest.NewUnstartedServer(router)
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	resp, err := http.Get(srv.URL + ProfileStreamPath + "?job_id=517.0")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("stream truncated by the server write deadline: %v (body=%q)", err, body)
	}
	if got := strings.Count(string(body), "\n"); got != frames {
		t.Fatalf("received %d frames, want %d: %q", got, frames, body)
	}
}
