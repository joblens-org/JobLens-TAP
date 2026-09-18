// Package main 是 JobLens 单体二进制入口（Phase 3 Task 11）。
//
// cmd/joblens 在单进程内装配三组路由：
//   - TAP 数据面：与 cmd/server 完全一致（同路径、同中间件链、同处理器），
//     红线是「TAP 数据面行为零改动」；
//   - 前端面：/api/v2 下的详情流（T6）、基础查询与监控记录（T2/T3/T4/T5）、
//     仪表盘与采集器元数据（T7，挂 /api/v2/joblens）、/auth/* 认证路由（T9）；
//   - Agent 面：/api/v2 下的分享/中转/字段释义/可用性（share/relay/intro）与
//     免认证 agent 端点（T8）。
//
// 装配顺序：config → cluster（InitialFetch + mappings 校验）→ storage（ES 客户端
// 管理器）→ service/handler（TAP 数据面）→ store → auth → scheduler/collectors
// → vizapi → 路由组（TAP/前端/Auth/Agent 扩展点）→ 优雅退出。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"

	// collectors 通过包级 init 注册 viz Transform 插件；显式导入以保证单体
	// 二进制即使未被 TAP 处理器直接引用也会完成注册（装配顺序中的 collectors 步）。
	_ "github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/handler"
	"github.com/joblens/tap/internal/middleware"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/vizapi"
)

// 版本信息（Version 由人为维护，GitCommit 和 BuildTime 编译时通过 -ldflags 注入）
var (
	Version   = "0.1.0"
	GitCommit = "unknown"
	BuildTime = "unknown"
)

// parseLogLevel 将 TAP_LOG_LEVEL 字符串映射为 slog.Level，无法识别时回退 Info
func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// clusterMappingsConfigured 判断是否实际配置了集群映射：
// CLUSTER_MAPPINGS_FILE 非空，或 CLUSTER_MAPPINGS 非空且非默认 "{}"
func clusterMappingsConfigured(viz config.VizConfig) bool {
	if viz.ClusterMappingsFile != "" {
		return true
	}
	inline := strings.TrimSpace(viz.ClusterMappings)
	return inline != "" && inline != "{}"
}

// wireClusterMappings 加载并校验本地集群映射（对齐 legacy 启动期 validate_cluster_mappings）。
// CLUSTER_MAPPINGS_FILE 优先于 CLUSTER_MAPPINGS；未配置时跳过，
// 保证既有未配置 mappings 的部署启动不受影响；校验失败则启动失败。
func wireClusterMappings(cfg *config.Config, clusterMgr *cluster.Manager) error {
	if !clusterMappingsConfigured(cfg.Viz) {
		slog.Debug("cluster mappings not configured, skipping startup validation")
		return nil
	}

	var (
		mappings *cluster.Mappings
		err      error
	)
	if cfg.Viz.ClusterMappingsFile != "" {
		mappings, err = cluster.LoadMappings(cfg.Viz.ClusterMappingsFile)
	} else {
		mappings, err = cluster.LoadMappingsFromBytes([]byte(cfg.Viz.ClusterMappings))
	}
	if err != nil {
		return fmt.Errorf("加载集群映射配置失败: %w", err)
	}
	return mappings.Validate(clusterMgr.EnabledMetas())
}

// appHandles 聚合单体装配产物，供 run 与装配测试共用。
//
// Store 与 Auth 是同一 SQLite 文件的两个独立连接池：store 承载作业元数据，
// auth 承载会话/访问码。关闭必须幂等（测试与优雅退出可能重复调用）。
type appHandles struct {
	Router *gin.Engine
	Store  *store.Store
	Auth   *auth.Store

	closeOnce sync.Once
	closeErr  error
}

// Close 幂等关闭认证与元数据存储，返回首个关闭错误（无错误时返回 nil）。
func (h *appHandles) Close() error {
	if h == nil {
		return nil
	}
	h.closeOnce.Do(func() {
		var errs []error
		if h.Auth != nil {
			if err := h.Auth.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if h.Store != nil {
			if err := h.Store.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		h.closeErr = errors.Join(errs...)
	})
	return h.closeErr
}

// startupBindHost 读取 HOST 作为启动期认证校验的绑定地址，
// 未设置时回退 legacy 默认 "0.0.0.0"（对齐 validate_auth_config）。
func startupBindHost() string {
	if host := strings.TrimSpace(os.Getenv("HOST")); host != "" {
		return host
	}
	return "0.0.0.0"
}

// validateStartupConfig 启动期 fail-fast 校验：管理 API 必填、CORS 禁通配、
// 认证配置合法。任一失败直接阻止启动。
func validateStartupConfig(cfg *config.Config, bindHost string) error {
	if cfg == nil {
		return errors.New("config 不能为空")
	}
	if strings.TrimSpace(cfg.ManagementAPIURL) == "" {
		return errors.New("TAP_MANAGEMENT_API_URL 未配置：集群元数据来源为必填项")
	}
	if _, err := vizapi.CORSAllowedOriginsFromEnv(); err != nil {
		return fmt.Errorf("CORS 配置非法: %w", err)
	}
	if err := auth.ValidateAuthConfig(&cfg.Viz, bindHost); err != nil {
		return fmt.Errorf("认证配置非法: %w", err)
	}
	return nil
}

// assemble 完成单体启动前的全部装配（校验 → 集群 → ES → store/auth → 路由）。
// 返回的 handles 由调用方负责 Close；任一步失败即释放已建资源并返回错误。
func assemble(cfg *config.Config) (*appHandles, error) {
	if err := validateStartupConfig(cfg, startupBindHost()); err != nil {
		return nil, err
	}

	// 集群元数据（管理 API 拉取 + 缓存），启动时同步首拉并校验 mappings。
	clusterMgr := cluster.NewManager(cfg.ManagementAPIURL, cfg.ManagementCacheTTL)
	if err := clusterMgr.InitialFetch(context.Background()); err != nil {
		return nil, fmt.Errorf("拉取管理 API 集群元数据失败: %w", err)
	}
	go clusterMgr.BackgroundRefresh()

	if err := wireClusterMappings(cfg, clusterMgr); err != nil {
		return nil, fmt.Errorf("集群映射校验失败: %w", err)
	}

	// ES 客户端管理器（惰性创建，不在此处连接 ES）。
	esMgr := repository.NewClientManager(clusterMgr)

	// 元数据存储与认证存储共用同一 SQLite 路径（两个独立连接池）。
	st, err := store.Open(cfg.Viz.DBPath)
	if err != nil {
		return nil, fmt.Errorf("打开元数据存储失败: %w", err)
	}
	authSt, err := auth.Open(cfg.Viz.DBPath)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("打开认证存储失败: %w", err)
	}

	router, err := buildRouter(cfg, clusterMgr, esMgr, st, authSt)
	if err != nil {
		_ = authSt.Close()
		_ = st.Close()
		return nil, err
	}
	return &appHandles{Router: router, Store: st, Auth: authSt}, nil
}

// buildRouter 构造完整路由：TAP 数据面（逐字镜像 cmd/server）+ 前端面
// （T2–T7）+ Auth 路由（T9）+ Agent 面（T8）。
//
// TAP 注册块与 cmd/server/main.go 保持一致：中间件链 Recovery → Logger →
// ErrorHandler，以及同序同路径的路由注册。viz 全局中间件在其后追加：
// VizRequestLog（脱敏日志 + x-request-id）→ CORS（禁 "*"）→ AuthMiddleware
// （由 T9 自身逻辑决定 admin 写路径 / 受保护 cookie 路径的拦截，其余豁免）。
func buildRouter(cfg *config.Config, clusterMgr *cluster.Manager, esMgr *repository.ClientManager, st *store.Store, authSt *auth.Store) (*gin.Engine, error) {
	corsOrigins, err := vizapi.CORSAllowedOriginsFromEnv()
	if err != nil {
		return nil, fmt.Errorf("CORS 配置非法: %w", err)
	}

	// —— 以下处理器构造与路由注册逐字镜像 cmd/server/main.go（TAP 数据面零改动）——
	querySvc := service.NewQueryService(cfg, esMgr, clusterMgr)
	collectionSvc := service.NewCollectionService(cfg, clusterMgr)
	streamSvc := service.NewStreamService(querySvc)
	streamLimiter := service.NewLimiter(cfg.MaxConcurrentStreams)

	healthHandler := handler.NewHealthHandler(esMgr, Version, GitCommit, BuildTime)
	rawHandler := handler.NewRawHandler(esMgr, querySvc)
	timeseriesHandler := handler.NewTimeSeriesHandler(esMgr, querySvc)
	summaryHandler := handler.NewSummaryHandler(esMgr, querySvc)
	schemaHandler := handler.NewSchemaHandler(clusterMgr, cfg)
	collectionHandler := handler.NewCollectionHandler(collectionSvc)
	checkJobHandler := handler.NewCheckJobHandler(querySvc)
	skillHandler := handler.NewSkillHandler(cfg.SkillAPIBaseURL)
	streamHandler := handler.NewStreamHandler(streamSvc, querySvc, streamLimiter, cfg)

	// 创建路由（TAP 中间件链顺序不可变更）
	r := gin.New()
	r.Use(middleware.Recovery())
	r.Use(middleware.Logger())
	r.Use(middleware.ErrorHandler())

	// viz 全局中间件：脱敏请求日志（含 x-request-id）→ CORS → 会话/CSRF。
	// CORS 先于 AuthMiddleware，保证预检 OPTIONS 不被会话校验拦截。
	r.Use(middleware.VizRequestLog())
	r.Use(vizapi.CORSMiddleware(corsOrigins))

	authDeps := vizapi.AuthDeps{Config: cfg, Store: st, Auth: authSt}
	r.Use(vizapi.AuthMiddleware(authDeps))

	// 健康检查
	r.GET("/health", healthHandler.Health)
	r.GET("/ready", healthHandler.Ready)

	// API 路由组
	api := r.Group("/data")
	{
		api.GET("/raw", rawHandler.Query)
		api.GET("/raw/stream", streamHandler.Raw)
		api.POST("/raw/stream", streamHandler.Raw)
		api.GET("/timeseries", timeseriesHandler.Query)
		api.GET("/timeseries/stream", streamHandler.TimeSeries)
		api.GET("/summary", summaryHandler.Query)
		api.GET("/check-job", checkJobHandler.Check)
	}

	// 采集接口
	r.POST("/collect", collectionHandler.Trigger)
	r.POST("/collect/direct", collectionHandler.TriggerDirect)

	// Schema 接口
	r.GET("/schema", schemaHandler.Get)

	// Skill 接口（返回 joblens-tap-api 使用说明）
	r.GET("/skill", skillHandler.Get)

	// —— 前端面（T6 详情流）——
	// T2 作业服务在详情流之前构造：详情流的 job_visible_to_user 403 与作业路由共用同一实例。
	jobsSvc := jobs.NewService(cfg, clusterMgr, st)
	apiV2 := r.Group("/api/v2")
	vizapi.RegisterStreamRoutes(apiV2, vizapi.StreamDeps{
		Config:  cfg,
		Store:   st,
		Query:   querySvc,
		Cluster: clusterMgr,
		Jobs:    jobsSvc,
	})

	// —— Auth 路由（T9，路径自带 /auth，挂根组）——
	vizapi.RegisterAuthRoutes(r.Group(""), authDeps)

	// —— 前端面（T2/T3/T4/T5 基础查询与监控记录，路径自带 /joblens）——
	vizapi.RegisterJobRoutes(apiV2, vizapi.JobDeps{
		Config:     cfg,
		Store:      st,
		Auth:       authSt,
		Cluster:    clusterMgr,
		Query:      querySvc,
		ESManager:  esMgr,
		ReadyProbe: healthHandler.ReadyData,
	})
	vizapi.RegisterRecordRoutes(apiV2, vizapi.RecordDeps{
		Config:  cfg,
		Store:   st,
		Auth:    authSt,
		Cluster: clusterMgr,
		Jobs:    jobsSvc,
	})

	// —— 前端面（T7 仪表盘与采集器元数据）——
	// 对照 legacy main.py：dashboard_router/collector_router 挂 prefix=/api/v2/joblens。
	vizapi.RegisterDashboardRoutes(apiV2.Group("/joblens"), vizapi.DashboardDeps{
		Config: cfg,
		Store:  st,
		Auth:   authSt,
	})

	// —— Agent 面（T8 share/relay/intro/availability + 免认证 agent，挂 /api/v2）——
	vizapi.RegisterShareRoutes(apiV2, vizapi.ShareDeps{
		Config:    cfg,
		Store:     st,
		Auth:      authSt,
		Cluster:   clusterMgr,
		Query:     querySvc,
		ESManager: esMgr,
	})
	vizapi.RegisterAgentRoutes(apiV2, vizapi.AgentDeps{
		Config:    cfg,
		Store:     st,
		Cluster:   clusterMgr,
		Query:     querySvc,
		ESManager: esMgr,
	})

	return r, nil
}

// startCollectorRegistryReload 启动 SIGHUP 热重载采集器注册文件的 goroutine
// （对齐 cmd/server）。未配置注册文件时为空操作，返回的停止函数保证可安全调用。
func startCollectorRegistryReload(cfg *config.Config) func() {
	if cfg == nil || cfg.CollectorRegistryPath == "" || cfg.Registry == nil {
		return func() {}
	}
	reloadCh := make(chan os.Signal, 1)
	signal.Notify(reloadCh, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-reloadCh:
				slog.Info("received SIGHUP, reloading collector registry")
				if err := cfg.Registry.Reload(); err != nil {
					slog.Error("reload collector registry failed", "error", err)
				} else {
					// 同步更新 DefaultCollectors（并发安全）
					cfg.DefaultCollectors = cfg.Registry.GetCollectorNames()
					slog.Info("collector registry reloaded", "collectors", len(cfg.DefaultCollectors))
				}
			}
		}
	}()
	return func() {
		signal.Stop(reloadCh)
		close(done)
	}
}

// run 装配并启动 HTTP 服务器；ctx 取消（SIGINT/SIGTERM）后优雅关闭：
// http.Server.Shutdown（5s 超时）→ 关闭 store/auth。测试可用已取消的 ctx 驱动。
func run(ctx context.Context, cfg *config.Config) error {
	handles, err := assemble(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = handles.Close() }()

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Port),
		Handler:      handles.Router,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	serveErr := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	slog.Info("joblens server started", "addr", srv.Addr)

	if pprofAddr := os.Getenv("TAP_PPROF_ADDR"); pprofAddr != "" {
		go func() {
			slog.Info("pprof listening", "addr", pprofAddr)
			_ = http.ListenAndServe(pprofAddr, nil)
		}()
	}

	// SIGHUP 热重载采集器注册文件
	stopReload := startCollectorRegistryReload(cfg)
	defer stopReload()

	select {
	case err := <-serveErr:
		return fmt.Errorf("http server 异常退出: %w", err)
	case <-ctx.Done():
		slog.Info("shutting down server...")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("server forced to shutdown: %w", err)
	}

	slog.Info("server exited")
	return nil
}

func main() {
	// 引导阶段先用 Info 级别，确保配置加载失败等早期日志可见
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))

	slog.Info("starting joblens server")

	// 加载配置
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	// 应用配置的日志级别（TAP_LOG_LEVEL），替换引导阶段的默认 Info 级别
	logLevel := parseLogLevel(cfg.LogLevel)
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	})))

	slog.Info("config loaded", "port", cfg.Port, "log_level", logLevel.String())

	// 设置 Gin 模式（与 cmd/server 一致：外部未指定时用 Release）
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}

	// SIGINT/SIGTERM → 取消 ctx → 优雅关闭
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg); err != nil {
		slog.Error("joblens server stopped with error", "error", err)
		os.Exit(1)
	}
}
