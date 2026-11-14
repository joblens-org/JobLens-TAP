// auth.go 认证 HTTP 路由（Phase 3 Task 9）。
//
// 13 条路由（无前缀，路径自带 /auth；挂根路由）：
//
//	GET  /auth/mode
//	GET  /auth/me
//	GET  /auth/csrf
//	POST /auth/logout
//	GET  /auth/external/start
//	GET  /auth/external/callback
//	GET  /auth/oidc/login
//	GET  /auth/oidc/callback
//	POST /auth/passwd/login
//	POST /auth/admin/access-codes
//	GET  /auth/admin/access-codes
//	POST /auth/admin/access-codes/:id/revoke
//	PUT  /auth/admin/password
//
// 行为逐条对照 legacy：
//   - auth/routes.py（mode/me/csrf/logout/external start|callback、_safe_next_path、
//     _set_cookie/_clear_cookie、_exchange_ticket）
//   - auth/oidc.py（oidc login|callback、PKCE S256、state/nonce）
//   - auth/passwd.py（passwd login、access-code 管理、admin 改密、throttle）
//
// 错误体形态：这些端点 legacy 抛 HTTPException，FastAPI 序列化为 {"detail": "..."}，
// 故统一用 abortDetail 写出，而不是 envelope 的 err 形态（契约 §2 已冻结）。
package vizapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

// 与 legacy passwd.py 常量对表。
const (
	accessCodeMaxActive   = 50
	accessCodeDefaultPerm = "joblens:read"
)

// validAccessCodePermissions 对照 Python _VALID_CODE_PERMISSIONS。
var validAccessCodePermissions = map[string]struct{}{
	"joblens:user": {},
	"joblens:read": {},
}

// authHandler 持有 auth 路由的共享依赖与惰性 OIDC 客户端。
type authHandler struct {
	deps           AuthDeps
	exchangeClient *http.Client

	oidcOnce sync.Once
	oidc     *auth.OIDCClient
	oidcErr  error
}

// RegisterAuthRoutes 注册 /auth/* 路由（无前缀，路径自带 /auth）；调用方挂到根路由。
func RegisterAuthRoutes(r *gin.RouterGroup, deps AuthDeps) {
	h := &authHandler{
		deps: deps,
		// 部署约束（2026-11 已确认）：exchange_ticket 直连内网 fastink nginx
		// （IP + HTTPS，使用 ink 证书，hostname 不匹配），当前无法提供匹配的
		// CA/SNI，故沿用 legacy verify=False，timeout=10s。这是已知接受风险；
		// 若交换端点未来能提供可验证证书，应改为校验证书，禁止无条件跳过。
		exchangeClient: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				//nolint:gosec // 部署约束：ink 证书 + IP 访问，暂无可用 CA/SNI
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		},
	}
	r.GET("/auth/mode", h.mode)
	r.GET("/auth/me", h.me)
	r.GET("/auth/csrf", h.csrf)
	r.POST("/auth/logout", h.logout)
	r.GET("/auth/external/start", h.externalStart)
	r.GET("/auth/external/callback", h.externalCallback)
	r.GET("/auth/oidc/login", h.oidcLogin)
	r.GET("/auth/oidc/callback", h.oidcCallback)
	r.POST("/auth/passwd/login", h.passwdLogin)
	r.POST("/auth/admin/access-codes", h.createAccessCode)
	r.GET("/auth/admin/access-codes", h.listAccessCodes)
	r.POST("/auth/admin/access-codes/:id/revoke", h.revokeAccessCode)
	r.PUT("/auth/admin/password", h.changeAdminPassword)
}

// ------------------------------------------------------------------
// GET /auth/mode, GET /auth/me, GET /auth/csrf, POST /auth/logout
// ------------------------------------------------------------------

// mode 对照 routes.py:156-158：disabled 对前端显示为 dev。
func (h *authHandler) mode(c *gin.Context) {
	mode := modeOf(h.deps)
	if mode == "disabled" {
		mode = "dev"
	}
	c.JSON(http.StatusOK, gin.H{"auth_mode": mode})
}

// me 对照 routes.py:161-173：disabled/dev 回落 fallback_user；其余模式要求有效会话。
func (h *authHandler) me(c *gin.Context) {
	mode := modeOf(h.deps)
	if mode == "disabled" || mode == "dev" {
		user := auth.FallbackUser(mode)
		c.JSON(http.StatusOK, userPayload(&user))
		return
	}
	user, err := loadUser(c.Request.Context(), c, h.deps)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if user == nil {
		abortDetail(c, http.StatusUnauthorized, "No valid session")
		return
	}
	c.JSON(http.StatusOK, userPayload(user))
}

// csrf 对照 routes.py:176-189：disabled/dev → 501；无有效会话 → 401；
// 成功时轮换 token 并写入 CSRF cookie。
func (h *authHandler) csrf(c *gin.Context) {
	mode := modeOf(h.deps)
	if mode == "disabled" || mode == "dev" {
		abortDetail(c, http.StatusNotImplemented, "CSRF is not required in the current authentication mode")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusUnauthorized, "No valid session")
		return
	}
	token, err := h.deps.Auth.GetCSRFToken(c.Request.Context(), requestSessionID(c))
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if token == "" {
		abortDetail(c, http.StatusUnauthorized, "No valid session")
		return
	}
	h.setCookie(c, auth.CSRFCookieName, token)
	c.JSON(http.StatusOK, gin.H{"csrf_token": token})
}

// logout 对照 routes.py:192-200：删除会话并清双 cookie，幂等。
func (h *authHandler) logout(c *gin.Context) {
	if h.deps.Auth != nil {
		if err := h.deps.Auth.DeleteSession(c.Request.Context(), requestSessionID(c)); err != nil {
			abortDetail(c, http.StatusInternalServerError, "internal error")
			return
		}
	}
	h.clearCookie(c, auth.SessionCookieName)
	h.clearCookie(c, auth.CSRFCookieName)
	c.JSON(http.StatusOK, gin.H{"status": "logged_out"})
}

// ------------------------------------------------------------------
// GET /auth/external/start, GET /auth/external/callback
// ------------------------------------------------------------------

// externalStart 对照 routes.py:203-220：external_ticket/legacy_compat 专用；
// 生成一次性 login state，302 到外部 IdP launch URL。
func (h *authHandler) externalStart(c *gin.Context) {
	mode := modeOf(h.deps)
	if mode == "disabled" || mode == "dev" {
		abortDetail(c, http.StatusNotImplemented, "External login is not supported in the current authentication mode")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "External auth launch configuration is missing")
		return
	}
	viz := configVizOf(h.deps)
	if viz.AuthLaunchURLTmpl == "" {
		abortDetail(c, http.StatusInternalServerError, "External auth launch configuration is missing")
		return
	}
	state, err := h.deps.Auth.CreateLoginState(c.Request.Context(), auth.SafeNextPath(c.Query("next")))
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	callbackURL := strings.TrimRight(viz.AuthPublicBaseURL, "/") + "/auth/external/callback"
	launchURL := strings.ReplaceAll(viz.AuthLaunchURLTmpl, "{service_name}", serviceName(viz))
	separator := "?"
	if strings.Contains(launchURL, "?") {
		separator = "&"
	}
	query := "state=" + url.QueryEscape(state) +
		"&" + url.QueryEscape(redirectParam(viz)) + "=" + url.QueryEscape(callbackURL)
	http.SetCookie(c.Writer, auth.SessionCookie("__Host-joblens_login_state", state, cookieSecure(h.deps), 300))
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusTemporaryRedirect, launchURL+separator+query)
}

// externalCallback 对照 routes.py:223-249：消费 state → 票据交换 → 建会话 →
// 重定向前端 next（若配置 frontend base 则加前缀）。
func (h *authHandler) externalCallback(c *gin.Context) {
	mode := modeOf(h.deps)
	if mode == "disabled" || mode == "dev" {
		abortDetail(c, http.StatusNotImplemented, "External callback is not supported in the current authentication mode")
		return
	}
	ticket := c.Query("ticket")
	state := c.Query("state")
	if ticket == "" || state == "" {
		abortDetail(c, http.StatusUnprocessableEntity, "ticket and state are required")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "External auth exchange configuration is missing")
		return
	}
	boundState, cookieErr := c.Cookie("__Host-joblens_login_state")
	if cookieErr != nil || boundState != state {
		abortDetail(c, http.StatusBadRequest, "Invalid or expired state")
		return
	}
	nextPath, err := h.deps.Auth.ConsumeLoginState(c.Request.Context(), state)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if nextPath == "" {
		abortDetail(c, http.StatusBadRequest, "Invalid or expired state")
		return
	}
	h.clearCookie(c, "__Host-joblens_login_state")
	user, err := h.exchangeTicket(c.Request.Context(), ticket)
	if err != nil {
		var exErr *ticketExchangeError
		if errors.As(err, &exErr) {
			abortDetail(c, exErr.status, exErr.detail)
			return
		}
		abortDetail(c, http.StatusUnauthorized, "Ticket exchange failed")
		return
	}
	sessionID, csrfToken, err := h.deps.Auth.CreateSession(c.Request.Context(), *user, time.Duration(sessionTTL(h.deps))*time.Second)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	redirectTarget := nextPath
	if viz := configVizOf(h.deps); viz.FrontendPublicBaseURL != "" {
		redirectTarget = strings.TrimRight(viz.FrontendPublicBaseURL, "/") + nextPath
	}
	h.setCookie(c, auth.SessionCookieName, sessionID)
	h.setCookie(c, auth.CSRFCookieName, csrfToken)
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Redirect(http.StatusTemporaryRedirect, redirectTarget)
}

// ticketExchangeError 承载 _exchange_ticket 映射后的 HTTP 状态与 detail。
type ticketExchangeError struct {
	status int
	detail string
}

func (e *ticketExchangeError) Error() string { return e.detail }

// exchangeTicket 对照 routes.py:111-153：POST exchange_url（json ticket +
// service_secret，附带 X-FastINK-Service-Secret 头），失败/非 S00 → 401。
func (h *authHandler) exchangeTicket(ctx context.Context, ticket string) (*store.SessionUser, error) {
	viz := configVizOf(h.deps)
	exchangeURL := viz.AuthExchangeURL
	serviceSecret := viz.AuthServiceSecret
	if exchangeURL == "" || serviceSecret == "" {
		return nil, &ticketExchangeError{http.StatusInternalServerError, "External auth exchange configuration is missing"}
	}
	body, err := json.Marshal(map[string]string{"ticket": ticket, "service_secret": serviceSecret})
	if err != nil {
		return nil, &ticketExchangeError{http.StatusUnauthorized, "Ticket exchange failed"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, exchangeURL, bytes.NewReader(body))
	if err != nil {
		return nil, &ticketExchangeError{http.StatusUnauthorized, "Ticket exchange failed"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-FastINK-Service-Secret", serviceSecret)
	resp, err := h.exchangeClient.Do(req)
	if err != nil {
		return nil, &ticketExchangeError{http.StatusUnauthorized, "Ticket exchange failed"}
	}
	defer resp.Body.Close() //nolint:errcheck // 只读响应
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ticketExchangeError{http.StatusUnauthorized, "Ticket exchange failed"}
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ticketExchangeError{http.StatusUnauthorized, "Ticket exchange failed"}
	}
	if status := stringDefault(payload["status"], "S00"); status != "S00" {
		return nil, &ticketExchangeError{http.StatusUnauthorized, stringDefault(payload["msg"], "Ticket exchange rejected")}
	}
	user := identityFromTicketPayload(payload)
	if user.Username == "" {
		return nil, &ticketExchangeError{http.StatusUnauthorized, "Ticket exchange response missing username"}
	}
	return user, nil
}

// identityFromTicketPayload 对照 routes.py:97-108：data 包裹（dict 时取 data）→
// username 回退 user_id → permissions/groups/identity 字符串列表。
func identityFromTicketPayload(payload map[string]any) *store.SessionUser {
	data := payload
	if wrapped, ok := payload["data"].(map[string]any); ok {
		data = wrapped
	}
	username := stringDefault(data["username"], "")
	if username == "" {
		username = stringDefault(data["user_id"], "")
	}
	permissions := stringList(data["permissions"])
	return &store.SessionUser{
		Username:    username,
		Permissions: permissions,
		Groups:      stringList(data["groups"]),
		Identity:    stringList(data["identity"]),
		IsAdmin:     containsString(permissions, auth.AdminPermission),
	}
}

// ------------------------------------------------------------------
// GET /auth/oidc/login, GET /auth/oidc/callback
// ------------------------------------------------------------------

// oidcLogin 对照 oidc.py:138-164：仅 oidc 模式；生成 state/verifier/nonce，
// 以 PKCE S256 challenge 重定向到 authorization_endpoint。
func (h *authHandler) oidcLogin(c *gin.Context) {
	if modeOf(h.deps) != "oidc" {
		abortDetail(c, http.StatusNotImplemented, "OIDC login is not supported in the current authentication mode")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	client, err := h.oidcClient()
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	state, codeVerifier, nonce, err := h.deps.Auth.CreateOIDCState(c.Request.Context(), auth.SafeNextPath(c.Query("next")))
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.Redirect(http.StatusTemporaryRedirect, client.AuthCodeURL(state, nonce, auth.CodeChallengeS256(codeVerifier)))
}

// oidcCallback 对照 oidc.py:167-187：消费 state → 换码验签 → 建会话 →
// 重定向 next_path；state 无效 400，验签/nonce/缺用户名 401。
func (h *authHandler) oidcCallback(c *gin.Context) {
	if modeOf(h.deps) != "oidc" {
		abortDetail(c, http.StatusNotImplemented, "OIDC callback is not supported in the current authentication mode")
		return
	}
	code := c.Query("code")
	state := c.Query("state")
	if code == "" || len(state) < 16 {
		abortDetail(c, http.StatusUnprocessableEntity, "code and state are required")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	client, err := h.oidcClient()
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	result, err := client.Login(c.Request.Context(), h.deps.Auth, code, state)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidOIDCState):
			abortDetail(c, http.StatusBadRequest, "Invalid or expired state")
		case errors.Is(err, auth.ErrNonceMismatch):
			abortDetail(c, http.StatusUnauthorized, "nonce mismatch")
		case errors.Is(err, auth.ErrMissingUsername):
			abortDetail(c, http.StatusUnauthorized, "ID token is missing the username claim")
		default:
			abortDetail(c, http.StatusUnauthorized, "id_token validation failed")
		}
		return
	}
	sessionID, csrfToken, err := h.deps.Auth.CreateSession(c.Request.Context(), result.User, time.Duration(sessionTTL(h.deps))*time.Second)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	h.setCookie(c, auth.SessionCookieName, sessionID)
	h.setCookie(c, auth.CSRFCookieName, csrfToken)
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusTemporaryRedirect, result.NextPath)
}

// oidcClient 惰性构造 OIDC 客户端（discovery/JWKS 缓存由客户端自持）。
func (h *authHandler) oidcClient() (*auth.OIDCClient, error) {
	h.oidcOnce.Do(func() {
		settings, err := h.oidcSettings()
		if err != nil {
			h.oidcErr = err
			return
		}
		h.oidc = auth.NewOIDCClient(settings)
	})
	return h.oidc, h.oidcErr
}

// oidcSettings 从 VizConfig 组装 OIDC 设置；ADMIN_GROUPS 非法 JSON 直接报错
// （对照 legacy get_auth_oidc_settings 的 RuntimeError）。
func (h *authHandler) oidcSettings() (auth.OIDCSettings, error) {
	settings := auth.OIDCSettings{}
	if h.deps.Config == nil {
		return settings, errors.New("config missing")
	}
	viz := h.deps.Config.Viz
	adminGroups := []string{}
	raw := strings.TrimSpace(viz.OIDCAdminGroups)
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &adminGroups); err != nil {
			return settings, fmt.Errorf("JOBLENS_AUTH_OIDC_ADMIN_GROUPS 必须是 JSON 数组: %w", err)
		}
	}
	return auth.OIDCSettings{
		Issuer:      viz.OIDCIssuer,
		ClientID:    viz.OIDCClientID,
		RedirectURI: viz.OIDCRedirectURI,
		Scopes:      viz.OIDCScopes,
		AdminGroups: adminGroups,
		Timeout:     viz.OIDCTimeout,
		InsecureTLS: !bool(viz.OIDCTLSVerify),
	}, nil
}

// ------------------------------------------------------------------
// POST /auth/passwd/login
// ------------------------------------------------------------------

// loginRequest 对照 passwd.py LoginRequest（username≤64，password 1..256）。
type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// passwdLogin 对照 passwd.py:425-450：仅 passwd 模式；Origin 校验 → throttle →
// admin 密码 / access code → 建会话；429 锁定、401 凭证错误、403 跨站。
func (h *authHandler) passwdLogin(c *gin.Context) {
	if modeOf(h.deps) != "passwd" {
		abortDetail(c, http.StatusNotImplemented, "Password login is not supported in the current authentication mode")
		return
	}
	if !checkLoginOrigin(c, configVizOf(h.deps)) {
		return
	}
	var body loginRequest
	if err := bindJSON(c, &body); err != nil {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	if runeLen(body.Username) > 64 || body.Password == "" || runeLen(body.Password) > 256 {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	user, err := h.deps.Auth.PasswdLogin(c.Request.Context(), body.Username, body.Password, c.ClientIP())
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrLocked):
			abortDetail(c, http.StatusTooManyRequests, "Too many attempts. Please try again in 15 minutes.")
		case errors.Is(err, auth.ErrInvalidCredentials):
			abortDetail(c, http.StatusUnauthorized, "Invalid username or password")
		default:
			abortDetail(c, http.StatusInternalServerError, "internal error")
		}
		return
	}
	sessionID, csrfToken, err := h.deps.Auth.CreateSession(c.Request.Context(), *user, time.Duration(sessionTTL(h.deps))*time.Second)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	h.setCookie(c, auth.SessionCookieName, sessionID)
	h.setCookie(c, auth.CSRFCookieName, csrfToken)
	c.JSON(http.StatusOK, gin.H{"status": "ok", "user": userPayload(user)})
}

// checkLoginOrigin 对照 passwd.py:399-407：登录前无 session，用 Origin 头防跨站。
// 返回 false 表示已写出 403，调用方必须立即返回。
func checkLoginOrigin(c *gin.Context, viz config.VizConfig) bool {
	origin := c.GetHeader("Origin")
	if origin == "" {
		return true
	}
	if origin != expectedOrigin(viz.AuthPublicBaseURL) {
		abortDetail(c, http.StatusForbidden, "cross-origin login rejected")
		return false
	}
	return true
}

// expectedOrigin 对照 get_auth_public_base_url().rstrip("/").split("/auth")[0].rstrip("/")。
func expectedOrigin(publicBaseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	if idx := strings.Index(base, "/auth"); idx >= 0 {
		base = base[:idx]
	}
	return strings.TrimRight(base, "/")
}

// ------------------------------------------------------------------
// /auth/admin/access-codes, /auth/admin/password
// ------------------------------------------------------------------

// accessCodeCreate 对照 passwd.py AccessCodeCreate 请求体。
type accessCodeCreate struct {
	Label          string    `json:"label"`
	Permissions    *[]string `json:"permissions"`
	LinkedUsername *string   `json:"linked_username"`
	TTLHours       *float64  `json:"ttl_hours"`
}

// passwordChange 对照 passwd.py PasswordChange（current 1..256，new 10..256）。
type passwordChange struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// createAccessCode 对照 passwd.py:453-476：admin+CSRF；权限白名单 → 活跃上限 →
// 创建并一次性返回明文码。
func (h *authHandler) createAccessCode(c *gin.Context) {
	if !requireAdminCSRF(c, h.deps) {
		return
	}
	var body accessCodeCreate
	if err := bindJSON(c, &body); err != nil {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	permissions := []string{accessCodeDefaultPerm}
	if body.Permissions != nil {
		permissions = *body.Permissions
	}
	if runeLen(body.Label) > 64 || linkedUsernameInvalid(body.LinkedUsername) || ttlHoursInvalid(body.TTLHours) {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	invalid := []string{}
	for _, permission := range permissions {
		if _, ok := validAccessCodePermissions[permission]; !ok {
			invalid = append(invalid, permission)
		}
	}
	if len(invalid) > 0 {
		abortDetail(c, http.StatusBadRequest, fmt.Sprintf("Invalid permissions: %s", pythonListRepr(invalid)))
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	codes, err := h.deps.Auth.ListAccessCodes(c.Request.Context())
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	active := 0
	for _, code := range codes {
		if !code.Revoked {
			active++
		}
	}
	if active >= accessCodeMaxActive {
		abortDetail(c, http.StatusConflict, fmt.Sprintf("Active access code limit reached (%d). Please revoke one first.", accessCodeMaxActive))
		return
	}
	admin, err := currentUser(c, h.deps)
	if err != nil || admin == nil {
		abortDetail(c, http.StatusForbidden, "Admin privileges required")
		return
	}
	code, err := h.deps.Auth.CreateAccessCode(c.Request.Context(), body.Label, permissions, body.LinkedUsername, admin.Username, body.TTLHours)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code":  code,
		"label": body.Label,
		"note":  "The plaintext password is returned only once. Please distribute and save it now.",
	})
}

// listAccessCodes 对照 passwd.py:479-482：admin（GET 无副作用，不校验 CSRF）。
func (h *authHandler) listAccessCodes(c *gin.Context) {
	if _, ok := requireAdmin(c, h.deps); !ok {
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	codes, err := h.deps.Auth.ListAccessCodes(c.Request.Context())
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"codes": accessCodePayloads(codes)})
}

// revokeAccessCode 对照 passwd.py:485-490：admin+CSRF；不存在/已撤销 → 404。
func (h *authHandler) revokeAccessCode(c *gin.Context) {
	if !requireAdminCSRF(c, h.deps) {
		return
	}
	codeID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid access code id")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	revoked, err := h.deps.Auth.RevokeAccessCode(c.Request.Context(), codeID)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if !revoked {
		abortDetail(c, http.StatusNotFound, "Access code does not exist or has been revoked")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "revoked"})
}

// changeAdminPassword 对照 passwd.py:493-500：admin+CSRF；改密成功后撤销当前会话。
func (h *authHandler) changeAdminPassword(c *gin.Context) {
	if !requireAdminCSRF(c, h.deps) {
		return
	}
	var body passwordChange
	if err := bindJSON(c, &body); err != nil {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	if body.CurrentPassword == "" || runeLen(body.CurrentPassword) > 256 ||
		runeLen(body.NewPassword) < 10 || runeLen(body.NewPassword) > 256 {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	if h.deps.Auth == nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	updated, err := h.deps.Auth.UpdateAdminPassword(c.Request.Context(), body.CurrentPassword, body.NewPassword)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if !updated {
		abortDetail(c, http.StatusUnauthorized, "Current password is incorrect")
		return
	}
	if err := h.deps.Auth.DeleteSession(c.Request.Context(), requestSessionID(c)); err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "changed", "note": "Password changed. Please sign in again."})
}

// ------------------------------------------------------------------
// cookie / 序列化 / 小工具
// ------------------------------------------------------------------

// setCookie 对照 routes.py:62-71：Max-Age=TTL、HttpOnly、Secure（配置）、
// SameSite=Lax、Path=/。
func (h *authHandler) setCookie(c *gin.Context, name, value string) {
	http.SetCookie(c.Writer, auth.SessionCookie(name, value, cookieSecure(h.deps), sessionTTL(h.deps)))
}

// clearCookie 对照 routes.py:74-81：删除同名 cookie（即刻过期）。
func (h *authHandler) clearCookie(c *gin.Context, name string) {
	http.SetCookie(c.Writer, auth.ClearCookie(name, cookieSecure(h.deps)))
}

// userPayload 对照 UserIdentity.to_dict：nil 切片序列化为 []（Python 空列表）。
func userPayload(user *store.SessionUser) gin.H {
	return gin.H{
		"username":    user.Username,
		"permissions": nonNilStrings(user.Permissions),
		"groups":      nonNilStrings(user.Groups),
		"identity":    nonNilStrings(user.Identity),
		"is_admin":    user.IsAdmin,
	}
}

// accessCodePayloads 对照 Python dict(row) 的 JSON 形状：linked_username/expires_at
// 可为 null；revoked 为 0/1 整数（非 bool）；不含 code_hash（列表永不暴露哈希）。
func accessCodePayloads(codes []store.AccessCode) []gin.H {
	out := make([]gin.H, 0, len(codes))
	for _, code := range codes {
		var linked any
		if code.LinkedUsername.Valid {
			linked = code.LinkedUsername.String
		}
		var expires any
		if code.ExpiresAt.Valid {
			expires = code.ExpiresAt.Float64
		}
		revoked := 0
		if code.Revoked {
			revoked = 1
		}
		out = append(out, gin.H{
			"id":              code.ID,
			"label":           code.Label,
			"permissions":     nonNilStrings(code.Permissions),
			"linked_username": linked,
			"created_by":      code.CreatedBy,
			"created_at":      code.CreatedAt,
			"expires_at":      expires,
			"revoked":         revoked,
		})
	}
	return out
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// bindJSON 解析请求体；空体/非法 JSON 返回错误（调用方映射 422）。
func bindJSON(c *gin.Context, target any) error {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil || len(bytes.TrimSpace(body)) == 0 {
		return errors.New("empty body")
	}
	return json.Unmarshal(body, target)
}

// runeLen 按 Unicode 码点计数（pydantic max_length 语义）。
func runeLen(value string) int { return len([]rune(value)) }

func linkedUsernameInvalid(value *string) bool {
	return value != nil && runeLen(*value) > 64
}

// ttlHoursInvalid 对照 pydantic Field(gt=0, le=24*365)。
func ttlHoursInvalid(value *float64) bool {
	return value != nil && (*value <= 0 || *value > 24*365)
}

// pythonListRepr 复刻 Python list repr（f"Invalid permissions: {invalid}"）。
func pythonListRepr(items []string) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = "'" + strings.ReplaceAll(item, "'", `\'`) + "'"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// stringDefault 返回字符串值或默认值。
func stringDefault(value any, fallback string) string {
	if s, ok := value.(string); ok && s != "" {
		return s
	}
	return fallback
}

// stringList 对照 routes.py _string_list：字符串 → 单元素；序列 → 过滤转换
// 字符串/数字/布尔（数字/布尔按 Python str() 近似）。
func stringList(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			switch v := item.(type) {
			case string:
				out = append(out, v)
			case float64:
				out = append(out, strconv.FormatFloat(v, 'f', -1, 64))
			case bool:
				if v {
					out = append(out, "True")
				} else {
					out = append(out, "False")
				}
			}
		}
		return out
	}
	return []string{}
}

// serviceName / redirectParam 读取带 legacy 默认值的配置项。
func serviceName(viz config.VizConfig) string {
	if viz.AuthServiceName == "" {
		return "joblens"
	}
	return viz.AuthServiceName
}

func redirectParam(viz config.VizConfig) string {
	if viz.AuthRedirectParam == "" {
		return "redirect"
	}
	return viz.AuthRedirectParam
}

// configVizOf 从 AuthDeps 取 VizConfig（零值安全）。
func configVizOf(deps AuthDeps) config.VizConfig {
	if deps.Config == nil {
		return config.VizConfig{}
	}
	return deps.Config.Viz
}
