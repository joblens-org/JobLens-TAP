// dashboards_test.go 移植 legacy/backend/tests/test_dashboard_api.py 的断言。
//
// 覆盖：GET 404、PUT+GET version=1、二次 PUT version=2、DELETE 后 404、
// 非 admin 403、非法 JSON 400、tabs 结构 200、缺 tabs/panels 400，
// 另补充 list 形态、GET 不受 admin 限制、owner 取当前用户名。
package vizapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

// validDashboardConfig 等价 test_dashboard_api.py 的 VALID_CONFIG（含 panels 数组）。
const validDashboardConfig = `{"panels": [{"type": "graph", "title": "CPU"}]}`

// dashboardTestEnv 是注册了 dashboards/collectors 路由的测试环境。
type dashboardTestEnv struct {
	t      *testing.T
	engine *gin.Engine
	store  *store.Store
}

// newDashboardTestEnv 在临时 sqlite 上装配路由；mode 决定会话回落用户
// （dev → 内置 admin dev-user；disabled → anonymous 非 admin）。
func newDashboardTestEnv(t *testing.T, mode string) *dashboardTestEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "dashboards.db")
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
	cfg := &config.Config{}
	cfg.Viz.AuthMode = mode
	engine := gin.New()
	RegisterDashboardRoutes(engine.Group("/api/v2/joblens"),
		DashboardDeps{Config: cfg, Store: st, Auth: authStore})
	return &dashboardTestEnv{t: t, engine: engine, store: st}
}

// requestJSON 执行一次 JSON 请求（body 为 nil 时不带请求体）。
func (e *dashboardTestEnv) requestJSON(method, path string, body any) *httptest.ResponseRecorder {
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
	rec := httptest.NewRecorder()
	e.engine.ServeHTTP(rec, req)
	return rec
}

// dashboardData 返回响应体 data 对象（非对象时 fail）。
func dashboardData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	body := decodeJSONBody(t, rec)
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 非对象: %v body=%v", body["data"], body)
	}
	return data
}

// jsonInt 读取 JSON 解码后的整数值（float64）。
func jsonInt(t *testing.T, v any) int {
	t.Helper()
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("非 JSON number: %#v", v)
	}
	return int(f)
}

func TestDashboardGetNonexistentReturns404(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	rec := env.requestJSON(http.MethodGet, "/api/v2/joblens/dashboards/nonexistent", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP=%d want=200", rec.Code)
	}
	body := decodeJSONBody(t, rec)
	if body["status"] != "404" || body["msg"] != "not found" {
		t.Fatalf("body=%v", body)
	}
	if body["data"] != nil {
		t.Fatalf("data=%v want=null", body["data"])
	}
}

func TestDashboardPutThenGetReturns200AndVersion1(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash1", map[string]any{
		"title": "My Dashboard", "config": validDashboardConfig,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP=%d want=200", rec.Code)
	}
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" {
		t.Fatalf("status=%v body=%v", body["status"], body)
	}
	data := dashboardData(t, rec)
	if got := jsonInt(t, data["version"]); got != 1 {
		t.Fatalf("version=%d want=1", got)
	}
	if data["config"] != validDashboardConfig || data["title"] != "My Dashboard" {
		t.Fatalf("data=%v", data)
	}
	if got := jsonInt(t, data["is_public"]); got != 0 {
		t.Fatalf("is_public=%d want=0（Python INTEGER 原样序列化）", got)
	}

	rec = env.requestJSON(http.MethodGet, "/api/v2/joblens/dashboards/dash1", nil)
	body = decodeJSONBody(t, rec)
	if body["status"] != "200" {
		t.Fatalf("GET status=%v", body["status"])
	}
	data = dashboardData(t, rec)
	if jsonInt(t, data["version"]) != 1 || data["config"] != validDashboardConfig {
		t.Fatalf("GET data=%v", data)
	}
}

func TestDashboardPutTwiceIncrementsVersion(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash2", map[string]any{
		"title": "V1", "config": validDashboardConfig,
	})
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash2", map[string]any{
		"title": "V2", "config": validDashboardConfig,
	})
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" {
		t.Fatalf("status=%v", body["status"])
	}
	if got := jsonInt(t, dashboardData(t, rec)["version"]); got != 2 {
		t.Fatalf("version=%d want=2", got)
	}
}

func TestDashboardDeleteThenGetReturns404(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash3", map[string]any{
		"title": "To Delete", "config": validDashboardConfig,
	})
	rec := env.requestJSON(http.MethodDelete, "/api/v2/joblens/dashboards/dash3", nil)
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" || body["msg"] != "deleted" {
		t.Fatalf("delete body=%v", body)
	}
	rec = env.requestJSON(http.MethodGet, "/api/v2/joblens/dashboards/dash3", nil)
	body = decodeJSONBody(t, rec)
	if body["status"] != "404" {
		t.Fatalf("GET after delete status=%v", body["status"])
	}
}

func TestDashboardDeleteNonexistentReturns404(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	rec := env.requestJSON(http.MethodDelete, "/api/v2/joblens/dashboards/missing", nil)
	body := decodeJSONBody(t, rec)
	if body["status"] != "404" || body["msg"] != "not found" {
		t.Fatalf("body=%v", body)
	}
}

func TestDashboardNonAdminPutReturns403(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash4", map[string]any{
		"title": "Forbidden", "config": validDashboardConfig,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP=%d want=200", rec.Code)
	}
	body := decodeJSONBody(t, rec)
	if body["status"] != "403" || body["msg"] != "forbidden" {
		t.Fatalf("body=%v", body)
	}
}

func TestDashboardNonAdminDeleteReturns403(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	if _, err := env.store.UpsertDashboard(context.Background(), "dash-d", "T", validDashboardConfig, "o"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rec := env.requestJSON(http.MethodDelete, "/api/v2/joblens/dashboards/dash-d", nil)
	body := decodeJSONBody(t, rec)
	if body["status"] != "403" || body["msg"] != "forbidden" {
		t.Fatalf("body=%v", body)
	}
}

func TestDashboardNonAdminListReturns403(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	rec := env.requestJSON(http.MethodGet, "/api/v2/joblens/dashboards", nil)
	body := decodeJSONBody(t, rec)
	if body["status"] != "403" || body["msg"] != "forbidden" {
		t.Fatalf("body=%v", body)
	}
}

func TestDashboardGetIsNotAdminGated(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	if _, err := env.store.UpsertDashboard(context.Background(), "public-dash", "T", validDashboardConfig, "o"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rec := env.requestJSON(http.MethodGet, "/api/v2/joblens/dashboards/public-dash", nil)
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" {
		t.Fatalf("status=%v body=%v", body["status"], body)
	}
}

func TestDashboardInvalidConfigJSONReturns400(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash5", map[string]any{
		"title": "Bad Config", "config": "not-json{",
	})
	body := decodeJSONBody(t, rec)
	if body["status"] != "400" || body["msg"] != "config is not valid JSON" {
		t.Fatalf("body=%v", body)
	}
}

func TestDashboardNonDictConfigReturns400(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	for _, config := range []string{`[1, 2]`, `123`, `"str"`, `null`} {
		rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash-nondict", map[string]any{
			"title": "Bad Config", "config": config,
		})
		body := decodeJSONBody(t, rec)
		if body["status"] != "400" || body["msg"] != "config must contain tabs or panels array" {
			t.Fatalf("config=%s body=%v", config, body)
		}
	}
}

func TestDashboardWithoutTabsOrPanelsReturns400(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash7", map[string]any{
		"title": "No Structure", "config": `{"version": 2}`,
	})
	body := decodeJSONBody(t, rec)
	if body["status"] != "400" || body["msg"] != "config must contain tabs or panels array" {
		t.Fatalf("body=%v", body)
	}
}

func TestDashboardTabsConfigReturns200(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	tabsConfig := `{"version": 2, "tabs": [{"id": "t1", "label": "Resources", "panels": []}]}`
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/dash6", map[string]any{
		"title": "Tabs Dashboard", "config": tabsConfig,
	})
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" {
		t.Fatalf("status=%v body=%v", body["status"], body)
	}
	if dashboardData(t, rec)["config"] != tabsConfig {
		t.Fatalf("config 未原样回显")
	}
}

func TestDashboardOwnerIsCurrentUsername(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	rec := env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/owned", map[string]any{
		"title": "Owned", "config": validDashboardConfig,
	})
	if got := dashboardData(t, rec)["owner"]; got != "dev-user" {
		t.Fatalf("owner=%v want=dev-user", got)
	}
}

func TestDashboardListShape(t *testing.T) {
	env := newDashboardTestEnv(t, "dev")
	env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/list-a", map[string]any{
		"title": "A", "config": validDashboardConfig,
	})
	env.requestJSON(http.MethodPut, "/api/v2/joblens/dashboards/list-b", map[string]any{
		"title": "B", "config": validDashboardConfig,
	})
	rec := env.requestJSON(http.MethodGet, "/api/v2/joblens/dashboards", nil)
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" || body["msg"] != "ok" {
		t.Fatalf("body=%v", body)
	}
	rows, ok := body["data"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("data 非长度 2 的数组: %v", body["data"])
	}
	keys := map[string]bool{
		"id": true, "uid": true, "title": true, "config": true, "owner": true,
		"is_public": true, "version": true, "created_at": true, "updated_at": true,
	}
	uids := map[string]bool{}
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("行非对象: %#v", raw)
		}
		if len(row) != len(keys) {
			t.Fatalf("行列数=%d want=%d row=%v", len(row), len(keys), row)
		}
		for k := range keys {
			if _, ok := row[k]; !ok {
				t.Fatalf("缺列 %s: %v", k, row)
			}
		}
		uids[row["uid"].(string)] = true
	}
	if !uids["list-a"] || !uids["list-b"] {
		t.Fatalf("uids=%v", uids)
	}
}
