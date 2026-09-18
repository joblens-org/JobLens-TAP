package share

import (
	_ "embed" // 嵌入指南模板
	"strings"
)

// guideTemplate 是 Agent 使用指南的纯文本模板：由 legacy/backend/share/guide.py
// 的 build_agent_guide("{{BASE}}", "{{TOKEN}}") 生成后原样内嵌，保证与 Python 基线
// 逐字节一致（正文含大量中文说明与 URL 结构，手抄易漂移）。
//
//go:embed guide_template.txt
var guideTemplate string

// 指南模板中的占位符：仅 base URL 与 token 随调用变化，其余（字段释义、版本号、
// 采集语义）都是静态内容，已固化在模板里。
const (
	guideBasePlaceholder  = "{{BASE}}"
	guideTokenPlaceholder = "{{TOKEN}}"
)

// BuildAgentGuide 构建面向 AI Agent 的 JobLens 数据访问指南（纯文本 / Markdown）。
//
// 对齐 legacy share.guide.build_agent_guide：
//   - base_url 先去掉尾部 "/"（Python 的 rstrip("/")）；
//   - 指南正文**有意**内嵌 Agent Token（调用方本就持有该 token），端点须设置
//     Cache-Control: no-store 避免中间层缓存敏感文档。
func BuildAgentGuide(baseURL, token string) string {
	base := strings.TrimRight(baseURL, "/")
	text := strings.ReplaceAll(guideTemplate, guideBasePlaceholder, base)
	return strings.ReplaceAll(text, guideTokenPlaceholder, token)
}
