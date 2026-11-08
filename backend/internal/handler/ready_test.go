package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/store"
)

func newReadyTestHandler(t *testing.T, cfg *config.Config) *ReadyHandler {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "ready.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewReadyHandler(cfg, st, nil, nil)
}

func readyResponse(t *testing.T, h *ReadyHandler) (int, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/ready", h.Ready)
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func readyJSONServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readyStatusServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readyESServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"version":{"number":"8.12.0"},"tagline":"You Know, for Search"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readyTestConfig(managementURL, registryURL, restdURL string) *config.Config {
	cfg := &config.Config{ManagementAPIURL: managementURL}
	cfg.Viz.RegistryServicesURL = registryURL
	cfg.Viz.CondorBackend = "restd"
	cfg.Viz.CondorRestdBaseURL = restdURL
	cfg.Viz.SlurmBackend = "command"
	cfg.Viz.ReadyTimeout = time.Second
	cfg.Viz.ReadyCacheTTL = time.Second
	return cfg
}

func TestReadyAllDependenciesUp(t *testing.T) {
	management := readyJSONServer(t, `{"clusters":[],"total":0}`)
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusNotFound)

	h := newReadyTestHandler(t, readyTestConfig(management.URL, registry.URL, restd.URL))
	code, body := readyResponse(t, h)
	if code != http.StatusOK || body != `{"status":"ready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
}

func TestReadyDoesNotExposeDependencyDetails(t *testing.T) {
	management := readyStatusServer(t, http.StatusInternalServerError)
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusOK)

	h := newReadyTestHandler(t, readyTestConfig(management.URL, registry.URL, restd.URL))
	code, body := readyResponse(t, h)
	if code != http.StatusServiceUnavailable || body != `{"status":"unready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
	for _, leaked := range []string{"management", "registry", "condor", management.URL, "http://"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("响应泄露依赖细节 %q: %s", leaked, body)
		}
	}
}

func TestReadyRegistryFailureIsUnready(t *testing.T) {
	management := readyJSONServer(t, `{"clusters":[],"total":0}`)
	registry := readyStatusServer(t, http.StatusBadGateway)
	restd := readyStatusServer(t, http.StatusOK)

	h := newReadyTestHandler(t, readyTestConfig(management.URL, registry.URL, restd.URL))
	code, body := readyResponse(t, h)
	if code != http.StatusServiceUnavailable || body != `{"status":"unready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
}

func TestReadySchedulerFailureIsUnready(t *testing.T) {
	management := readyJSONServer(t, `{"clusters":[],"total":0}`)
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusServiceUnavailable)

	h := newReadyTestHandler(t, readyTestConfig(management.URL, registry.URL, restd.URL))
	code, body := readyResponse(t, h)
	if code != http.StatusServiceUnavailable || body != `{"status":"unready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
}

func TestReadyCachesChecks(t *testing.T) {
	var hits int32
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"clusters":[],"total":0}`))
	}))
	defer management.Close()
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusOK)

	h := newReadyTestHandler(t, readyTestConfig(management.URL, registry.URL, restd.URL))
	for i := 0; i < 2; i++ {
		code, body := readyResponse(t, h)
		if code != http.StatusOK || body != `{"status":"ready"}` {
			t.Fatalf("code=%d body=%s", code, body)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("management hits=%d want=1（缓存内不得重复探测）", got)
	}
}

func TestReadyHonorsTimeout(t *testing.T) {
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer management.Close()
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusOK)

	cfg := readyTestConfig(management.URL, registry.URL, restd.URL)
	cfg.Viz.ReadyTimeout = 50 * time.Millisecond
	h := newReadyTestHandler(t, cfg)

	start := time.Now()
	code, body := readyResponse(t, h)
	if code != http.StatusServiceUnavailable || body != `{"status":"unready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("超时未生效，耗时 %s", elapsed)
	}
}

func newReadyTestHandlerWithES(t *testing.T, cfg *config.Config,
	esMgr *repository.ClientManager, clusterMgr *cluster.Manager) *ReadyHandler {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "ready.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewReadyHandler(cfg, st, esMgr, clusterMgr)
}

func newClusterManager(t *testing.T, schemeURL string) *cluster.Manager {
	t.Helper()
	mgr := cluster.NewManager(schemeURL, time.Minute)
	if err := mgr.InitialFetch(context.Background()); err != nil {
		t.Fatalf("initial fetch: %v", err)
	}
	return mgr
}

func TestReadyESFailureIsUnready(t *testing.T) {
	es := readyStatusServer(t, http.StatusInternalServerError)
	management := readyJSONServer(t, fmt.Sprintf(
		`{"clusters":[{"cluster_name":"c1","cluster_type":"condor","enabled":true,"extra":{"es_url":%q}}],"total":1}`,
		es.URL))
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusOK)

	cfg := readyTestConfig(management.URL, registry.URL, restd.URL)
	clusterMgr := newClusterManager(t, management.URL)
	h := newReadyTestHandlerWithES(t, cfg, repository.NewClientManager(clusterMgr), clusterMgr)

	code, body := readyResponse(t, h)
	if code != http.StatusServiceUnavailable || body != `{"status":"unready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
}

func TestReadyESHealthyIsReady(t *testing.T) {
	es := readyESServer(t, http.StatusOK)
	management := readyJSONServer(t, fmt.Sprintf(
		`{"clusters":[{"cluster_name":"c1","cluster_type":"condor","enabled":true,"extra":{"es_url":%q}}],"total":1}`,
		es.URL))
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusOK)

	cfg := readyTestConfig(management.URL, registry.URL, restd.URL)
	clusterMgr := newClusterManager(t, management.URL)
	h := newReadyTestHandlerWithES(t, cfg, repository.NewClientManager(clusterMgr), clusterMgr)

	code, body := readyResponse(t, h)
	if code != http.StatusOK || body != `{"status":"ready"}` {
		t.Fatalf("code=%d body=%s", code, body)
	}
}

func TestReadyResponseIsValidJSON(t *testing.T) {
	management := readyJSONServer(t, `{"clusters":[],"total":0}`)
	registry := readyJSONServer(t, `{"services":[]}`)
	restd := readyStatusServer(t, http.StatusOK)
	h := newReadyTestHandler(t, readyTestConfig(management.URL, registry.URL, restd.URL))

	_, body := readyResponse(t, h)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(parsed) != 1 || parsed["status"] != "ready" {
		t.Fatalf("body=%v", parsed)
	}
}
