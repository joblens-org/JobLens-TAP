// window_error_test.go 回归：compat JSON 与 stream 的授权窗口错误统一映射为 422
// （原为 502 上游故障，会诱导 Agent 无限重试）。
package vizapi

import (
	"net/http"
	"strings"
	"testing"
)

const outsideWindowQuery = "?from=2999-01-01T00:00:00Z&to=2999-01-02T00:00:00Z"

// TestRelayWindowOutsideAuthorization422：compat JSON 读取窗口与授权区间无交集 → 422。
func TestRelayWindowOutsideAuthorization422(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+outsideWindowQuery, nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
	if detail, _ := decodeJSONBody(t, rec)["detail"].(string); !strings.Contains(detail, "does not overlap") {
		t.Fatalf("detail=%v", detail)
	}
}

// TestStreamWindowOutsideAuthorization422：stream 读取窗口与授权区间无交集 → 422。
func TestStreamWindowOutsideAuthorization422(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	token := env.createAgentToken([]string{"grp"}, 168)

	rec := env.do(http.MethodGet, jobPath(token, "c", "j")+"/stream"+outsideWindowQuery, nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
	if detail, _ := decodeJSONBody(t, rec)["detail"].(string); !strings.Contains(detail, "does not overlap") {
		t.Fatalf("detail=%v", detail)
	}
}
