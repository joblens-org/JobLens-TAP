// provider.go 调度器 Provider 接口与 Condor 域共享逻辑（RESTD 与 CLI 复用）。
// 移植权威：legacy/backend/schedulers/htc_restd_jobs.py（状态/时间/过滤/校验语义），
// Go 版契约（小写五态、RFC3339、/jobs 路径）以 task-5-brief.md 为准。
package scheduler

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Job 调度器作业统一视图（Raw 保留原始字段供上层使用）。
type Job struct {
	JobID     string
	Owner     string
	Status    string
	QueueTime string
	Host      string
	Raw       map[string]any
}

// Query 作业查询条件：Username 必填；UserGroups 非空时附加组白名单；JobID 用于存在性检查。
type Query struct {
	Username   string
	UserGroups []string
	JobID      string
}

// Provider 调度器数据源抽象（对齐 Python factory.py 的四个 Provider 类）。
type Provider interface {
	GetUserJobs(ctx context.Context, q Query) ([]Job, error)
	JobExists(ctx context.Context, q Query) (bool, error)
	Name() string
}

// restdTimeout 对齐 Python RESTD_TIMEOUT = 10 秒。
const restdTimeout = 10 * time.Second

// shanghaiTZ 上海固定 +8 时区（无夏令时，免 tzdata 依赖），对齐 Python ZoneInfo("Asia/Shanghai")。
var shanghaiTZ = time.FixedZone("Asia/Shanghai", 8*3600)

// safeInt 安全整数转换，失败返回 0（对齐 _safe_int；JSON 数字解码为 float64）。
func safeInt(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

// strValue 取字符串字段，非字符串一律空串（对齐 str(classad.get(...) or "")）。
func strValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// idString 作业 ID 直接使用：字符串原样，数字转十进制字符串（对齐 str(job.get("job_id"))）。
func idString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return strconv.FormatInt(safeInt(v), 10)
}

// toRFC3339 Unix 时间戳 → 上海时区 RFC3339；0/无效 → 空串
// （对齐 _ts_to_shanghai 的 falsy/0 → "" 语义，仅输出格式改为 RFC3339）。
func toRFC3339(v any) string {
	ts := safeInt(v)
	if ts == 0 {
		return ""
	}
	return time.Unix(ts, 0).In(shanghaiTZ).Format(time.RFC3339)
}

// strSlice 取字符串数组字段（JSON 数组），非数组返回 nil。
func strSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		out = append(out, strValue(item))
	}
	return out
}

// escapeClassAdStr 转义 ClassAd constraint 中的字符串值，返回带引号形式
// （对齐 htc_restd_jobs.py:62-65）。
func escapeClassAdStr(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
}

// condorOwnerConstraint 构造 Owner 精确匹配 constraint（对齐 htc_restd_jobs.py:138）。
func condorOwnerConstraint(username string) string {
	return "Owner==" + escapeClassAdStr(username)
}

// parseCondorJobID 校验 "<cluster>.<proc>" 格式并转为整数，
// 防 ClassAd constraint 注入（对齐 htc_restd_jobs.py:153-161，CWE-943）。
func parseCondorJobID(jobid string) (clusterID, procID int64, err error) {
	parts := strings.Split(jobid, ".")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid jobid format %q, expected '<cluster>.<proc>'", jobid)
	}
	clusterID, err = strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid jobid format %q, cluster/proc must be integers", jobid)
	}
	procID, err = strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid jobid format %q, cluster/proc must be integers", jobid)
	}
	return clusterID, procID, nil
}

// mapCondorStatus HTCondor JobStatus 数字 → 状态字符串。
// brief 权威映射：1 idle / 2 running / 3 removed / 4 completed / 5 held，其余 other。
func mapCondorStatus(jobstatus int64) string {
	switch jobstatus {
	case 1:
		return "idle"
	case 2:
		return "running"
	case 3:
		return "removed"
	case 4:
		return "completed"
	case 5:
		return "held"
	default:
		return "other"
	}
}

// mapCondorJob 将 Condor 作业对象（condor_q -json / RESTD 的 CamelCase 字段）映射为 Job：
//   - JobID = "<ClusterId>.<ProcId>"（对齐 htc_restd_jobs.py:93）
//   - QueueTime ← QDate（无效回退 CompletionDate）→ RFC3339（对齐 _ts_to_shanghai）
//   - Host 仅 running 填 RemoteHost（对齐 htc_restd_jobs.py:79-83）
func mapCondorJob(raw map[string]any) Job {
	status := mapCondorStatus(safeInt(raw["JobStatus"]))
	queueTime := toRFC3339(raw["QDate"])
	if queueTime == "" {
		queueTime = toRFC3339(raw["CompletionDate"])
	}
	host := ""
	if status == "running" {
		host = strValue(raw["RemoteHost"])
	}
	return Job{
		JobID:     fmt.Sprintf("%d.%d", safeInt(raw["ClusterId"]), safeInt(raw["ProcId"])),
		Owner:     strValue(raw["Owner"]),
		Status:    status,
		QueueTime: queueTime,
		Host:      host,
		Raw:       raw,
	}
}

// filterJobs 用户过滤：Owner 精确匹配（对齐 Python constraint / user_name 过滤）；
// UserGroups 非空时附加组字段白名单命中的作业（brief 定义的 Go 版新契约）。
// 空白名单时 map 查询必不命中，自然退化为仅 owner。
func filterJobs(jobs []Job, q Query, groupField string) []Job {
	groups := make(map[string]struct{}, len(q.UserGroups))
	for _, g := range q.UserGroups {
		groups[g] = struct{}{}
	}
	out := make([]Job, 0, len(jobs))
	for _, j := range jobs {
		if j.Owner == q.Username {
			out = append(out, j)
			continue
		}
		if _, ok := groups[strValue(j.Raw[groupField])]; ok {
			out = append(out, j)
		}
	}
	return out
}
