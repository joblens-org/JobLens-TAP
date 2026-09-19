// guide_test.go 移植 legacy/backend/tests/test_share_api.py 的 guide 契约断言。
package share

import (
	"strings"
	"testing"
)

// TestBuildAgentGuidePinsStreamLaneContract 对齐
// test_agent_guide_pins_stream_lane_contract_wording（公网收敛后 URL 全部为
// 访问令牌面 /api/v2/agent/{token}/... 形态）。
func TestBuildAgentGuidePinsStreamLaneContract(t *testing.T) {
	text := BuildAgentGuide("https://public.example", "agent-token")
	for _, want := range []string{
		"done.complete",
		"truncated",
		"meta/records/done/error",
		"/stream",
		"/api/v2/agent/agent-token/jobs/",
		"/api/v2/agent/agent-token/data-intro",
		"/api/v2/agent/agent-token/data-intro/version",
		"/api/v2/agent/agent-token/skill",
		"agent-token",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("guide 缺少 %q", want)
		}
	}
	for _, gone := range []string{"/api/v2/share/", "/api/v2/docs/data-intro", "/api/v2/joblens/ready", "/api/v2/joblens/es_health"} {
		if strings.Contains(text, gone) {
			t.Fatalf("guide 引用了已删除端点 %q", gone)
		}
	}
}

// TestBuildAgentGuideTrimsBaseTrailingSlash：base_url 末尾斜杠被去掉（对齐 rstrip("/")）。
func TestBuildAgentGuideTrimsBaseTrailingSlash(t *testing.T) {
	text := BuildAgentGuide("https://public.example/", "tk")
	if !strings.Contains(text, "Base URL: https://public.example\n") {
		t.Fatalf("base 未去尾斜杠: %q", text[:200])
	}
	if strings.Contains(text, "https://public.example//api") {
		t.Fatal("出现双斜杠 URL")
	}
}
