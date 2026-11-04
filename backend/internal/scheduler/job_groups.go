// job_groups.go 调度器差异组字段的归一元数据（Condor HepJob_RealGroup/AcctGroup、
// Slurm account/group_name/group_id）。
//
// 权威：docs/superpowers/specs/2026-11-04-scheduler-group-dimensions-design.md。
//   - 源字段原值保留：仅判断空白时可用 TrimSpace，不改写非空值、不截取 AcctGroup
//     层级、不采集 AccountingGroup；
//   - Slurm 普通路径的旧 account→HepJob_RealGroup 兼容映射保持不变，本类型只做
//     新增 scheduler_groups 的载体，不参与可见性、tag 路由、作业身份或筛选；
//   - GID 为可选非负整数：0 有效（指针非 nil）；缺失 / null / 负数 / 小数 / bool /
//     非法字符串一律缺失（nil），不折叠为 0；整数字符串接受（与 safeInt 容忍
//     字符串形态的既有语义一致）；
//   - 不查本机组文件补 GID/组名。
package scheduler

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// JobGroupMetadata 单个作业的调度器组字段原值快照。JSON 对象名固定为
// scheduler_groups（Raw 行 / admin 响应 / running_jobs_live 行共用同一 typed 值；
// 空 omitempty 保证缺失源不出现在 wire）。
type JobGroupMetadata struct {
	Scheduler       string `json:"scheduler"`
	CondorRealGroup string `json:"condor_real_group,omitempty"`
	CondorAcctGroup string `json:"condor_acct_group,omitempty"`
	SlurmAccount    string `json:"slurm_account,omitempty"`
	SlurmGroupName  string `json:"slurm_group_name,omitempty"`
	SlurmGroupID    *int64 `json:"slurm_group_id,omitempty"`
}

// nonBlankString 取字符串字段：非字符串 / 空白（TrimSpace 后为空）返回空串；
// 非空值原样返回（不 TrimSpace 改写）。
func nonBlankString(value any) string {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}

// CondorJobGroups 从 classad（restd 小写键 / CLI 小写化后同构）读取两源组字段。
func CondorJobGroups(classad map[string]any) JobGroupMetadata {
	return JobGroupMetadata{
		Scheduler:       "condor",
		CondorRealGroup: nonBlankString(classad["hepjob_realgroup"]),
		CondorAcctGroup: nonBlankString(classad["acctgroup"]),
	}
}

// SlurmJobGroups 从 Slurm 作业对象读取三源组字段（字段名对齐 slurmrestd 作业对象：
// account / group_name / group_id）。
func SlurmJobGroups(raw map[string]any) JobGroupMetadata {
	return JobGroupMetadata{
		Scheduler:      "slurm",
		SlurmAccount:   nonBlankString(raw["account"]),
		SlurmGroupName: nonBlankString(raw["group_name"]),
		SlurmGroupID:   slurmGroupIDValue(raw["group_id"]),
	}
}

// slurmGroupIDValue 解析可选非负整数 GID：0 有效；缺失 / null / 负数 / 小数 /
// bool / 非法字符串 / 超出 int64 一律 nil，不折叠为 0。
func slurmGroupIDValue(value any) *int64 {
	switch v := value.(type) {
	case nil:
		return nil
	case bool:
		return nil
	case int:
		if v < 0 {
			return nil
		}
		id := int64(v)
		return &id
	case int64:
		if v < 0 {
			return nil
		}
		id := v
		return &id
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v != math.Trunc(v) || v >= maxInt64AsFloat {
			return nil
		}
		id := int64(v)
		return &id
	case json.Number:
		parsed, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil || parsed < 0 {
			return nil
		}
		return &parsed
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || parsed < 0 {
			return nil
		}
		return &parsed
	default:
		return nil
	}
}

// maxInt64AsFloat 是 int64 上界的 float64 形态，用于排除溢出的小数输入。
const maxInt64AsFloat = float64(1 << 63)

// GroupMetadataFromRow 从作业行读取 scheduler_groups：支持进程内 typed 值
// （JobGroupMetadata / *JobGroupMetadata）与 JSON roundtrip 后的 map 形态。
// 行缺失 / scheduler 未知 / 只有旧 HepJob_RealGroup 时返回零值——不从旧兼容字段
// 猜调度器。
func GroupMetadataFromRow(row map[string]any) JobGroupMetadata {
	if row == nil {
		return JobGroupMetadata{}
	}
	switch value := row["scheduler_groups"].(type) {
	case JobGroupMetadata:
		return value
	case *JobGroupMetadata:
		if value == nil {
			return JobGroupMetadata{}
		}
		return *value
	case map[string]any:
		return jobGroupMetadataFromMap(value)
	default:
		return JobGroupMetadata{}
	}
}

// jobGroupMetadataFromMap 从 JSON roundtrip 形态还原 metadata；scheduler 键缺失
// 或未知时返回零值（不猜调度器），字段值规则与 mapper 一致（GID/空白判定复用）。
func jobGroupMetadataFromMap(m map[string]any) JobGroupMetadata {
	switch nonBlankString(m["scheduler"]) {
	case "condor":
		return JobGroupMetadata{
			Scheduler:       "condor",
			CondorRealGroup: nonBlankString(m["condor_real_group"]),
			CondorAcctGroup: nonBlankString(m["condor_acct_group"]),
		}
	case "slurm":
		return JobGroupMetadata{
			Scheduler:      "slurm",
			SlurmAccount:   nonBlankString(m["slurm_account"]),
			SlurmGroupName: nonBlankString(m["slurm_group_name"]),
			SlurmGroupID:   slurmGroupIDValue(m["slurm_group_id"]),
		}
	default:
		return JobGroupMetadata{}
	}
}
