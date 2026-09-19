// Package skill 管理 OpenCode skill 文档的嵌入和渲染
package skill

import (
	_ "embed"
	"strings"
)

//go:embed api_skill.md
var apiSkillTemplate string

// RenderAPISkill 渲染 joblens-tap-api skill 文档，将 [BASE_URL] 替换为实际 API 地址
func RenderAPISkill(baseURL string) string {
	return strings.ReplaceAll(apiSkillTemplate, "[BASE_URL]", baseURL)
}

// RenderAgentSkill 渲染访问令牌面 skill 文档：替换 [BASE_URL] 与 [TOKEN] 占位符
// （公网收敛后 skill 文档经 /api/v2/agent/:token/skill 提供，须带令牌访问）。
func RenderAgentSkill(baseURL, token string) string {
	text := strings.ReplaceAll(apiSkillTemplate, "[BASE_URL]", strings.TrimRight(baseURL, "/"))
	return strings.ReplaceAll(text, "[TOKEN]", token)
}
