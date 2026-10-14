// Package version 是 JobLens Agent 发布基线的唯一事实来源。
//
// 「发布基线」指对外承诺的 Agent 文档 / 自动拉取脚本兼容口径（形如
// ver-0.3.3@e4239564），与 cmd/* 中人工维护、可被 -ldflags 注入的构建版本号
// 是两回事。此值先前散落在 api_skill.md、guide_template.txt、data_intro.json
// 三处，容易漂移；统一引用本常量以保证单一来源。
package version

// Baseline 是 Agent 兼容发布基线（含发布号与构建短哈希）。
const Baseline = "ver-0.3.3@e4239564"
