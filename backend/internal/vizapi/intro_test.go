// intro_test.go 移植 legacy/backend/tests/test_intro_endpoint.py 的 HTTP 断言。
package vizapi

import (
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/viz/share"
)

// TestDataIntroEndpoint 对齐 test_data_intro_endpoint_returns_public_static_contract
// （公网收敛后迁入访问令牌面，静态契约内容不变，缓存改为私有）。
func TestDataIntroEndpoint(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := env.createAgentToken([]string{"grp"}, 168)
	rec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/data-intro", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("cache-control=%q", rec.Header().Get("Cache-Control"))
	}
	body := decodeJSONBody(t, rec)
	if len(body) != 3 {
		t.Fatalf("顶层键=%v", body)
	}
	for _, locale := range []string{"zh", "en"} {
		section, ok := body[locale].(map[string]any)
		if !ok {
			t.Fatalf("%s 非对象", locale)
		}
		for _, key := range []string{"intro", "fields", "collection", "api_usage", "polling"} {
			if _, ok := section[key]; !ok {
				t.Fatalf("%s 缺少 %s", locale, key)
			}
		}
		fields, _ := section["fields"].(map[string]any)
		if len(fields) != 4 || fields["cpu"] != "data.summary.cpuPercent" {
			t.Fatalf("%s fields=%v", locale, fields)
		}
	}
	if endpoints, _ := body["endpoints"].([]any); len(endpoints) != 10 {
		t.Fatalf("endpoints=%v", body["endpoints"])
	}
}

// TestDataIntroETagRevalidation 对齐 test_data_intro_supports_etag_revalidation。
func TestDataIntroETagRevalidation(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := env.createAgentToken([]string{"grp"}, 168)
	path := "/api/v2/agent/" + token + "/data-intro"
	first := env.do(http.MethodGet, path, nil, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("status=%d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag != `"`+share.DataIntroVersion+`"` {
		t.Fatalf("etag=%q", etag)
	}
	revalidated := env.do(http.MethodGet, path, nil, map[string]string{"If-None-Match": etag})
	if revalidated.Code != http.StatusNotModified {
		t.Fatalf("304 status=%d", revalidated.Code)
	}
	mismatched := env.do(http.MethodGet, path, nil, map[string]string{"If-None-Match": `"stale"`})
	if mismatched.Code != http.StatusOK {
		t.Fatalf("mismatch status=%d", mismatched.Code)
	}
}

// TestVersionEndpoint 对齐 test_version_endpoint_returns_content_hash_probe。
func TestVersionEndpoint(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := env.createAgentToken([]string{"grp"}, 168)
	path := "/api/v2/agent/" + token + "/data-intro/version"
	rec := env.do(http.MethodGet, path, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	body := decodeJSONBody(t, rec)
	if body["document"] != "data-intro" || body["version"] != share.DataIntroVersion {
		t.Fatalf("body=%v", body)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("cache-control=%q", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("ETag") != `"`+share.DataIntroVersion+`"` {
		t.Fatalf("etag=%q", rec.Header().Get("ETag"))
	}
	revalidated := env.do(http.MethodGet, path, nil,
		map[string]string{"If-None-Match": rec.Header().Get("ETag")})
	if revalidated.Code != http.StatusNotModified {
		t.Fatalf("304 status=%d", revalidated.Code)
	}
}
