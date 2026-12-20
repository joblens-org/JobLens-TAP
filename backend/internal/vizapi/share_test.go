// share_test.go 移植 legacy/backend/tests/test_share_api.py 的 cookie 面断言。
// 分享创建已随统一令牌模型删除（公网收敛），仅保留访问令牌管理面断言。
package vizapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAgentTokenLifecycle 对齐
// test_agent_token_lifecycle_uses_server_session_groups_and_no_store_header。
func TestAgentTokenLifecycle(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})

	empty := env.do(http.MethodGet, "/api/v2/joblens/agent-token", nil, nil)
	if empty.Code != http.StatusOK || empty.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("empty status=%d cache=%q", empty.Code, empty.Header().Get("Cache-Control"))
	}
	emptyBody := decodeJSONBody(t, empty)
	if emptyBody["data"] != nil {
		t.Fatalf("empty data=%v want null", emptyBody["data"])
	}
	if meta, ok := emptyBody["meta"].(map[string]any); !ok || len(meta) != 0 {
		t.Fatalf("empty meta=%v want {}", emptyBody["meta"])
	}

	first := env.do(http.MethodPost, "/api/v2/joblens/agent-token", map[string]any{"user_groups": []string{"body-group"}}, nil)
	second := env.do(http.MethodPost, "/api/v2/joblens/agent-token", map[string]any{"user_groups": []string{"body-group"}}, nil)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("create status=%d/%d", first.Code, second.Code)
	}
	firstRow := mustData(t, first)
	secondRow := mustData(t, second)
	if firstRow["username"] != "dev-user" || secondRow["username"] != "dev-user" {
		t.Fatalf("username=%v/%v", firstRow["username"], secondRow["username"])
	}
	if firstRow["token"] == secondRow["token"] {
		t.Fatal("rotate 未生成新 token")
	}
	// user_groups 取服务端 session 快照（忽略请求体 body-group）。
	if secondRow["user_groups"] != `["dev-group"]` {
		t.Fatalf("user_groups=%q", secondRow["user_groups"])
	}
	// 管理员会话（dev 模式 fallback 为管理员）的快照固化进令牌。
	if numberValue(secondRow["is_admin"]) != 1 {
		t.Fatalf("is_admin=%v want=1", secondRow["is_admin"])
	}
	if numberValue(secondRow["revoked"]) != 0 {
		t.Fatalf("revoked=%v", secondRow["revoked"])
	}

	afterRotate := env.do(http.MethodGet, "/api/v2/joblens/agent-token", nil, nil)
	if afterRotate.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache=%q", afterRotate.Header().Get("Cache-Control"))
	}
	if mustData(t, afterRotate)["token"] != secondRow["token"] {
		t.Fatal("GET 未返回轮换后的 token")
	}

	deleted := env.do(http.MethodDelete, "/api/v2/joblens/agent-token", nil, nil)
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete status=%d", deleted.Code)
	}
	if body := decodeJSONBody(t, deleted); body["data"] != nil {
		t.Fatalf("delete body=%v", body)
	}
	afterDelete := env.do(http.MethodGet, "/api/v2/joblens/agent-token", nil, nil)
	if numberValue(mustData(t, afterDelete)["revoked"]) != 1 {
		t.Fatalf("after delete revoked=%v", mustData(t, afterDelete)["revoked"])
	}
}

// TestCookieAuthEndpointsRequireSessionExternalTicket 对齐
// test_cookie_auth_endpoints_require_session_when_external_ticket_mode。
func TestCookieAuthEndpointsRequireSessionExternalTicket(t *testing.T) {
	env := newShareFaceEnv(t, "external_ticket", []map[string]any{slurmCluster("cluster-a")})
	rec := env.do(http.MethodGet, "/api/v2/joblens/agent-token", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", rec.Code)
	}
	if body := decodeJSONBody(t, rec); body["detail"] != "No valid session" {
		t.Fatalf("body=%v", body)
	}
}

// mustData 取响应体 data 对象；非对象时 fail。
func mustData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	body := decodeJSONBody(t, rec)
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 非对象: %v (body=%v)", body["data"], body)
	}
	return data
}

// numberValue 把 JSON 数字（float64）归一为 int；非数字返回 -1。
func numberValue(value any) int {
	if number, ok := value.(float64); ok {
		return int(number)
	}
	return -1
}
