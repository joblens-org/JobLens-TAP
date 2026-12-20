package share

import _ "embed"

// 文件为只读的、无需另行安装依赖的 Agent 观测资源。
//
//go:embed references/observe-long-job.md
var observeLongJobReference []byte

//go:embed scripts/joblens_watch.sh
var agentWatchScript []byte

//go:embed scripts/joblens_analyze.py
var agentAnalyzeScript []byte

// AgentResource 仅分发固定的受令牌保护资源，不接收任意磁盘路径。
func AgentResource(name string) ([]byte, string, bool) {
	switch name {
	case "references/observe-long-job.md":
		return observeLongJobReference, "text/markdown; charset=utf-8", true
	case "scripts/joblens_watch.sh":
		return agentWatchScript, "text/x-shellscript; charset=utf-8", true
	case "scripts/joblens_analyze.py":
		return agentAnalyzeScript, "text/x-python; charset=utf-8", true
	default:
		return nil, "", false
	}
}
