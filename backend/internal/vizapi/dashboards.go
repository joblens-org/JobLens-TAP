// dashboards.go 仪表盘配置持久化路由（Phase 3 Task 7）。
//
// 移植权威：legacy/backend/api/dashboards.py。调用方把本组路由挂到
// /api/v2/joblens（对照 Python main.py 的 include_router(prefix=...)）：
//
//	GET    /dashboards        admin    列表
//	GET    /dashboards/{uid}  公开     单条
//	PUT    /dashboards/{uid}  admin    upsert（config 必须是含 tabs 或 panels 数组的 JSON dict）
//	DELETE /dashboards/{uid}  admin    删除
//
// 响应形态：全部为旧 {status,msg,data}，HTTP 恒 200（FastAPI 返回 dict 的默认行为），
// 业务状态（200/403/400/404）写在 body.status 中。
package vizapi

import (
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

// DashboardDeps 仪表盘与采集器元数据路由依赖（T11 装配用）。
type DashboardDeps struct {
	Config *config.Config
	Store  *store.Store
	Auth   *auth.Store
}

// dashboardHandler 持有路由共享依赖。
type dashboardHandler struct {
	deps     DashboardDeps
	authDeps AuthDeps
}

// RegisterDashboardRoutes 注册仪表盘与采集器元数据路由（调用方挂到 /api/v2/joblens 组）。
func RegisterDashboardRoutes(rg *gin.RouterGroup, deps DashboardDeps) {
	newDashboardHandler(deps).register(rg)
}

// newDashboardHandler 构造 handler，认证解析复用 T9 的 AuthDeps。
func newDashboardHandler(deps DashboardDeps) *dashboardHandler {
	return &dashboardHandler{
		deps:     deps,
		authDeps: AuthDeps{Config: deps.Config, Store: deps.Store, Auth: deps.Auth},
	}
}

// register 注册 5 条路由（对照 dashboards.py 与 collectors.py）。
func (h *dashboardHandler) register(rg *gin.RouterGroup) {
	rg.GET("/dashboards", h.listDashboards)
	rg.GET("/dashboards/:uid", h.getDashboard)
	rg.PUT("/dashboards/:uid", h.putDashboard)
	rg.DELETE("/dashboards/:uid", h.deleteDashboard)
	rg.GET("/collectors", h.listCollectors)
}

// dashboardIdentity 对照 dashboards.py 的 get_username_from_request /
// get_is_admin_from_request：复用 T9 会话解析（currentUser）取用户名与管理员标志，
// 无会话时用户名为空、非管理员；解析异常写 500 并返回 ok=false。
//
// 说明：dashboards 端点自判 admin，不走 requireAdmin——后者会写 T9 的
// 403 {"detail":"Admin privileges required"}；而 dashboards.py 要求旧
// {status:"403",msg:"forbidden",data:null}（HTTP 200）。
func (h *dashboardHandler) dashboardIdentity(c *gin.Context) (string, bool, bool) {
	user, err := currentUser(c, h.authDeps)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return "", false, false
	}
	if user == nil {
		return "", false, true
	}
	return user.Username, user.IsAdmin, true
}

// dashboardRow 是仪表盘行的对外投影（snake_case 对齐 Python dict(row) 的列名，
// 见 store/schema.sql 的 joblens_dashboards 表）。
type dashboardRow struct {
	ID        int64  `json:"id"`
	UID       string `json:"uid"`
	Title     string `json:"title"`
	Config    string `json:"config"`
	Owner     string `json:"owner"`
	IsPublic  int64  `json:"is_public"`
	Version   int64  `json:"version"`
	CreatedAt any    `json:"created_at"`
	UpdatedAt any    `json:"updated_at"`
}

// dashboardRowFrom 把 store.Dashboard 映射为对外投影。
// is_public 输出 0/1（Python sqlite3 的 INTEGER 原样序列化，非 bool）；
// created_at/updated_at 为 null 时输出 JSON null。
func dashboardRowFrom(d *store.Dashboard) dashboardRow {
	isPublic := int64(0)
	if d.IsPublic {
		isPublic = 1
	}
	return dashboardRow{
		ID: d.ID, UID: d.UID, Title: d.Title, Config: d.Config, Owner: d.Owner,
		IsPublic: isPublic, Version: d.Version,
		CreatedAt: nullStringValue(d.CreatedAt), UpdatedAt: nullStringValue(d.UpdatedAt),
	}
}

// nullStringValue 把 sql.NullString 映射为 string 或 nil（对齐 Python 的 str|None）。
func nullStringValue(v sql.NullString) any {
	if !v.Valid {
		return nil
	}
	return v.String
}

// getDashboard 对齐 dashboards.py get_dashboard（L26-32）：公开，无行返回 404。
func (h *dashboardHandler) getDashboard(c *gin.Context) {
	row, err := h.deps.Store.GetDashboard(c.Request.Context(), c.Param("uid"))
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if row == nil {
		writeLegacyDashboard(c, "404", "not found", nil)
		return
	}
	writeLegacyDashboard(c, "200", "ok", dashboardRowFrom(row))
}

// putDashboard 对齐 dashboards.py put_dashboard（L35-53）：
// admin → JSON 解析 → dict 且含 tabs/panels 数组 → 以当前用户名 upsert。
func (h *dashboardHandler) putDashboard(c *gin.Context) {
	username, isAdmin, ok := h.dashboardIdentity(c)
	if !ok {
		return
	}
	if !isAdmin {
		writeLegacyDashboard(c, "403", "forbidden", nil)
		return
	}
	// title/config 均为 Pydantic 必填 str；缺字段/类型不符对应 FastAPI 422。
	var payload struct {
		Title  *string `json:"title"`
		Config *string `json:"config"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil || payload.Title == nil || payload.Config == nil {
		abortDetail(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	var configObj any
	if err := json.Unmarshal([]byte(*payload.Config), &configObj); err != nil {
		writeLegacyDashboard(c, "400", "config is not valid JSON", nil)
		return
	}
	configMap, ok := configObj.(map[string]any)
	if !ok || (!isArrayField(configMap, "tabs") && !isArrayField(configMap, "panels")) {
		writeLegacyDashboard(c, "400", "config must contain tabs or panels array", nil)
		return
	}
	row, err := h.deps.Store.UpsertDashboard(
		c.Request.Context(), c.Param("uid"), *payload.Title, *payload.Config, username)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	writeLegacyDashboard(c, "200", "ok", dashboardRowFrom(row))
}

// deleteDashboard 对齐 dashboards.py delete_dashboard（L56-64）：admin；不存在 404。
func (h *dashboardHandler) deleteDashboard(c *gin.Context) {
	_, isAdmin, ok := h.dashboardIdentity(c)
	if !ok {
		return
	}
	if !isAdmin {
		writeLegacyDashboard(c, "403", "forbidden", nil)
		return
	}
	deleted, err := h.deps.Store.DeleteDashboard(c.Request.Context(), c.Param("uid"))
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	if !deleted {
		writeLegacyDashboard(c, "404", "not found", nil)
		return
	}
	writeLegacyDashboard(c, "200", "deleted", nil)
}

// listDashboards 对齐 dashboards.py list_dashboards（L67-73）：admin；全量列表。
func (h *dashboardHandler) listDashboards(c *gin.Context) {
	_, isAdmin, ok := h.dashboardIdentity(c)
	if !ok {
		return
	}
	if !isAdmin {
		writeLegacyDashboard(c, "403", "forbidden", nil)
		return
	}
	rows, err := h.deps.Store.ListDashboards(c.Request.Context(), nil)
	if err != nil {
		abortDetail(c, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]dashboardRow, 0, len(rows))
	for i := range rows {
		out = append(out, dashboardRowFrom(&rows[i]))
	}
	writeLegacyDashboard(c, "200", "ok", out)
}

// isArrayField 判断 m[key] 是否为 JSON 数组（对齐 Python isinstance(..., list)）。
func isArrayField(m map[string]any, key string) bool {
	value, ok := m[key]
	if !ok {
		return false
	}
	_, isList := value.([]any)
	return isList
}

// writeLegacyDashboard 写旧 {status,msg,data} 形态响应（HTTP 恒 200，业务码在 body）。
func writeLegacyDashboard(c *gin.Context, status, msg string, data any) {
	c.JSON(http.StatusOK, gin.H{"status": status, "msg": msg, "data": data})
}
