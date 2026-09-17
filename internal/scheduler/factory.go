// factory.go Provider 工厂 — 唯一的数据源选择点（对齐 legacy factory.py:46-52）。
package scheduler

import (
	"fmt"

	"github.com/joblens/tap/internal/config"
)

// NewProvider 按集群类型与 backend 配置（restd|command）选择 Provider；
// 未知集群类型报错（对齐 factory.py ValueError "Unsupported cluster type"）。
func NewProvider(cfg *config.VizConfig, clusterType string) (Provider, error) {
	switch clusterType {
	case "condor":
		if cfg.CondorBackend == "restd" {
			return NewCondorRestdProvider(cfg.CondorRestdBaseURL, "", nil), nil
		}
		return NewCondorCLIProvider(), nil
	case "slurm":
		if cfg.SlurmBackend == "restd" {
			return NewSlurmRestdProvider(cfg.SlurmRestdBaseURL, cfg.SlurmAPIVersion, nil), nil
		}
		return NewSlurmCLIProvider(), nil
	}
	return nil, fmt.Errorf("unsupported cluster type %q", clusterType)
}
