// csrf.go 认证会话解析中间件与 CSRF 装配（Phase 3 Task 9）。
//
// 与 legacy 基线的对应关系（重要）：
//   - legacy Python 的 app/main.py **没有**全局会话/CSRF 中间件；会话解析发生在
//     每个端点的 get_user_from_request（auth/state.py:431-443），CSRF 仅由
//     passwd.py 的 _require_admin_csrf（passwd.py:416-422）在 4 个 admin 写端点
//     强制，顺序为「先 admin → 再 CSRF」。
//   - 本文件把「会话解析」收拢为可装配的 gin 中间件（AuthMiddleware），并让
//     admin 写路径复用同一「admin → CSRF」顺序；其余路径保留 legacy 的逐路由
//     自鉴权语义，避免把公共端点（query_clusters/health/...）或凭证端点
//     （/api/v2/share|agent，URL token 即凭证）误伤为 401。
//   - 受保护前端面路径（cookie 面）在外部模式下由中间件统一返回 legacy 的
//     401 {"detail":"No valid session"}，与各端点自身解析结果一致。
//   - T6 详情流 POST /api/v2/joblens/job_monitor_data/stream 不在此处鉴权：
//     legacy 由 streaming.py 自行解析会话/CSRF（streaming.py:196-321 无 CSRF 校验），
//     交由 streaming.go 保持原语义（见 csrf_test.go 的豁免证明）。
package vizapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

// authUserContextKey 是 AuthMiddleware 写入 gin.Context 的用户键。
const authUserContextKey = "joblens.auth.user"

// AuthDeps 认证路由与中间件的依赖（T11 装配用）。
type AuthDeps struct {
	Config *config.Config
	Store  *store.Store
	// Auth 是已 Open 的 auth 域 store；nil 允许（装配方按模式决定，如 disabled/dev
	// 无需持久化认证时可不提供）。
	Auth *auth.Store
}

// AuthUser 返回 AuthMiddleware 已解析的当前用户；未解析或未认证返回 nil。
// 供 T2-T8 处理器复用同一会话解析结果（等价 legacy get_user_from_request）。
func AuthUser(c *gin.Context) *store.SessionUser {
	value, ok := c.Get(authUserContextKey)
	if !ok {
		return nil
	}
	user, _ := value.(*store.SessionUser)
	return user
}

// modeOf 读取当前认证模式；Config 缺失/空串时按 legacy 默认 disabled 处理。
func modeOf(deps AuthDeps) string {
	if deps.Config == nil {
		return "disabled"
	}
	mode := deps.Config.Viz.AuthMode
	if mode == "" {
		return "disabled"
	}
	return mode
}

// sessionTTL 返回会话 cookie Max-Age（秒）：优先 SessionTTL，其次 SessionTTLSeconds，
// 均缺省时回落 legacy 默认 28800。
func sessionTTL(deps AuthDeps) int {
	if deps.Config != nil {
		v := deps.Config.Viz
		if v.SessionTTL > 0 {
			return int(v.SessionTTL.Seconds())
		}
		if v.SessionTTLSeconds > 0 {
			return v.SessionTTLSeconds
		}
	}
	return 28800
}

// cookieSecure 返回 __Host- cookie 的 Secure 标记。
func cookieSecure(deps AuthDeps) bool {
	return deps.Config != nil && bool(deps.Config.Viz.CookieSecure)
}

// loadUser 对照 legacy get_user_from_request：disabled/dev 回落 fallback_user；
// 其余模式读 session cookie，经 auth 域 store（Auth 优先，Store 兜底）解析。
func loadUser(ctx context.Context, c *gin.Context, deps AuthDeps) (*store.SessionUser, error) {
	mode := modeOf(deps)
	if mode == "disabled" || mode == "dev" {
		user := auth.FallbackUser(mode)
		return &user, nil
	}
	sessionID := requestSessionID(c)
	if sessionID == "" {
		return nil, nil
	}
	if deps.Auth != nil {
		return deps.Auth.GetUser(ctx, sessionID)
	}
	if deps.Store == nil {
		return nil, nil
	}
	session, err := deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, nil
	}
	user := session.User
	user.IsAdmin = user.IsAdmin || containsString(user.Permissions, auth.AdminPermission)
	return &user, nil
}

// currentUser 优先取中间件已解析的用户（避免重复查库），否则现场解析。
func currentUser(c *gin.Context, deps AuthDeps) (*store.SessionUser, error) {
	if value, ok := c.Get(authUserContextKey); ok {
		if user, ok := value.(*store.SessionUser); ok {
			return user, nil
		}
	}
	return loadUser(c.Request.Context(), c, deps)
}

// requestSessionID 读取 session cookie（名称与 legacy 常量一致）。
func requestSessionID(c *gin.Context) string {
	value, err := c.Cookie(auth.SessionCookieName)
	if err != nil {
		return ""
	}
	return value
}

// AuthMiddleware 会话解析（写方法含 CSRF 校验；公网 fail-closed）。
//
// 分派规则：
//  1. disabled/dev：回落 FallbackUser，不拦截任何请求（本地开发语义）。
//  2. 其余模式（fail-closed）：
//     - /auth/admin/ 写方法：按 _require_admin_csrf 顺序校验 admin → CSRF
//     （403 "Admin privileges required" / 403 "CSRF validation failed"）；GET 交面内自判。
//     - 豁免路径（isExemptPath）：/health、/data/（TAP 面自鉴权）、/auth/（面内自鉴权）、
//     /api/v2/agent/（访问令牌自鉴权）放行。
//     - 其余全部路径：无有效会话 → 401 {"detail":"No valid session"}。
//
// 解析出的用户写入 gin.Context（AuthUser 读取）。
func AuthMiddleware(deps AuthDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		user, err := loadUser(c.Request.Context(), c, deps)
		if err != nil {
			abortDetail(c, http.StatusInternalServerError, "internal error")
			return
		}
		// typed nil 也写入：AuthUser 需区分「未解析」与「解析为未认证」。
		c.Set(authUserContextKey, user)

		mode := modeOf(deps)
		if mode == "disabled" || mode == "dev" {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		if isAdminAuthPath(path) {
			if isWriteMethod(c.Request.Method) && !requireAdminCSRF(c, deps) {
				return // 已写出 403
			}
			c.Next()
			return
		}
		if isExemptPath(path) {
			c.Next()
			return
		}
		if user == nil {
			abortDetail(c, http.StatusUnauthorized, "No valid session")
			return
		}
		c.Next()
	}
}

// requireAdmin 对照 _require_admin：无用户或非管理员 → 403 "Admin privileges required"。
func requireAdmin(c *gin.Context, deps AuthDeps) (*store.SessionUser, bool) {
	user, err := currentUser(c, deps)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	if user == nil || !user.IsAdmin {
		abortDetail(c, http.StatusForbidden, "Admin privileges required")
		return nil, false
	}
	return user, true
}

// requireAdminCSRF 对照 _require_admin_csrf：先 admin → 再校验 x-csrf-token。
// 失败分别写 403 "Admin privileges required" / 403 "CSRF validation failed"。
func requireAdminCSRF(c *gin.Context, deps AuthDeps) bool {
	if _, ok := requireAdmin(c, deps); !ok {
		return false
	}
	return validateSessionCSRF(c, deps)
}

func requireSessionCSRF(c *gin.Context, deps AuthDeps) bool {
	if mode := modeOf(deps); mode == "dev" || mode == "disabled" {
		return true
	}
	return validateSessionCSRF(c, deps)
}

func validateSessionCSRF(c *gin.Context, deps AuthDeps) bool {
	if deps.Auth == nil {
		// 无 auth store 无法校验 CSRF：admin 写路径 fail-closed。
		abortDetail(c, http.StatusForbidden, "CSRF validation failed")
		return false
	}
	valid, err := deps.Auth.ValidateCSRF(c.Request.Context(), requestSessionID(c), c.GetHeader("X-CSRF-Token"))
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return false
	}
	if !valid {
		abortDetail(c, http.StatusForbidden, "CSRF validation failed")
		return false
	}
	return true
}

// isWriteMethod 对照 legacy isWriteMethod/CheckWrite：GET/HEAD/OPTIONS 为读，其余为写。
func isWriteMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// isAdminAuthPath 判断是否为 legacy passwd.py 的 admin 端路径（CSRF 唯一强制处）。
func isAdminAuthPath(path string) bool {
	switch path {
	case "/auth/admin/access-codes", "/auth/admin/password":
		return true
	}
	return strings.HasPrefix(path, "/auth/admin/access-codes/")
}

// isExemptPath 是公网 fail-closed 认证的豁免表（不在表内一律要求有效会话）。
//   - /health 与 /api/v2/joblens/health：统一健康探针（监控面板与前端双入口）；
//   - /ready 与 /api/v2/joblens/ready：依赖就绪探针（只返回 ready/unready）；
//   - /data/：TAP 数据面，由 TAPAuth（Bearer 访问令牌 + IP 白名单）自行鉴权；
//   - /auth/：认证面，登录流程与 session/CSRF 逻辑均由面内处理；
//   - /api/v2/agent/：访问令牌面，由路径 token 校验处理。
func isExemptPath(path string) bool {
	switch path {
	case "/api/v2/joblens/mcp": // 仅协议入口自行校验 Bearer，签发和撤销仍需会话
		return true
	case "/health", "/api/v2/joblens/health", "/ready", "/api/v2/joblens/ready":
		return true
	}
	for _, prefix := range []string{"/data/", "/auth/", "/api/v2/agent/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// abortDetail 写出 legacy HTTPException 形态错误体 {"detail": message} 并终止链。
func abortDetail(c *gin.Context, status int, message string) {
	c.AbortWithStatusJSON(status, gin.H{"detail": message})
}

// ErrCORSAllowedWildcard 对照 legacy main.py:301 启动拒绝：白名单不得含 "*"。
var ErrCORSAllowedWildcard = errors.New("CORS_ALLOWED_ORIGINS 不能包含 '*'；带凭证请求必须配置明确 Origin")

// CORSAllowedOriginsFromEnv 对照 legacy app/main.py:298-301：逗号分隔白名单，
// 去空白/去空项；含 "*" 直接报错（带凭证请求必须显式 Origin）。
func CORSAllowedOriginsFromEnv() ([]string, error) {
	origins := []string{}
	for _, item := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		if origin := strings.TrimSpace(item); origin != "" {
			origins = append(origins, origin)
		}
	}
	for _, origin := range origins {
		if origin == "*" {
			return nil, ErrCORSAllowedWildcard
		}
	}
	return origins, nil
}

// CORSMiddleware 对照 legacy CORSMiddleware：allow_credentials=true、
// methods/headers="*"，仅对显式白名单 Origin 回显。
//
// 简化说明（与 starlette 的差异）：starlette 对预检会回显请求的 method/header 集合；
// 本实现直接使用 "*"，且对未命中白名单的预检返回 204 且不带 CORS 头——两者对
// 浏览器判定（无 Access-Control-Allow-Origin 即拒绝）等价。
func CORSMiddleware(allowedOrigins []string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		allowed[origin] = struct{}{}
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		_, originAllowed := allowed[origin]
		if origin != "" && originAllowed {
			header := c.Writer.Header()
			header.Set("Access-Control-Allow-Origin", origin)
			header.Set("Access-Control-Allow-Credentials", "true")
			header.Add("Vary", "Origin")
		}
		if c.Request.Method == http.MethodOptions {
			if originAllowed {
				c.Header("Access-Control-Allow-Methods", "*")
				c.Header("Access-Control-Allow-Headers", "*")
			}
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
