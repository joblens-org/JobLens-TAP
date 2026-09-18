// share_test.go 移植 legacy/backend/tests/test_share_api.py 的 cookie 面断言。
package vizapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCreateJobShareIdempotentPublicURL 对齐
// test_create_job_share_returns_idempotent_public_url。
func TestCreateJobShareIdempotentPublicURL(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	payload := map[string]any{
		"cluster_name": "cluster-a",
		"job_id":       "123.0'; DROP TABLE share_tokens; --",
		"user_groups":  []string{"ops", "analysis", "ops"},
	}

	first := env.do(http.MethodPost, "/api/v2/joblens/share", payload, nil)
	second := env.do(http.MethodPost, "/api/v2/joblens/share", payload, nil)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("status=%d/%d", first.Code, second.Code)
	}
	firstData := mustData(t, first)
	secondData := mustData(t, second)
	if firstData["token"] != secondData["token"] {
		t.Fatalf("token 不幂等: %v vs %v", firstData["token"], secondData["token"])
	}
	if firstData["url"] != "https://public.example/api/v2/share/"+firstData["token"].(string) {
		t.Fatalf("url=%v", firstData["url"])
	}
	if expires, _ := firstData["expires_at"].(string); expires == "" {
		t.Fatalf("expires_at=%v", firstData["expires_at"])
	}

	row, err := env.st.GetShareTokenByToken(context.Background(), firstData["token"].(string))
	if err != nil || row == nil {
		t.Fatalf("stored row=%v err=%v", row, err)
	}
	if row.JobID != payload["job_id"] {
		t.Fatalf("job_id=%q", row.JobID)
	}
	// 对齐 json.loads(stored["user_groups"]) == ["analysis", "ops"]（去重 + 排序）。
	if row.UserGroups != `["analysis", "ops"]` {
		t.Fatalf("user_groups=%q", row.UserGroups)
	}
}

// TestCreateJobShareMissingRequiredFields 对齐
// test_create_job_share_missing_required_fields_returns_business_error。
func TestCreateJobShareMissingRequiredFields(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	rec := env.do(http.MethodPost, "/api/v2/joblens/share", map[string]any{"cluster_name": "cluster-a"}, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", rec.Code)
	}
	errObj, ok := decodeJSONBody(t, rec)["error"].(map[string]any)
	if !ok || errObj["code"] != "INVALID_REQUEST" ||
		errObj["message"] != "cluster_name and job_id are required" {
		t.Fatalf("body=%v", decodeJSONBody(t, rec))
	}
}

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

// TestShareURLForwardedHeaders 对齐
// test_share_url_recovers_public_shape_from_forwarded_headers。
func TestShareURLForwardedHeaders(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	env.cfg.Viz.PublicBaseURL = ""
	rec := env.do(http.MethodPost, "/api/v2/joblens/share",
		map[string]any{"cluster_name": "cluster-a", "job_id": "42.0"},
		map[string]string{
			"X-Forwarded-Proto":  "https",
			"X-Forwarded-Host":   "ink.example",
			"X-Forwarded-Prefix": "/joblens",
		})
	data := mustData(t, rec)
	want := "https://ink.example/joblens/api/v2/share/" + data["token"].(string)
	if data["url"] != want {
		t.Fatalf("url=%v want=%s", data["url"], want)
	}
}

// TestShareURLFallbackRequestHost 对齐
// test_share_url_falls_back_to_request_host_without_headers。
func TestShareURLFallbackRequestHost(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	env.cfg.Viz.PublicBaseURL = ""
	rec := env.do(http.MethodPost, "/api/v2/joblens/share",
		map[string]any{"cluster_name": "cluster-a", "job_id": "42.0"}, nil)
	url, _ := mustData(t, rec)["url"].(string)
	if !strings.HasPrefix(url, "http://") || !strings.Contains(url, "/api/v2/share/") {
		t.Fatalf("url=%q", url)
	}
}

// TestShareCreateResponsePinsAgentContractKeys 对齐
// test_share_create_response_pins_agent_contract_keys（additive-only）。
func TestShareCreateResponsePinsAgentContractKeys(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	data := mustData(t, env.do(http.MethodPost, "/api/v2/joblens/share",
		map[string]any{"cluster_name": "cluster-a", "job_id": "42.0"}, nil))
	for _, key := range []string{"token", "url", "stream_url", "availability_url", "protocol_version", "expires_at"} {
		if _, ok := data[key]; !ok {
			t.Fatalf("缺少契约键 %s: %v", key, data)
		}
	}
	if numberValue(data["protocol_version"]) != 2 {
		t.Fatalf("protocol_version=%v", data["protocol_version"])
	}
	if data["stream_url"] != data["url"].(string)+"/stream" {
		t.Fatalf("stream_url=%v url=%v", data["stream_url"], data["url"])
	}
	if data["availability_url"] != data["url"].(string)+"/availability" {
		t.Fatalf("availability_url=%v", data["availability_url"])
	}
	for _, key := range []string{"token", "url", "stream_url", "availability_url", "expires_at"} {
		text, ok := data[key].(string)
		if !ok || text == "" {
			t.Fatalf("%s=%v 非非空字符串", key, data[key])
		}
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
