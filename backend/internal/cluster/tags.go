// tags.go 按用户组解析集群实际使用的 tag 列表，对齐 legacy resolver.py resolve_tags。
package cluster

import (
	"sort"

	"github.com/joblens/tap/internal/model"
)

// ResolveTags 根据集群元数据、映射条目与用户组解析实际使用的 tag 列表：
//   - slurm：meta.Tags 原样拷贝返回
//   - condor：用户组命中 group_schedd_map → schedd 去重后按字典序排序（Python 用 set
//     顺序不稳定，此处排序保证确定性）；无用户组 / 无 group_schedd_map / 组全不匹配
//     → fallback_schedd；fallback 也未配置 → meta.Tags 原样拷贝返回
func ResolveTags(meta *model.ClusterMeta, entry MappingEntry, userGroups []string) []string {
	if meta.Type == "slurm" {
		return append([]string(nil), meta.Tags...)
	}

	// condor：无用户组或无组映射时，优先 fallback_schedd
	if len(userGroups) == 0 || len(entry.GroupScheddMap) == 0 {
		if entry.FallbackSchedd != "" {
			return []string{entry.FallbackSchedd}
		}
		return append([]string(nil), meta.Tags...)
	}

	matched := make(map[string]struct{})
	for _, group := range userGroups {
		if schedd, ok := entry.GroupScheddMap[group]; ok && schedd != "" {
			matched[schedd] = struct{}{}
		}
	}
	if len(matched) > 0 {
		tags := make([]string, 0, len(matched))
		for schedd := range matched {
			tags = append(tags, schedd)
		}
		sort.Strings(tags)
		return tags
	}

	// 用户组全不匹配，回退 fallback_schedd 或全部 tags
	if entry.FallbackSchedd != "" {
		return []string{entry.FallbackSchedd}
	}
	return append([]string(nil), meta.Tags...)
}
