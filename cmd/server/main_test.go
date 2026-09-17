package main

import (
	"testing"

	"github.com/joblens/tap/internal/config"
)

// TestClusterMappingsConfigured 锁定"未配置跳过"的门条件：
// 未配置（含默认 "{}" / 纯空白）→ false，接线跳过；任一来源实际配置 → true
func TestClusterMappingsConfigured(t *testing.T) {
	cases := []struct {
		name string
		viz  config.VizConfig
		want bool
	}{
		{"both unset", config.VizConfig{}, false},
		{"default inline", config.VizConfig{ClusterMappings: "{}"}, false},
		{"whitespace inline", config.VizConfig{ClusterMappings: "  {}  "}, false},
		{"file set", config.VizConfig{ClusterMappingsFile: "/etc/cluster_mappings.yaml"}, true},
		{"inline set", config.VizConfig{ClusterMappings: `{"c": {"pool": "p"}}`}, true},
	}
	for _, tc := range cases {
		if got := clusterMappingsConfigured(tc.viz); got != tc.want {
			t.Errorf("%s: clusterMappingsConfigured = %v, want %v", tc.name, got, tc.want)
		}
	}
}
