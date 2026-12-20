// shareface_test.go 分享 / Agent 面的测试基座（Phase 3 Task 8）。
//
// 基座用假集群管理 API + 临时 sqlite 装配，并允许测试直接替换 handler 的
// relay / availability / collect 接缝，避免依赖真实 ES 与 TAP。
package vizapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/share"
)

// shareFaceEnv 是分享 / Agent 面的测试环境。
type shareFaceEnv struct {
	t      *testing.T
	engine *gin.Engine
	st     *store.Store
	dbPath string
	cfg    *config.Config
	share  *shareHandler
	agent  *agentHandler
}

// newShareFaceEnv 装配路由；mode 为认证模式（dev → 内置管理员 dev-user）。
func newShareFaceEnv(t *testing.T, mode string, clusters []map[string]any) *shareFaceEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agentface.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	authStore, err := auth.Open(dbPath)
	if err != nil {
		t.Fatalf("auth.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = authStore.Close()
		_ = st.Close()
	})

	clusterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"clusters": clusters, "total": len(clusters)})
	}))
	t.Cleanup(clusterSrv.Close)
	mgr := cluster.NewManager(clusterSrv.URL, 5*time.Minute)
	if err := mgr.InitialFetch(context.Background()); err != nil {
		t.Fatalf("cluster manager InitialFetch: %v", err)
	}

	if mode == "" {
		mode = "dev"
	}
	cfg := &config.Config{}
	cfg.Viz.AuthMode = mode
	cfg.Viz.PublicBaseURL = "https://public.example"
	cfg.Viz.AgentTokenTTLHours = 720

	sh := newShareHandler(ShareDeps{Config: cfg, Store: st, Auth: authStore, Cluster: mgr})
	ag := newAgentHandler(AgentDeps{Config: cfg, Store: st, Cluster: mgr})
	// 数据协议测试默认由调度器确认可见；授权回归用例单独覆盖该接缝。
	ag.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
		owner := "alice"
		if len(clusters) == 0 {
			owner = "dev-user"
		}
		return &scheduler.Job{JobID: id, Owner: owner, QueueTime: "2020-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": owner}}, nil
	}
	if len(clusters) == 0 {
		ag.jobs.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: name, Type: "condor", Tags: []string{"tag"}}, nil
		}
	}
	// 访问令牌面复用同一 shareHandler：数据消费接缝（relay/availability）注入一处即生效。
	ag.share = sh
	share.RelayCache().Clear()
	t.Cleanup(share.RelayCache().Clear)
	engine := gin.New()
	sh.register(engine.Group("/api/v2"))
	ag.register(engine.Group("/api/v2"))
	return &shareFaceEnv{t: t, engine: engine, st: st, dbPath: dbPath, cfg: cfg, share: sh, agent: ag}
}

// do 执行一次请求（body 非 nil 时 JSON 编码，headers 逐项设置）。
func (e *shareFaceEnv) do(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	e.engine.ServeHTTP(rec, req)
	return rec
}

// createAgentToken 建访问令牌（测试用，固定用户 alice / 非管理员），返回 token 串。
func (e *shareFaceEnv) createAgentToken(groups []string, ttlHours int) string {
	e.t.Helper()
	return e.createAgentTokenAs("alice", groups, ttlHours, false)
}

// createAgentTokenAs 以指定用户名与管理员快照建访问令牌（测试用）。
func (e *shareFaceEnv) createAgentTokenAs(username string, groups []string, ttlHours int, isAdmin bool) string {
	e.t.Helper()
	row, err := e.st.UpsertAgentToken(context.Background(), username, groups, ttlHours, isAdmin)
	if err != nil {
		e.t.Fatalf("UpsertAgentToken: %v", err)
	}
	return row.Token
}

// execRawSQL 直接在同一个 sqlite 文件上执行 SQL（测试改撤销位/过期时间用）。
func (e *shareFaceEnv) execRawSQL(query string, args ...any) {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+e.dbPath)
	if err != nil {
		e.t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(query, args...); err != nil {
		e.t.Fatalf("exec %q: %v", query, err)
	}
}
