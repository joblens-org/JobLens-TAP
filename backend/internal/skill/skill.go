// Package skill 管理 OpenCode skill 文档的嵌入和渲染
package skill

import (
	_ "embed"
	"strings"

	"github.com/joblens/tap/internal/version"
)

//go:embed api_skill.md
var apiSkillTemplate string

// RenderAPISkill 渲染 joblens-tap-api skill 文档，将 [BASE_URL] 替换为实际 API 地址，
// [BASELINE] 替换为统一维护的发布基线（见 internal/version）。
func RenderAPISkill(baseURL string) string {
	text := strings.ReplaceAll(apiSkillTemplate, "[BASE_URL]", baseURL)
	return strings.ReplaceAll(text, "[BASELINE]", version.Baseline)
}

// RenderAgentSkill 渲染访问令牌面 skill 文档：替换 [BASE_URL]、[TOKEN] 与 [BASELINE] 占位符
// （公网收敛后 skill 文档经 /api/v2/agent/:token/skill 提供，须带令牌访问）。
func RenderAgentSkill(baseURL, token string) string {
	text := strings.ReplaceAll(apiSkillTemplate, "[BASE_URL]", strings.TrimRight(baseURL, "/"))
	text = strings.ReplaceAll(text, "[TOKEN]", token)
	return strings.ReplaceAll(text, "[BASELINE]", version.Baseline)
}
