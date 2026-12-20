package vizapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

// fakeAuthorizer 替代 jobs.Service 的归属校验接缝。
type fakeAuthorizer struct {
	err    error
	schedd string
	// seen 记录收到的授权请求，供断言参数透传。
	seen *jobs.JobAccessRequest
}

func (f *fakeAuthorizer) AuthorizeProfileJob(_ context.Context, req jobs.JobAccessRequest) (string, error) {
	if f.seen != nil {
		*f.seen = req
	}
	if f.err != nil {
		return "", f.err
	}
	if f.schedd != "" {
		return f.schedd, nil
	}
	return "schedd-a", nil
}

// injectUser 模拟认证中间件解析出的会话用户（fail-closed 模式下的属主）。
func injectUser(username string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(authUserContextKey, &store.SessionUser{Username: username})
		c.Next()
	}
}

// newProfileRouter 构造带会话注入的 profile 路由。
func newProfileRouter(deps ProfileStreamDeps) *gin.Engine {
	r := gin.New()
	r.Use(injectUser("alice"))
	RegisterProfileStreamRoutes(r.Group("/api/v2"), deps)
	return r
}

// profileNode 是 job profile 中继的最小节点面。
type profileNode struct {
	server        *httptest.Server
	listBody      string
	listDelay     time.Duration
	frames        string
	streamStarted chan struct{}
	streamRelease chan struct{}
	holdOpen      bool
	upstreamDone  chan struct{}
	// routes/ready 是 profile/routes 与 capabilities 的可注入返回值；
	// ready 用指针区分"未设置(默认 true)"与显式 false。
	routes []service.NodeRoute
	ready  *bool
}

func newProfileNode(t *testing.T, frames string) *profileNode {
	t.Helper()
	n := &profileNode{
		frames:        frames,
		streamStarted: make(chan struct{}, 1),
		streamRelease: make(chan struct{}),
		upstreamDone:  make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/joblens/v2/capabilities", func(w http.ResponseWriter, r *http.Request) {
		ready := true
		if n.ready != nil {
			ready = *n.ready
		}
		_, _ = io.WriteString(w, fmt.Sprintf(
			`{"status":"ok","profile_stream_ready":%t,"profile_stream_version":1}`, ready))
	})
	mux.HandleFunc("/joblens/v2/profile/routes", func(w http.ResponseWriter, r *http.Request) {
		routes := n.routes
		if routes == nil {
			routes = []service.NodeRoute{okRoute("basic_profile")}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "routes": routes})
	})
	mux.HandleFunc("/joblens/v2/jobs", func(w http.ResponseWriter, r *http.Request) {
		if n.listDelay > 0 {
			select {
			case <-time.After(n.listDelay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		body := n.listBody
		if body == "" {
			body = `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0","scheduler_type":"condor"}]}`
		}
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("/joblens/v2/jobs/41", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"JobID":"41","JobNativeID":"517.0","execution_id":"exec-A","clusterTag":"schedd-a","scheduler_type":"condor"}`)
	})
	mux.HandleFunc("/joblens/v2/jobs/41/profile/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-JobLens-Stream-Id", "s_test")
		if n.holdOpen {
			// 持续输出，直到下游断开或测试放行：用来撑住一条活跃流。
			select {
			case n.streamStarted <- struct{}{}:
			default:
			}
			chunk := []byte(strings.Repeat("x", 64<<10) + "\n")
			for {
				select {
				case <-r.Context().Done():
					close(n.upstreamDone)
					return
				case <-n.streamRelease:
					return
				default:
				}
				if _, err := w.Write(chunk); err != nil {
					close(n.upstreamDone)
					return
				}
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		_, _ = io.WriteString(w, n.frames)
	})
	n.server = httptest.NewServer(mux)
	t.Cleanup(n.server.Close)
	return n
}

func (n *profileNode) deps(authorizer *fakeAuthorizer) ProfileStreamDeps {
	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = n.server.URL
	cfg.Viz.ProfileStreamTotal = 4
	cfg.Viz.ProfileStreamSubject = 2
	cfg.Viz.ProfileStreamWriteTimeout = 5 * time.Second
	return ProfileStreamDeps{Config: cfg, Jobs: authorizer}
}

// okRoute 构造一条可开流的 job 采集器路由（document 直连 StreamWriter）。
func okRoute(name string) service.NodeRoute {
	direct := "profile_stream"
	return service.NodeRoute{
		Name: name, Type: "PointCountCollector", Scope: "job", Trigger: "periodic",
		ConfigName: name + "_config", RouteOK: true,
		Channels: []service.NodeChannel{{
			Name: "document", Kind: "document", CarriesObservationWindow: true,
			Writers:      []service.NodeWriter{{Name: "profile_stream", Type: "StreamWriter"}},
			DirectWriter: &direct, Stream: true, Formats: []string{"ndjson"},
		}},
	}
}

func routeWithChannels(name string, channels ...service.NodeChannel) service.NodeRoute {
	return service.NodeRoute{Name: name, Type: "FileIOSampleCollector", Scope: "job", Trigger: "event",
		ConfigName: name + "_config", RouteOK: true, Channels: channels}
}

func strPtr(s string) *string { return &s }

func profileQuery(extra string) string {
	q := ProfileStreamPath + "?cluster=htcondor&job_id=517.0&collector=basic_profile"
	if extra != "" {
		q += "&" + extra
	}
	return q
}

// 未认证会话必须在进入 handler 之前被拒：这条路由没有进 isExemptPath。
func TestProfileStreamRequiresSession(t *testing.T) {
	node := newProfileNode(t, "{\"type\":\"meta\"}\n")
	r := gin.New()
	r.Use(AuthMiddleware(AuthDeps{Config: &config.Config{Viz: config.VizConfig{AuthMode: "passwd"}}}))
	RegisterProfileStreamRoutes(r.Group("/api/v2"), node.deps(&fakeAuthorizer{}))

	for _, target := range []string{
		profileQuery(""),
		"/api/v2/joblens/profiles/collectors?cluster=htcondor",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401 (%s)", target, w.Code, w.Body.String())
		}
	}
}

// handler 自身也要在缺少用户时失败关闭（不依赖中间件一定被装配）。
func TestProfileStreamFailsClosedWithoutUser(t *testing.T) {
	node := newProfileNode(t, "")
	r := gin.New()
	RegisterProfileStreamRoutes(r.Group("/api/v2"), node.deps(&fakeAuthorizer{}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (%s)", w.Code, w.Body.String())
	}
}

func TestProfileStreamRejectsNonVisibleJob(t *testing.T) {
	node := newProfileNode(t, "")
	r := newProfileRouter(node.deps(&fakeAuthorizer{err: jobs.ErrJobNotVisible}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"forbidden"`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestProfileStreamRejectsSameNativeIDOnDifferentSchedd(t *testing.T) {
	node := newProfileNode(t, "unexpected stream")
	r := newProfileRouter(node.deps(&fakeAuthorizer{schedd: "schedd-b"}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "execution_unverified") {
		t.Fatalf("unexpected response for a different schedd: %d %s", w.Code, w.Body.String())
	}
}

func TestProfileStreamAuthorizesOwnerAndRelaysFrames(t *testing.T) {
	frames := strings.Join([]string{
		`{"type":"meta","JobID":"41","collector_name":"basic_profile"}`,
		`{"type":"profile","sequence":1}`,
		`{"type":"profile","sequence":2}`,
		`{"type":"profile","sequence":3}`,
	}, "\n") + "\n"
	node := newProfileNode(t, frames)
	authorizer := &fakeAuthorizer{}
	seen := jobs.JobAccessRequest{}
	authorizer.seen = &seen

	r := newProfileRouter(node.deps(authorizer))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != frames {
		t.Fatalf("relayed body = %q, want %q", got, frames)
	}
	if seen.Username != "alice" || seen.ClusterName != "htcondor" || seen.JobID != "517.0" {
		t.Fatalf("authorization request = %+v", seen)
	}
	if got := w.Header().Get("X-JobLens-Job-Id"); got != "41" {
		t.Fatalf("local job id header = %q", got)
	}
	if got := w.Header().Get("X-JobLens-Collector"); got != "basic_profile" {
		t.Fatalf("collector header = %q", got)
	}
	if got := w.Header().Get("X-JobLens-Stream-Id"); got != "s_test" {
		t.Fatalf("stream id header = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache control = %q", got)
	}
}

// collector 必填：不允许任何内置默认实例名。
func TestProfileStreamRequiresExplicitCollector(t *testing.T) {
	node := newProfileNode(t, "")
	r := newProfileRouter(node.deps(&fakeAuthorizer{}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		ProfileStreamPath+"?cluster=htcondor&job_id=517.0", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `"code":"invalid_request"`) || !strings.Contains(body, "collector") {
		t.Fatalf("body = %s", body)
	}
}

func TestProfileStreamRejectsFramedAndEmptyJobID(t *testing.T) {
	node := newProfileNode(t, "")
	r := newProfileRouter(node.deps(&fakeAuthorizer{}))
	for _, target := range []string{
		profileQuery("format=framed"),
		ProfileStreamPath + "?cluster=htcondor&collector=basic_profile",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (%s)", target, w.Code, w.Body.String())
		}
	}
}

// 并发流配额：超出时明确 429，不静默排队。
func TestProfileStreamRateLimitsConcurrentStreams(t *testing.T) {
	node := newProfileNode(t, "")
	node.holdOpen = true
	deps := node.deps(&fakeAuthorizer{})
	deps.Config.Viz.ProfileStreamTotal = 1
	deps.Config.Viz.ProfileStreamSubject = 1
	r := newProfileRouter(deps)

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		req := httptest.NewRequest(http.MethodGet, profileQuery(""), nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}()

	select {
	case <-node.streamStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first stream never reached the node")
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("second stream status = %d, want 429 (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"rate_limited"`) {
		t.Fatalf("body = %s", w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got == "" {
		t.Fatalf("missing Retry-After on 429")
	}

	close(node.streamRelease)
	select {
	case <-firstDone:
	case <-time.After(3 * time.Second):
		t.Fatal("first stream did not finish after release")
	}
}

// 慢握手（resolve 比服务器 WriteTimeout 还久）后仍必须写出可解析的错误体，
// 不能变成裸 EOF：写截止要在 handler 最前面就清掉。
func TestProfileStreamWritesPreStartErrorAfterSlowResolve(t *testing.T) {
	node := newProfileNode(t, "")
	node.listDelay = 300 * time.Millisecond
	node.listBody = `{"status":"ok","records":[]}`
	deps := node.deps(&fakeAuthorizer{})
	deps.Config.Viz.ProfileStreamWriteTimeout = 2 * time.Second
	r := gin.New()
	r.Use(injectUser("alice"))
	RegisterProfileStreamRoutes(r.Group("/api/v2"), deps)

	srv := httptest.NewUnstartedServer(r)
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	resp, err := http.Get(srv.URL + profileQuery(""))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("pre-start error body was truncated: %v", err)
	}
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"code":"execution_unverified"`) {
		t.Fatalf("body = %s", body)
	}
}

// 服务器只有一条绝对写截止；profile 流必须清掉它，否则慢流会在 30s 被截断。
// 这里把截止压到 200ms、让上游每 100ms 出一帧：不清理就会中途断流。
func TestProfileStreamClearsServerWriteDeadline(t *testing.T) {
	const frames = 5
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/joblens/v2/capabilities":
			_, _ = io.WriteString(w, `{"status":"ok","profile_stream_ready":true,"profile_stream_version":1}`)
		case "/joblens/v2/profile/routes":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "routes": []service.NodeRoute{okRoute("basic_profile")}})
		case "/joblens/v2/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ok","records":[{"JobID":"41","JobNativeID":"517.0"}]}`)
		case "/joblens/v2/jobs/41":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"JobID":"41","JobNativeID":"517.0","execution_id":"exec-A","clusterTag":"schedd-a","scheduler_type":"condor"}`)
		case "/joblens/v2/jobs/41/profile/stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-JobLens-Stream-Id", "s_deadline")
			for i := 0; i < frames; i++ {
				_, _ = io.WriteString(w, `{"type":"profile","sequence":1}`+"\n")
				w.(http.Flusher).Flush()
				time.Sleep(100 * time.Millisecond)
			}
		}
	}))
	defer node.Close()

	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = node.URL
	cfg.Viz.ProfileStreamWriteTimeout = 5 * time.Second
	router := gin.New()
	router.Use(injectUser("alice"))
	RegisterProfileStreamRoutes(router.Group("/api/v2"), ProfileStreamDeps{Config: cfg, Jobs: &fakeAuthorizer{}})

	srv := httptest.NewUnstartedServer(router)
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	resp, err := http.Get(srv.URL + profileQuery(""))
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

// 下游停读时，写阻塞必须在进度期限内失败并终止上游读，不能永久占住
// goroutine 与节点 FIFO 订阅。
func TestProfileStreamCancelsUpstreamWhenDownstreamStopsReading(t *testing.T) {
	node := newProfileNode(t, "")
	node.holdOpen = true
	deps := node.deps(&fakeAuthorizer{})
	deps.Config.Viz.ProfileStreamWriteTimeout = 200 * time.Millisecond

	r := gin.New()
	r.Use(injectUser("alice"))
	RegisterProfileStreamRoutes(r.Group("/api/v2"), deps)

	srv := httptest.NewUnstartedServer(r)
	srv.Config.WriteTimeout = 0
	srv.Start()
	defer srv.Close()

	resp, err := http.Get(srv.URL + profileQuery(""))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	// 读第一块后彻底停读（连接保持打开）。
	buf := make([]byte, 1024)
	if _, err := resp.Body.Read(buf); err != nil {
		t.Fatalf("first read failed: %v", err)
	}
	select {
	case <-node.upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream read was not cancelled after the downstream write stalled")
	}
}

func TestProfileCollectorsListsRoutesAndChannels(t *testing.T) {
	direct := "profile_stream"
	node := newProfileNode(t, "")
	node.routes = []service.NodeRoute{
		okRoute("basic_profile"),
		routeWithChannels("cpumem_collector",
			service.NodeChannel{Name: "document", Kind: "document",
				Writers: []service.NodeWriter{{Name: "file_writer", Type: "FileWriter"}}},
			service.NodeChannel{Name: "text", Kind: "text",
				Writers: []service.NodeWriter{{Name: "file_writer", Type: "FileWriter"}}},
		),
		{Name: "broken", Scope: "job", RouteOK: false, RouteError: "unknown writer 'x'"},
	}
	node.routes[1].Channels[0].DirectWriter = nil
	node.routes[0].Channels[0].DirectWriter = &direct

	r := newProfileRouter(node.deps(&fakeAuthorizer{}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v2/joblens/profiles/collectors?cluster=htcondor", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{
		`"profile_stream_ready":true`,
		`"name":"basic_profile"`,
		`"stream":true`,
		`"formats":["ndjson"]`,
		`"direct_writer":"profile_stream"`,
		`"name":"cpumem_collector"`,
		`"direct_writer":null`,
		`"route_ok":false`,
		`"route_error":"unknown writer 'x'"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body = %s, want %s", body, want)
		}
	}
}

// 路由表是开流的前置判定：实例不存在直接 404，不去 streams/open 试错。
func TestProfileStreamRejectsUnknownCollector(t *testing.T) {
	node := newProfileNode(t, "")
	node.routes = []service.NodeRoute{okRoute("some_other_collector")}
	r := newProfileRouter(node.deps(&fakeAuthorizer{}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (%s)", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `"code":"profile_not_found"`) || !strings.Contains(body, "basic_profile") {
		t.Fatalf("body = %s", body)
	}
}

// 实例存在但配置上不能开流：每种原因必须能区分，且带上节点给的原因。
func TestProfileStreamRejectsUnusableRoutes(t *testing.T) {
	cases := []struct {
		name      string
		route     service.NodeRoute
		wantInMsg string
	}{
		{
			name: "route not ok",
			route: service.NodeRoute{Name: "basic_profile", Scope: "job", RouteOK: false,
				RouteError: "stream routing requires explicit 'outputs' for a job channel with an observation window",
				Channels: []service.NodeChannel{{Name: "document", Kind: "document",
					Writers:      []service.NodeWriter{{Name: "profile_stream", Type: "StreamWriter"}},
					DirectWriter: strPtr("profile_stream"), Stream: true, Formats: []string{"ndjson"}}}},
			wantInMsg: "stream routing requires explicit 'outputs'",
		},
		{
			name: "no writer on channel",
			route: routeWithChannels("basic_profile", service.NodeChannel{
				Name: "document", Kind: "document", CarriesObservationWindow: true,
			}),
			wantInMsg: "no writer",
		},
		{
			name: "only non-stream writers",
			route: routeWithChannels("basic_profile", service.NodeChannel{
				Name: "document", Kind: "document", CarriesObservationWindow: true,
				Writers: []service.NodeWriter{{Name: "file_writer", Type: "FileWriter"}},
			}),
			wantInMsg: "non-stream writers",
		},
		{
			name: "no document channel",
			route: routeWithChannels("basic_profile", service.NodeChannel{
				Name: "text", Kind: "text",
			}),
			wantInMsg: "no document channel",
		},
		{
			name: "format not supported",
			route: routeWithChannels("basic_profile", service.NodeChannel{
				Name: "document", Kind: "document", CarriesObservationWindow: true,
				Writers:      []service.NodeWriter{{Name: "profile_stream", Type: "StreamWriter"}},
				DirectWriter: strPtr("profile_stream"), Stream: true, Formats: []string{},
			}),
			wantInMsg: "does not support format ndjson",
		},
		{
			name: "not job scoped",
			route: service.NodeRoute{Name: "basic_profile", Scope: "system", RouteOK: true,
				Channels: []service.NodeChannel{{Name: "document", Kind: "document",
					Writers:      []service.NodeWriter{{Name: "profile_stream", Type: "StreamWriter"}},
					DirectWriter: strPtr("profile_stream"), Stream: false, Formats: []string{}}}},
			wantInMsg: "job-scoped",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := newProfileNode(t, `{"type":"meta"}`+"\n")
			node.routes = []service.NodeRoute{tc.route}
			r := newProfileRouter(node.deps(&fakeAuthorizer{}))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
			if w.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409 (%s)", w.Code, w.Body.String())
			}
			body := w.Body.String()
			if !strings.Contains(body, `"code":"profile_unavailable"`) || !strings.Contains(body, tc.wantInMsg) {
				t.Fatalf("body = %s, want it to mention %q", body, tc.wantInMsg)
			}
		})
	}
}

// 路由表说能开流，但节点 relay 开关没开：仍是依赖不可用，而不是配置问题。
func TestProfileStreamRejectsWhenRelayNotReady(t *testing.T) {
	notReady := false
	node := newProfileNode(t, "")
	node.ready = &notReady
	r := newProfileRouter(node.deps(&fakeAuthorizer{}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, profileQuery(""), nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"dependency_unavailable"`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}
