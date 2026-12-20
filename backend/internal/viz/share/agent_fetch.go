package share

import _ "embed"

//go:embed joblens_fetch.py
var agentFetchScript string

func AgentFetchScript() string {
	return agentFetchScript
}
