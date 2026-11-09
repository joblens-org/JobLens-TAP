package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/store"
)

// ReadyHandler 就绪探针：检查本服务依赖是否可用。
//
// 设计约束：
//   - 响应只返回 ready/unready，不返回具体依赖、地址或错误，避免暴露后端架构；
//   - 依赖失败原因只在服务端日志中输出，且仅在状态变化时打印，避免探针刷屏；
//   - 检查结果缓存数秒，避免高频探针放大上游故障；
//   - 所有检查并发执行，并受总超时约束。
type ReadyHandler struct {
	cfg        *config.Config
	store      *store.Store
	esManager  *repository.ClientManager
	clusterMgr *cluster.Manager
	client     *http.Client
	timeout    time.Duration
	cacheTTL   time.Duration

	mu          sync.Mutex
	checking    sync.Mutex
	cachedAt    time.Time
	cachedOK    bool
	last        map[string]bool
	lastReady   bool
	initialized bool
}

type readyCheck struct {
	name  string
	probe func(context.Context) error
}

type depResult struct {
	name    string
	ok      bool
	latency time.Duration
	err     error
}

// NewReadyHandler 创建就绪探针 handler。
// esManager 与 clusterMgr 用于检查图表数据源（ES）；为 nil 时跳过该项（测试/兼容）。
func NewReadyHandler(cfg *config.Config, st *store.Store,
	esManager *repository.ClientManager, clusterMgr *cluster.Manager) *ReadyHandler {
	timeout := 3 * time.Second
	cacheTTL := 5 * time.Second
	if cfg != nil {
		if cfg.Viz.ReadyTimeout > 0 {
			timeout = cfg.Viz.ReadyTimeout
		}
		if cfg.Viz.ReadyCacheTTL >= 0 {
			cacheTTL = cfg.Viz.ReadyCacheTTL
		}
	}
	return &ReadyHandler{
		cfg:        cfg,
		store:      st,
		esManager:  esManager,
		clusterMgr: clusterMgr,
		client:     &http.Client{Timeout: timeout},
		timeout:    timeout,
		cacheTTL:   cacheTTL,
		last:       make(map[string]bool),
	}
}

// Ready 处理 GET /ready 与 /api/v2/joblens/ready。
//
// 响应体不包含失败项（只含 status），详细原因见服务端日志。
func (h *ReadyHandler) Ready(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if h.snapshot() {
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
		return
	}
	c.Header("Retry-After", "5")
	c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unready"})
}

// snapshot 返回缓存结果；缓存过期时执行一次完整检查（同一时间只允许一个检查者）。
func (h *ReadyHandler) snapshot() bool {
	now := time.Now()
	h.mu.Lock()
	if !h.cachedAt.IsZero() && now.Sub(h.cachedAt) < h.cacheTTL {
		ok := h.cachedOK
		h.mu.Unlock()
		return ok
	}
	h.mu.Unlock()

	h.checking.Lock()
	defer h.checking.Unlock()

	// 双重检查：等待期间可能已有其它请求刷新过缓存。
	h.mu.Lock()
	if !h.cachedAt.IsZero() && time.Since(h.cachedAt) < h.cacheTTL {
		ok := h.cachedOK
		h.mu.Unlock()
		return ok
	}
	h.mu.Unlock()

	ok, results := h.runChecks()

	h.mu.Lock()
	h.cachedAt = time.Now()
	h.cachedOK = ok
	h.logTransitions(results, ok)
	h.mu.Unlock()
	return ok
}

func (h *ReadyHandler) runChecks() (bool, []depResult) {
	checks := h.checks()
	if len(checks) == 0 {
		return true, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()

	results := make([]depResult, len(checks))
	var wg sync.WaitGroup
	for i, check := range checks {
		wg.Add(1)
		go func(i int, check readyCheck) {
			defer wg.Done()
			start := time.Now()
			err := check.probe(ctx)
			results[i] = depResult{
				name:    check.name,
				ok:      err == nil,
				latency: time.Since(start),
				err:     err,
			}
		}(i, check)
	}
	wg.Wait()

	ok := true
	for _, result := range results {
		if !result.ok {
			ok = false
			break
		}
	}
	return ok, results
}

// checks 构造依赖列表。空 URL 视为未配置并跳过；生产必需项由启动校验保证。
func (h *ReadyHandler) checks() []readyCheck {
	checks := make([]readyCheck, 0, 6)
	if h.store != nil {
		checks = append(checks, readyCheck{name: "sqlite", probe: h.store.Ping})
	}
	if h.cfg == nil {
		return checks
	}

	if base := strings.TrimSpace(h.cfg.ManagementAPIURL); base != "" {
		url := strings.TrimRight(base, "/") + "/api/clusters/scheme"
		checks = append(checks, readyCheck{name: "management_api", probe: func(ctx context.Context) error {
			return h.probeJSON(ctx, url, func(dec *json.Decoder) error {
				var resp model.ManagementAPIResponse
				return dec.Decode(&resp)
			})
		}})
	}

	registryURL := registryServicesURL(h.cfg)
	if registryURL != "" {
		checks = append(checks, readyCheck{name: "registry_services", probe: func(ctx context.Context) error {
			return h.probeJSON(ctx, registryURL, func(dec *json.Decoder) error {
				var data any
				return dec.Decode(&data)
			})
		}})
	}

	if base := strings.TrimSpace(h.cfg.ServiceRegistryURL); base != "" {
		url := strings.TrimRight(base, "/")
		if !strings.HasSuffix(url, "/services") {
			url += "/services"
		}
		if url != registryURL {
			checks = append(checks, readyCheck{name: "collection_registry", probe: func(ctx context.Context) error {
				return h.probeJSON(ctx, url, func(dec *json.Decoder) error {
					var data any
					return dec.Decode(&data)
				})
			}})
		}
	}

	// 图表数据源：逐启用集群 ping ES。集群列表来自管理 API 的启用集群（EnabledMetas），
	// 不依赖惰性创建的客户端，因此「还没有任何查询发生过」也能发现数据面不可用。
	// 各集群并发探测：客户端创建自带 5s 超时，串行会把就绪判定拖到十几秒。
	if h.esManager != nil && h.clusterMgr != nil {
		checks = append(checks, readyCheck{name: "elasticsearch", probe: func(ctx context.Context) error {
			metas := h.clusterMgr.EnabledMetas()
			if len(metas) == 0 {
				return nil
			}
			errCh := make(chan error, len(metas))
			var wg sync.WaitGroup
			for _, meta := range metas {
				wg.Add(1)
				go func(name string) {
					defer wg.Done()
					client, _, err := h.esManager.GetClientForCluster(name)
					if err != nil {
						slog.Warn("readiness es client failed", "cluster", name, "error", err)
						errCh <- fmt.Errorf("cluster %s: %w", name, err)
						return
					}
					if err := client.Ping(ctx); err != nil {
						slog.Warn("readiness es ping failed", "cluster", name, "error", err)
						errCh <- fmt.Errorf("cluster %s: %w", name, err)
					}
				}(meta.Name)
			}
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
			close(errCh)
			for err := range errCh {
				return err
			}
			return nil
		}})
	}

	if h.cfg.Viz.CondorBackend == "restd" {
		if base := strings.TrimSpace(h.cfg.Viz.CondorRestdBaseURL); base != "" {
			url := strings.TrimRight(base, "/")
			checks = append(checks, readyCheck{name: "condor_restd", probe: func(ctx context.Context) error {
				return h.probeReachable(ctx, url)
			}})
		}
	}
	if h.cfg.Viz.SlurmBackend == "restd" {
		if base := strings.TrimSpace(h.cfg.Viz.SlurmRestdBaseURL); base != "" {
			url := strings.TrimRight(base, "/")
			checks = append(checks, readyCheck{name: "slurm_restd", probe: func(ctx context.Context) error {
				return h.probeReachable(ctx, url)
			}})
		}
	}

	return checks
}

// registryServicesURL 与 query_services 使用同一套解析规则。
func registryServicesURL(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if url := strings.TrimSpace(cfg.Viz.RegistryServicesURL); url != "" {
		return strings.TrimRight(url, "/")
	}
	host := strings.TrimRight(strings.TrimSpace(cfg.Viz.RegistryHost), "/")
	if host == "" {
		return ""
	}
	return host + ":" + strings.TrimSpace(cfg.Viz.RegistryPort) + "/services"
}

// probeJSON 要求 2xx 且响应体是 JSON；错误只用于日志，不返回给调用方。
func (h *ReadyHandler) probeJSON(ctx context.Context, url string, decode func(*json.Decoder) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("unexpected http status %d", resp.StatusCode)
	}
	if err := decode(json.NewDecoder(resp.Body)); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// probeReachable 只判断上游是否可达/未返回 5xx；4xx 视为服务在运行。
func (h *ReadyHandler) probeReachable(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("unexpected http status %d", resp.StatusCode)
	}
	return nil
}

// logTransitions 只在依赖状态变化时打印，避免探针每几秒刷一条日志。
func (h *ReadyHandler) logTransitions(results []depResult, ready bool) {
	for _, result := range results {
		prev, seen := h.last[result.name]
		if !seen {
			if !result.ok {
				slog.Warn("readiness dependency down",
					"dependency", result.name,
					"latency_ms", result.latency.Milliseconds(),
					"error", result.err)
			}
			h.last[result.name] = result.ok
			continue
		}
		if prev == result.ok {
			continue
		}
		if result.ok {
			slog.Info("readiness dependency recovered",
				"dependency", result.name,
				"latency_ms", result.latency.Milliseconds())
		} else {
			slog.Warn("readiness dependency down",
				"dependency", result.name,
				"latency_ms", result.latency.Milliseconds(),
				"error", result.err)
		}
		h.last[result.name] = result.ok
	}

	if h.initialized && h.lastReady == ready {
		return
	}
	if ready {
		slog.Info("readiness state changed", "ready", true)
	} else {
		failed := make([]string, 0, len(results))
		for _, result := range results {
			if !result.ok {
				failed = append(failed, result.name)
			}
		}
		slog.Warn("readiness state changed", "ready", false, "failed", failed)
	}
	h.initialized = true
	h.lastReady = ready
}
