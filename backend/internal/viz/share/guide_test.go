// guide_test.go 移植 legacy/backend/tests/test_share_api.py 的 guide 契约断言。
package share

import (
	"strings"
	"testing"
)

// TestBuildAgentGuidePinsStreamLaneContract 对齐
// test_agent_guide_pins_stream_lane_contract_wording。
func TestBuildAgentGuidePinsStreamLaneContract(t *testing.T) {
	text := BuildAgentGuide("https://public.example", "agent-token")
	for _, want := range []string{
		"protocol_version=2",
		"done.complete",
		"truncated",
		"meta/records/done/error",
		"容忍",
		"/stream",
		"/api/v2/docs/data-intro",
		"/api/v2/docs/data-intro/version",
		"agent-token",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("guide 缺少 %q", want)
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
