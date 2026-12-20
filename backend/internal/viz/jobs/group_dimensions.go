// group_dimensions.go cluster_overview 的调度器组维度聚合（Spec
// 2026-11-04-scheduler-group-dimensions-design.md「总览响应」节）。
//
// 位置依据：紧邻 BuildOverview 的纯函数（AllJobs 之上的同包聚合，不新建查询链），
// 复用 jobString / overviewTop 既有原语，避免 vizapi 侧复制 Python str 语义。
//
// 契约要点：
//   - 维度 id 固定五值：condor_real_group / condor_acct_group / slurm_account /
//     slurm_unix_group / slurm_unix_gid；
//   - 维度聚合仅统计 RUNNING 行；total 为已取得范围内 RUNNING 行数；
//     covered_count 为全桶非空行数（不是 Top20 之和）；missing_count=total-
//     covered_count；other_count=covered_count-sum(items)；即
//     sum(items)+other_count+missing_count=total；
//   - items：count 降序 / name 升序、Top20（OverviewTopLimit）；
//   - Condor 默认维度看整张授权快照（含非 RUNNING）：任一行 RealGroup 非空取
//     condor_real_group，否则任一行 AcctGroup 非空取 condor_acct_group，否则
//     condor_real_group；不是逐行 fallback，图表与表格使用同一选择；
//   - Slurm 恒默认 slurm_unix_group（名称缺失不改用 account/GID）；
//   - 缺字段行 honest 计入 missing_count，不跨字段补值；GID 0 是有效桶 "0"；
//   - 旧 by_group 语义不变（BuildOverview 仍按历史 HepJob_RealGroup 直读）；
//   - partial 仍由既有来源完整性编排透出（Overview 方法），本文件不重复表达。
package jobs

import (
	"strconv"
	"strings"

	"github.com/joblens/tap/internal/scheduler"
)

// 组维度 id（Spec 固定值，前端 Task 2 以此消费）。
const (
	GroupDimensionCondorRealGroup = "condor_real_group"
	GroupDimensionCondorAcctGroup = "condor_acct_group"
	GroupDimensionSlurmAccount    = "slurm_account"
	GroupDimensionSlurmUnixGroup  = "slurm_unix_group"
	GroupDimensionSlurmUnixGID    = "slurm_unix_gid"
)

// GroupDistribution 是 cluster_overview group_dimensions 的单个维度分布。
// Items 保持非 nil（空结果序列化为 []，对齐 OverviewResult 空态约定）。
type GroupDistribution struct {
	ID           string      `json:"id"`
	Label        string      `json:"label"`
	Source       string      `json:"source"`
	Items        []NameCount `json:"items"`
	Total        int         `json:"total"`
	CoveredCount int         `json:"covered_count"`
	MissingCount int         `json:"missing_count"`
	OtherCount   int         `json:"other_count"`
}

// groupDimensionDef 单个维度的固定定义：id / 展示名 / 源字段名（source 标明
// 数据来源字段，前端选择器展示用）。
type groupDimensionDef struct {
	ID     string
	Label  string
	Source string
}

// groupDimensionsFor 返回调度器类型对应的全部维度定义（顺序固定：Condor
// RealGroup→AcctGroup，Slurm 名称→账户→GID）；未知类型返回 nil（生产
// ResolveCluster 已限定 condor/slurm，测试注入需自守）。
func groupDimensionsFor(clusterType string) []groupDimensionDef {
	switch clusterType {
	case "condor":
		return []groupDimensionDef{
			{ID: GroupDimensionCondorRealGroup, Label: "实验组", Source: "HepJob_RealGroup"},
			{ID: GroupDimensionCondorAcctGroup, Label: "计费组", Source: "AcctGroup"},
		}
	case "slurm":
		return []groupDimensionDef{
			{ID: GroupDimensionSlurmUnixGroup, Label: "Unix组", Source: "group_name"},
			{ID: GroupDimensionSlurmAccount, Label: "计费账户", Source: "account"},
			{ID: GroupDimensionSlurmUnixGID, Label: "Unix组ID", Source: "group_id"},
		}
	default:
		return nil
	}
}

// groupDimensionValue 读取单行 metadata 在指定维度的取值：ok=false 表示该行
// 此维度缺失（计入 missing_count，不跨字段补值）。GID 桶名为十进制字符串
// （GID 0 → "0"），排序契约与其他维度一致（count 降序 / name 升序）。
func groupDimensionValue(meta scheduler.JobGroupMetadata, id string) (string, bool) {
	switch id {
	case GroupDimensionCondorRealGroup:
		return meta.CondorRealGroup, strings.TrimSpace(meta.CondorRealGroup) != ""
	case GroupDimensionCondorAcctGroup:
		return meta.CondorAcctGroup, strings.TrimSpace(meta.CondorAcctGroup) != ""
	case GroupDimensionSlurmAccount:
		return meta.SlurmAccount, strings.TrimSpace(meta.SlurmAccount) != ""
	case GroupDimensionSlurmUnixGroup:
		return meta.SlurmGroupName, strings.TrimSpace(meta.SlurmGroupName) != ""
	case GroupDimensionSlurmUnixGID:
		if meta.SlurmGroupID == nil {
			return "", false
		}
		return strconv.FormatInt(*meta.SlurmGroupID, 10), true
	default:
		return "", false
	}
}

// BuildGroupDimensions 在授权快照之上聚合组维度：返回 (scheduler_type,
// default_group_dimension, 各维度分布)。默认维度看整张授权快照（含非 RUNNING）；
// 维度聚合仅统计 RUNNING 行。未知集群类型返回空维度切片（不产出伪维度）。
func BuildGroupDimensions(clusterType string, rows []map[string]any) (string, string, []GroupDistribution) {
	defs := groupDimensionsFor(clusterType)
	metas := make([]scheduler.JobGroupMetadata, len(rows))
	for i, row := range rows {
		metas[i] = scheduler.GroupMetadataFromRow(row)
	}
	if len(defs) == 0 {
		return clusterType, "", []GroupDistribution{}
	}
	dims := make([]GroupDistribution, 0, len(defs))
	for _, def := range defs {
		dims = append(dims, buildGroupDistribution(def, rows, metas))
	}
	return clusterType, defaultGroupDimension(clusterType, metas), dims
}

// buildGroupDistribution 聚合单个维度（RUNNING-only 计数等式见包注释）。
func buildGroupDistribution(def groupDimensionDef, rows []map[string]any, metas []scheduler.JobGroupMetadata) GroupDistribution {
	counts := map[string]int{}
	dist := GroupDistribution{ID: def.ID, Label: def.Label, Source: def.Source, Items: []NameCount{}}
	for i, row := range rows {
		if jobString(row, "jobStatus") != "RUNNING" {
			continue
		}
		dist.Total++
		if value, ok := groupDimensionValue(metas[i], def.ID); ok {
			counts[value]++
			dist.CoveredCount++
		}
	}
	dist.Items = overviewTop(counts, OverviewTopLimit)
	summed := 0
	for _, item := range dist.Items {
		summed += item.Count
	}
	dist.MissingCount = dist.Total - dist.CoveredCount
	dist.OtherCount = dist.CoveredCount - summed
	return dist
}

// defaultGroupDimension 按整张授权快照选择默认维度（Spec 语义，非逐行 fallback）。
func defaultGroupDimension(clusterType string, metas []scheduler.JobGroupMetadata) string {
	if clusterType == "slurm" {
		return GroupDimensionSlurmUnixGroup
	}
	for i := range metas {
		if strings.TrimSpace(metas[i].CondorRealGroup) != "" {
			return GroupDimensionCondorRealGroup
		}
	}
	for i := range metas {
		if strings.TrimSpace(metas[i].CondorAcctGroup) != "" {
			return GroupDimensionCondorAcctGroup
		}
	}
	return GroupDimensionCondorRealGroup
}
