package share

import (
	_ "embed" // 嵌入指南模板
	"sort"
	"strings"
)

// guideTemplate 是 Agent 使用指南的纯文本模板。字段别名、文档版本与采集语义
// 由 data_intro.json 动态注入，避免 guide 与 data-intro 口径漂移。
//
//go:embed guide_template.txt
var guideTemplate string

const (
	guideBasePlaceholder         = "{{BASE}}"
	guideTokenPlaceholder        = "{{TOKEN}}"
	guideIntroVersionPlaceholder = "{{INTRO_VERSION}}"
	guideFieldAliasesPlaceholder = "{{FIELD_ALIASES}}"
	guideCollectionPlaceholder   = "{{COLLECTION_ZH}}"
	guideFetchPlaceholder        = "{{FETCH_SCRIPT}}"
)

type guideTemplateData struct {
	BaseURL      string
	Token        string
	IntroVersion string
	FieldAliases string
	Collection   string
	FetchScript  string
}

// BuildAgentGuide 构建面向 AI Agent 的 JobLens 数据访问指南（纯文本 / Markdown）。
//
// 对齐 legacy share.guide.build_agent_guide：
//   - base_url 先去掉尾部 "/"（Python 的 rstrip("/")）；
//   - 指南正文**有意**内嵌 Agent Token（调用方本就持有该 token），端点须设置
//     Cache-Control: no-store 避免中间层缓存敏感文档。
func BuildAgentGuide(baseURL, token string) string {
	return renderAgentGuide(guideTemplate, buildGuideTemplateData(baseURL, token))
}

func buildGuideTemplateData(baseURL, token string) guideTemplateData {
	return guideTemplateData{
		BaseURL:      strings.TrimRight(baseURL, "/"),
		Token:        token,
		IntroVersion: DataIntroVersion,
		FieldAliases: renderGuideFieldAliases(dataIntroSource.ZH.Fields),
		Collection:   renderGuideCollection(dataIntroSource.ZH.Collection),
		FetchScript:  AgentFetchScript(),
	}
}

func renderAgentGuide(template string, data guideTemplateData) string {
	replacer := strings.NewReplacer(
		guideBasePlaceholder, data.BaseURL,
		guideTokenPlaceholder, data.Token,
		guideIntroVersionPlaceholder, data.IntroVersion,
		guideFieldAliasesPlaceholder, data.FieldAliases,
		guideCollectionPlaceholder, data.Collection,
		guideFetchPlaceholder, data.FetchScript,
	)
	return replacer.Replace(template)
}

func renderGuideFieldAliases(fields map[string]string) string {
	aliases := make([]string, 0, len(fields))
	for alias := range fields {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	lines := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		lines = append(lines, "  - "+alias+" -> "+fields[alias])
	}
	return strings.Join(lines, "\n")
}

func renderGuideCollection(collection string) string {
	lines := strings.Split(collection, "\n")
	for index, line := range lines {
		if strings.HasPrefix(line, "##") {
			lines[index] = "#" + line
		}
	}
	return strings.Join(lines, "\n")
}
