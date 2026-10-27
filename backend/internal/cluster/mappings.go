// mappings.go 本地集群映射配置（CLUSTER_MAPPINGS / CLUSTER_MAPPINGS_FILE），
// 结构与加载语义对齐 legacy resolver.py + config.get_cluster_mappings。
package cluster

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/joblens/tap/internal/model"
)

// MappingEntry 单个集群的本地补充配置（顶层 map 的值），四个键对齐 legacy extra_cfg
type MappingEntry struct {
	Pool           string            `yaml:"pool"`             // condor 收集池
	FallbackSchedd string            `yaml:"fallback_schedd"`  // 组不匹配时的默认 schedd
	GroupScheddMap map[string]string `yaml:"group_schedd_map"` // 用户组 → schedd
	SlurmConf      string            `yaml:"slurm_conf"`       // slurm 集群配置文件路径（可相对）
}

// Mappings 已解析的集群映射（cluster_name → MappingEntry）
type Mappings struct {
	entries map[string]MappingEntry
}

// LoadMappings 从 YAML 文件加载（对应 CLUSTER_MAPPINGS_FILE）
func LoadMappings(path string) (*Mappings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 CLUSTER_MAPPINGS_FILE 失败: %w", err)
	}
	return LoadMappingsFromBytes(data)
}

// LoadMappingsFromBytes 从内联 YAML/JSON 加载（对应 CLUSTER_MAPPINGS；
// YAML 解析器是 JSON 超集，两种内联格式均可解析）。顶层必须是 mapping；
// 空文档 / null 归一为空 mappings（对齐 legacy `yaml.safe_load(...) or {}`）。
func LoadMappingsFromBytes(data []byte) (*Mappings, error) {
	// 先探测顶层类型，区分"空/null"与"非 mapping"两种情形
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("解析 CLUSTER_MAPPINGS 失败: %w", err)
	}
	if raw == nil {
		return &Mappings{entries: make(map[string]MappingEntry)}, nil
	}
	if _, ok := raw.(map[string]any); !ok {
		return nil, fmt.Errorf("CLUSTER_MAPPINGS 必须是 mapping")
	}
	var parsed map[string]MappingEntry
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("解析 CLUSTER_MAPPINGS 失败: %w", err)
	}
	return &Mappings{entries: parsed}, nil
}

// Entry 按 cluster_name 查找映射条目
func (m *Mappings) Entry(clusterName string) (MappingEntry, bool) {
	entry, ok := m.entries[clusterName]
	return entry, ok
}

// Validate 启动期校验，对齐 legacy validate_cluster_mappings：正向遍历 enabled 集群——
// mappings 整体为空报错；集群必须有条目；condor 需 pool 且（group_schedd_map 或 fallback_schedd）；
// slurm 需 slurm_conf；未知 type 报错；disabled 跳过；错误聚合后一次返回。
func (m *Mappings) Validate(clusters []*model.ClusterMeta) error {
	var errs []string

	if len(m.entries) == 0 {
		errs = append(errs, "CLUSTER_MAPPINGS 为空，请配置 CLUSTER_MAPPINGS_FILE 或 CLUSTER_MAPPINGS")
	}

	for _, meta := range clusters {
		if !meta.Enabled {
			continue
		}
		entry, ok := m.entries[meta.Name]
		if !ok {
			errs = append(errs, fmt.Sprintf("集群 '%s' 在 CLUSTER_MAPPINGS 中无对应条目", meta.Name))
			continue
		}
		switch meta.Type {
		case "condor":
			if strings.TrimSpace(entry.Pool) == "" {
				errs = append(errs, fmt.Sprintf("condor 集群 '%s' 缺少 'pool' 配置", meta.Name))
			}
			if len(entry.GroupScheddMap) == 0 && strings.TrimSpace(entry.FallbackSchedd) == "" {
				errs = append(errs, fmt.Sprintf("condor 集群 '%s' 缺少 'group_schedd_map' 或 'fallback_schedd' 配置", meta.Name))
			}
		case "slurm":
			if strings.TrimSpace(entry.SlurmConf) == "" {
				errs = append(errs, fmt.Sprintf("slurm 集群 '%s' 缺少 'slurm_conf' 配置", meta.Name))
			}
		default:
			errs = append(errs, fmt.Sprintf("集群 '%s' 的 cluster_type '%s' 无效，期望 condor 或 slurm", meta.Name, meta.Type))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("集群映射配置校验失败: %s", strings.Join(errs, "; "))
	}
	return nil
}

// ResolveSlurmConf 返回 slurm_conf 的绝对路径：相对路径基于 packageDir 解析，
// packageDir 为空时回退当前工作目录（对齐 legacy get_package_dir / get_cluster_config）
func ResolveSlurmConf(entry MappingEntry, packageDir string) string {
	if entry.SlurmConf == "" || filepath.IsAbs(entry.SlurmConf) {
		return entry.SlurmConf
	}
	if packageDir == "" {
		if wd, err := os.Getwd(); err == nil {
			packageDir = wd
		}
	}
	return filepath.Join(packageDir, entry.SlurmConf)
}
