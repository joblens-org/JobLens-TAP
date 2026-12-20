// guide_test.go 移植 legacy/backend/tests/test_share_api.py 的 guide 契约断言。
package share

import (
	"strings"
	"testing"

	"github.com/joblens/tap/internal/version"
)

func TestRenderAgentGuide_replaces_all_structural_placeholders(t *testing.T) {
	// Given
	template := strings.Join([]string{
		guideBasePlaceholder,
		guideTokenPlaceholder,
		guideBaselinePlaceholder,
		guideIntroVersionPlaceholder,
		guideFieldAliasesPlaceholder,
		guideCollectionPlaceholder,
		guideFetchPlaceholder,
	}, "\n")
	data := guideTemplateData{
		BaseURL:      "https://public.example",
		Token:        "agent-token",
		Baseline:     "baseline-1",
		IntroVersion: "version-1",
		FieldAliases: "alias-block",
		Collection:   "collection-block",
		FetchScript:  "fetch-block",
	}

	// When
	got := renderAgentGuide(template, data)

	// Then
	want := strings.Join([]string{
		"https://public.example",
		"agent-token",
		"baseline-1",
		"version-1",
		"alias-block",
		"collection-block",
		"fetch-block",
	}, "\n")
	if got != want {
		t.Fatalf("rendered guide=%q want=%q", got, want)
	}
}

func TestRenderGuideFieldAliases_sorts_aliases(t *testing.T) {
	// Given
	fields := map[string]string{
		"mem": "data.summary.mem_rss_kb",
		"cpu": "data.summary.cpuPercent",
	}

	// When
	got := renderGuideFieldAliases(fields)

	// Then
	want := "  - cpu -> data.summary.cpuPercent\n  - mem -> data.summary.mem_rss_kb"
	if got != want {
		t.Fatalf("aliases=%q want=%q", got, want)
	}
}

func TestRenderGuideCollection_demotes_embedded_headings(t *testing.T) {
	// Given
	collection := "## 全局规则\n### id: cpu\n- selector: collector=cpumem"

	// When
	got := renderGuideCollection(collection)

	// Then
	want := "### 全局规则\n#### id: cpu\n- selector: collector=cpumem"
	if got != want {
		t.Fatalf("collection=%q want=%q", got, want)
	}
}

// TestBuildGuideTemplateData_uses_injected_sources：别名来自注入的注册表映射，
// 发布基线来自 internal/version，采集口径来自 data-intro 中文文档（均为单一来源）。
func TestBuildGuideTemplateData_uses_injected_sources(t *testing.T) {
	// Given
	baseURL := "https://public.example/"
	token := "agent-token"
	aliases := map[string]string{"cpu": "data.summary.cpuPercent", "mem": "data.summary.mem_rss_kb"}

	// When
	got := buildGuideTemplateData(baseURL, token, aliases)

	// Then
	if got.BaseURL != "https://public.example" {
		t.Fatalf("base=%q", got.BaseURL)
	}
	if got.Token != token {
		t.Fatalf("token=%q", got.Token)
	}
	if got.Baseline != version.Baseline {
		t.Fatalf("baseline=%q want=%q", got.Baseline, version.Baseline)
	}
	if got.IntroVersion != DataIntroVersion {
		t.Fatalf("version=%q want=%q", got.IntroVersion, DataIntroVersion)
	}
	if got.FieldAliases != renderGuideFieldAliases(aliases) {
		t.Fatalf("aliases=%q", got.FieldAliases)
	}
	if got.Collection != renderGuideCollection(dataIntroSource.ZH.Collection) {
		t.Fatal("collection 未使用 data-intro 中文口径")
	}
}

func TestRenderAgentGuide_real_template_consumes_all_dynamic_values(t *testing.T) {
	// Given
	data := guideTemplateData{
		BaseURL:      "BASE_SENTINEL",
		Token:        "TOKEN_SENTINEL",
		Baseline:     "BASELINE_SENTINEL",
		IntroVersion: "VERSION_SENTINEL",
		FieldAliases: "ALIASES_SENTINEL",
		Collection:   "COLLECTION_SENTINEL",
		FetchScript:  "FETCH_SENTINEL",
	}

	// When
	got := renderAgentGuide(guideTemplate, data)

	// Then
	for _, value := range []string{data.BaseURL, data.Token, data.Baseline, data.IntroVersion, data.FieldAliases, data.Collection, data.FetchScript} {
		if strings.Count(got, value) == 0 {
			t.Errorf("真实模板未消费动态值 %q", value)
		}
	}
	for _, placeholder := range []string{
		guideBasePlaceholder,
		guideTokenPlaceholder,
		guideBaselinePlaceholder,
		guideIntroVersionPlaceholder,
		guideFieldAliasesPlaceholder,
		guideCollectionPlaceholder,
		guideFetchPlaceholder,
	} {
		if strings.Contains(got, placeholder) {
			t.Errorf("真实模板残留占位符 %q", placeholder)
		}
	}
}

func TestBuildAgentGuide_embeds_fetch_script(t *testing.T) {
	// Given
	baseURL := "https://public.example"
	token := "agent-token"

	// When
	text := BuildAgentGuide(baseURL, token, nil)

	// Then
	if !strings.Contains(text, "joblens_fetch.py") {
		t.Fatal("guide 未说明拉取脚本文件名")
	}
	if !strings.Contains(text, "joblens-fetch.py") {
		t.Fatal("guide 未给出脚本分发标记")
	}
	if !strings.Contains(text, "def fetch") && !strings.Contains(text, "class Fetcher") {
		t.Fatal("guide 未内嵌拉取脚本实现")
	}
	if strings.Contains(text, "{{") {
		t.Fatalf("guide 残留未渲染占位符: %q", text[strings.Index(text, "{{"):][:20])
	}
	if strings.Contains(text, "develop@") {
		t.Fatal("guide 仍引用开发分支基线")
	}
}

// TestBuildAgentGuidePinsStreamLaneContract 对齐
// test_agent_guide_pins_stream_lane_contract_wording（公网收敛后 URL 全部为
// 访问令牌面 /api/v2/agent/{token}/... 形态）。
func TestBuildAgentGuidePinsStreamLaneContract(t *testing.T) {
	text := BuildAgentGuide("https://public.example", "agent-token", nil)
	for _, want := range []string{
		"done.complete",
		"truncated",
		"meta/records/done",
		"不产生 error 帧",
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
	text := BuildAgentGuide("https://public.example/", "tk", nil)
	if !strings.Contains(text, "Base URL: https://public.example\n") {
		t.Fatalf("base 未去尾斜杠: %q", text[:200])
	}
	if strings.Contains(text, "https://public.example//api") {
		t.Fatal("出现双斜杠 URL")
	}
}

// TestBuildAgentGuidePinsCoverageAndRawGuidance：批次 A 修复与 coverage/raw 指引，
// 防止后续回退（availability 窗口口径、invalid window 不可重试、stop_reason、
// 原始字段目录、只读不得 collect）。
func TestBuildAgentGuidePinsCoverageAndRawGuidance(t *testing.T) {
	text := BuildAgentGuide("https://public.example", "agent-token", nil)
	for _, want := range []string{
		"/coverage",
		"authorized_window",
		"授权时间窗",
		"does not overlap the authorized job window",
		"不可重试",
		"upstream_partial",
		"record_limit",
		"exhausted",
		"闭区间",
		"不产生 error 帧",
		"If-None-Match",
		"max_records",
		"X-Request-Id",
		"不得",
		"原始记录",
		"data.process_data[].pid",
		"data.job_total.read_mean",
		"data.job_latency.read_hist",
		"gpu_index",
		"op_id",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("guide 缺少 %q", want)
		}
	}
}
