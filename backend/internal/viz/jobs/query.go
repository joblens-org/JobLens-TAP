package jobs

// query.go JobList 服务端查询纯逻辑：筛选 + 排序 + 分页 + 统计 + 缓存 key。
//
// 移植权威：legacy/backend/services/job_query.py。condor_restd / slurmrestd 均不
// 支持服务端分页排序，故统一在此实现。输入输出均为调度器原始映射 dict
// （scheduler.Job.Raw，键名 jobId/jobStatus/jobSubmitTime/... 与 Python 一致）。

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 排序字段白名单（前端可选值须为其子集），对齐 VALID_SORT_FIELDS。
const (
	// DefaultSortBy 对齐 DEFAULT_SORT_BY。
	DefaultSortBy = "jobSubmitTime"
	// DefaultSortOrder 对齐 DEFAULT_SORT_ORDER。
	DefaultSortOrder = "desc"
)

// validSortFields 对齐 job_query.VALID_SORT_FIELDS。
var validSortFields = map[string]struct{}{
	"jobId":            {},
	"jobSubmitTime":    {},
	"jobStartTime":     {},
	"jobStatus":        {},
	"owner":            {},
	"HepJob_RealGroup": {},
	"HepJob_JobType":   {},
}

// Filters 是多维过滤条件。nil 或空串表示该维度不过滤（对齐 Python None/空串）。
type Filters struct {
	Status          *string
	ServiceNode     *string
	UserGroup       *string
	JobID           *string
	WorkNode        *string
	SubmitTimeStart *string
	SubmitTimeEnd   *string
	StartTimeStart  *string
	StartTimeEnd    *string
}

// Stats 对齐 compute_stats 的字典：字段顺序与 Python 插入序一致
// （total/running/idle/holding/completed/other），故用 struct 而非 map 保序。
type Stats struct {
	Total     int `json:"total"`
	Running   int `json:"running"`
	Idle      int `json:"idle"`
	Holding   int `json:"holding"`
	Completed int `json:"completed"`
	Other     int `json:"other"`
}

// PageQuery 是 FilterSortPage 的组合查询参数。
type PageQuery struct {
	Filters
	SortBy    string
	SortOrder string
	Page      int
	Limit     int
}

// ShortHostnameFromNodelist 对齐 _short_hostname_from_nodelist：
// 从 remotehost（如 'slot1@node01.example.com'）提取短主机名 'node01'。
func ShortHostnameFromNodelist(nodeList string) string {
	if nodeList == "" {
		return ""
	}
	part := nodeList
	if idx := strings.LastIndex(nodeList, "@"); idx >= 0 {
		part = nodeList[idx+1:]
	}
	if idx := strings.Index(part, "."); idx >= 0 {
		part = part[:idx]
	}
	return part
}

// FilterJobs 对齐 filter_jobs：None/空串维度不过滤。
//   - status/user_group 精确匹配；service_node 短主机名精确匹配
//   - job_id/work_node 子串模糊匹配（work_node 大小写不敏感）
//   - submit/start 时间区间含端点；有区间时字段为空的作业一律排除
func FilterJobs(jobs []map[string]any, f Filters) []map[string]any {
	result := jobs
	if active(f.Status) {
		want := *f.Status
		result = filter(result, func(j map[string]any) bool { return jobString(j, "jobStatus") == want })
	}
	if active(f.UserGroup) {
		want := *f.UserGroup
		result = filter(result, func(j map[string]any) bool { return jobString(j, "HepJob_RealGroup") == want })
	}
	if active(f.ServiceNode) {
		want := *f.ServiceNode
		result = filter(result, func(j map[string]any) bool {
			return ShortHostnameFromNodelist(jobString(j, "JobNodeList")) == want
		})
	}
	if active(f.JobID) {
		want := *f.JobID
		result = filter(result, func(j map[string]any) bool { return strings.Contains(jobString(j, "jobId"), want) })
	}
	if active(f.WorkNode) {
		needle := strings.ToLower(*f.WorkNode)
		result = filter(result, func(j map[string]any) bool {
			return strings.Contains(strings.ToLower(jobString(j, "JobNodeList")), needle)
		})
	}
	result = filterTimeRange(result, "jobSubmitTime", f.SubmitTimeStart, f.SubmitTimeEnd)
	result = filterTimeRange(result, "jobStartTime", f.StartTimeStart, f.StartTimeEnd)
	return result
}

// filterTimeRange 按实际时间点比较，兼容带偏移的 ISO 与旧的北京时间裸字符串。
// 空区间不过滤；启用筛选时排除空值或不可解析的时间。
func filterTimeRange(jobs []map[string]any, field string, start, end *string) []map[string]any {
	if !active(start) && !active(end) {
		return jobs
	}
	var lower, upper time.Time
	var err error
	if active(start) {
		lower, err = parseJobTime(*start)
		if err != nil {
			return []map[string]any{}
		}
	}
	if active(end) {
		upper, err = parseJobTime(*end)
		if err != nil {
			return []map[string]any{}
		}
	}
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		value, err := parseJobTime(jobString(j, field))
		if err != nil {
			continue
		}
		if active(start) && value.Before(lower) {
			continue
		}
		if active(end) && value.After(upper) {
			continue
		}
		out = append(out, j)
	}
	return out
}

// jobIDSortKey 对齐 _jobid_sort_key：jobId '4.0' → [4, 0] 数值元组，
// 避免字符串序错乱；缺失/非数字分量回退 0。
func jobIDSortKey(job map[string]any) [2]int64 {
	parts := strings.Split(jobString(job, "jobId"), ".")
	var key [2]int64
	if len(parts) > 0 {
		if v, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64); err == nil {
			key[0] = v
		}
	}
	if len(parts) > 1 {
		if v, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64); err == nil {
			key[1] = v
		}
	}
	return key
}

// SortJobs 对齐 sort_jobs：非法字段回退默认（jobSubmitTime desc）；稳定排序。
func SortJobs(jobs []map[string]any, sortBy, sortOrder string) []map[string]any {
	if _, ok := validSortFields[sortBy]; !ok {
		sortBy = DefaultSortBy
		sortOrder = DefaultSortOrder
	}
	reverse := sortOrder != "asc"

	if sortBy == "jobId" {
		return stableSort(jobs, reverse, func(a, b map[string]any) bool {
			ka, kb := jobIDSortKey(a), jobIDSortKey(b)
			if ka[0] != kb[0] {
				return ka[0] < kb[0]
			}
			return ka[1] < kb[1]
		})
	}
	return stableSort(jobs, reverse, func(a, b map[string]any) bool {
		return jobString(a, sortBy) < jobString(b, sortBy)
	})
}

// stableSort 以 less 为严格小于谓词做稳定排序；reverse 时翻转比较但保持等值原序
// （对齐 Python sorted(..., reverse=True) 的稳定性）。
func stableSort(jobs []map[string]any, reverse bool, less func(a, b map[string]any) bool) []map[string]any {
	out := append([]map[string]any(nil), jobs...)
	sort.SliceStable(out, func(i, j int) bool {
		if reverse {
			return less(out[j], out[i])
		}
		return less(out[i], out[j])
	})
	return out
}

// Paginate 对齐 paginate：1-based page 与 limit 切片，越界返回空列表（非 nil，
// 保证 JSON 为 [] 而非 null）。
func Paginate(jobs []map[string]any, page, limit int) []map[string]any {
	if page < 1 || limit < 1 {
		return []map[string]any{}
	}
	start := (page - 1) * limit
	if start >= len(jobs) {
		return []map[string]any{}
	}
	end := start + limit
	if end > len(jobs) {
		end = len(jobs)
	}
	return jobs[start:end]
}

// ComputeStats 对齐 compute_stats：基于筛选后、切片前的列表统计各状态数量。
func ComputeStats(jobs []map[string]any) Stats {
	stats := Stats{Total: len(jobs)}
	for _, j := range jobs {
		switch jobString(j, "jobStatus") {
		case "RUNNING":
			stats.Running++
		case "IDLE":
			stats.Idle++
		case "HOLDING":
			stats.Holding++
		case "COMPLETED":
			stats.Completed++
		default:
			stats.Other++
		}
	}
	return stats
}

// BuildCacheKey 对齐 build_cache_key：按用户组排序归一，保证顺序无关。
func BuildCacheKey(clusterName, username string, groups []string) string {
	groupPart := ""
	if len(groups) > 0 {
		sorted := append([]string(nil), groups...)
		sort.Strings(sorted)
		groupPart = strings.Join(sorted, ",")
	}
	return fmt.Sprintf("%s|%s|%s", clusterName, username, groupPart)
}

// FilterSortPage 组合 job_service.query_jobs 的核心步骤：
// 筛选 → 统计（基于筛选后全量）→ 排序 → 分页，返回当前页、筛选后总数与统计。
func FilterSortPage(jobs []map[string]any, q PageQuery) ([]map[string]any, int, Stats) {
	filtered := FilterJobs(jobs, q.Filters)
	stats := ComputeStats(filtered)
	ordered := SortJobs(filtered, q.SortBy, q.SortOrder)
	return Paginate(ordered, q.Page, q.Limit), len(filtered), stats
}

// active 判断过滤条件是否生效（nil 或空串均视为不过滤）。
func active(value *string) bool {
	return value != nil && *value != ""
}

// filter 通用切片过滤（保持原顺序）。
func filter(jobs []map[string]any, keep func(map[string]any) bool) []map[string]any {
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		if keep(j) {
			out = append(out, j)
		}
	}
	return out
}

// jobString 取作业字段的字符串值，对齐 Python str(j.get(key) or "")：
// 缺失/None → ""；字符串原样；其余按 Python str() 形态转换。
func jobString(job map[string]any, key string) string {
	value, ok := job[key]
	if !ok || value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return pythonStr(value)
}

// pythonStr 复刻 Python str() 的常见标量形态（bool 输出 True/False）。
func pythonStr(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}
