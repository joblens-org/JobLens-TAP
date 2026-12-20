// provider.go 调度器 Provider 接口与 Condor 域共享逻辑（RESTD 与 CLI 复用）。
// 移植权威：legacy/backend/schedulers/htc_restd_jobs.py（状态/时间/映射/过滤/校验语义）。
package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Job 调度器作业统一视图。Raw 为 legacy 映射 dict 的完整键集
// （Condor 对齐 _map_job_classad 13 键，Slurm 对齐 _build_job_dict 12 键）；
// 2026-11-04 起另含新增的 scheduler_groups 组元数据键（Task1，不在 legacy 键数内）。
type Job struct {
	Attempt   CondorAttempt `json:"-"`
	JobID     string
	Owner     string
	Status    string
	QueueTime string
	Host      string
	Raw       map[string]any
}

// Query 作业查询条件。
// UserGroups 由上层用于 schedd/tag 选择（internal/cluster.ResolveTags），
// 不参与作业过滤 — legacy 无组白名单逻辑（fix F7）。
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

// restdTimeout 对齐 Python RESTD_TIMEOUT = 10 秒（亦即 CLI sub_command timeout）。
const restdTimeout = 10 * time.Second

// shanghaiTZ 上海固定 +8 时区（无夏令时，免 tzdata 依赖），对齐 ZoneInfo("Asia/Shanghai")。
var shanghaiTZ = time.FixedZone("Asia/Shanghai", 8*3600)

// shanghaiTimeLayout 对齐 _ts_to_shanghai 的 "%Y-%m-%d %H:%M:%S"（无时区后缀）。
const shanghaiTimeLayout = "2006-01-02 15:04:05"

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

// idString 对齐 str(job.get("job_id") or "")（slurm_restd_jobs.py:72）：
// 字符串原样（空串即空），数字 0 / 缺失 → 空串，其余数字转十进制字符串。
func idString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if n := safeInt(v); n != 0 {
		return strconv.FormatInt(n, 10)
	}
	return ""
}

// schedulerTimeValue 兼容调度器时间字段的两种形态：
//   - 旧版本（以及 Condor ClassAd）：Unix 秒，数字或字符串；
//   - slurmrestd 24.11+：{"set": bool, "infinite": bool, "number": N}。
//
// set=false / infinite=true 表示没有有效时间，返回 nil，避免把 map 交给 safeInt
// 后静默得到 0——作业映射会因此丢失 submit/start 时间，授权校验还会把空时间
// 判为证据异常并返回 500。
func schedulerTimeValue(v any) any {
	object, ok := v.(map[string]any)
	if !ok {
		return v
	}
	if set, ok := object["set"].(bool); ok && !set {
		return nil
	}
	if infinite, ok := object["infinite"].(bool); ok && infinite {
		return nil
	}
	return object["number"]
}

// toShanghaiTime Unix 时间戳 → 上海时区 "YYYY-MM-DD HH:MM:SS"；
// 0/无效 → 空串（对齐 _ts_to_shanghai，htc_restd_jobs.py:44-59）。
func toShanghaiTime(v any) string {
	ts := safeInt(schedulerTimeValue(v))
	if ts == 0 {
		return ""
	}
	return time.Unix(ts, 0).In(shanghaiTZ).Format(shanghaiTimeLayout)
}

// ParseShanghaiTime 解析 toShanghaiTime 产出的 "YYYY-MM-DD HH:MM:SS"（上海 +8、
// 无时区后缀）字符串；空串/格式不符返回 (zero, false)。消费方（如 ES 查询）
// 必须先经本函数归一——ES 把无时区的裸时间串解释为 UTC，直接下发会差 8 小时。
func ParseShanghaiTime(value string) (time.Time, bool) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, false
	}
	parsed, err := time.ParseInLocation(shanghaiTimeLayout, value, shanghaiTZ)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

// condorRequestMemoryMB 取 Condor classad RequestMemory（restd 小写键
// requestmemory，CLI 小写化后同构）：HTCondor 在 classad 中把申请内存归一为
// MiB 整数（提交侧 request_memory = 2GB 等任意单位写入前已换算）。
// 缺失 / 0 / 负数 / 非有限值 / 非法形态一律返回 0（= 无申请量，调用方不落键，
// 不把缺失伪装成实测 0）。字符串数字容忍与 safeInt 既有语义一致。
func condorRequestMemoryMB(value any) float64 {
	var parsed float64
	switch v := value.(type) {
	case float64:
		parsed = v
	case int:
		parsed = float64(v)
	case int64:
		parsed = float64(v)
	case json.Number:
		text, err := v.Float64()
		if err != nil {
			return 0
		}
		parsed = text
	case string:
		text, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		parsed = text
	default:
		return 0
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed <= 0 {
		return 0
	}
	return parsed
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

// mapCondorStatus HTCondor jobstatus 数字 → 状态字符串
// （对齐 _convert_job_status :33-41，与 htc_jobs.py:218-236 一致）：
// 1→IDLE / 2→RUNNING / 5→HOLDING / 其余（含 0/3/4）→OTHER。
func mapCondorStatus(jobstatus int64) string {
	switch jobstatus {
	case 1:
		return "IDLE"
	case 2:
		return "RUNNING"
	case 5:
		return "HOLDING"
	default:
		return "OTHER"
	}
}

// mapCondorClassad 将 restd classad（小写字段）映射为 Job，
// Raw 为 _map_job_classad（htc_restd_jobs.py:92-106）的 13 个 legacy 键 dict
// （另含新增的 scheduler_groups 组元数据键，非 legacy 键数）：
//   - JobNodeList 仅 RUNNING 取 remotehost（:79-83）
//   - jobStartTime 仅 RUNNING/HOLDING 取 jobstartdate（:73-77）
//   - hold_reason 仅 HOLDING 取 holdreason（:85-88）
//   - qdate 无回退（:95）
func mapCondorClassad(classad map[string]any, schedd string) Job {
	jobStatus := mapCondorStatus(safeInt(classad["jobstatus"]))

	jobStartTime := ""
	if jobStatus == "RUNNING" || jobStatus == "HOLDING" {
		jobStartTime = toShanghaiTime(classad["jobstartdate"])
	}
	jobNodeList := ""
	if jobStatus == "RUNNING" {
		jobNodeList = strValue(classad["remotehost"])
	}
	holdReason := ""
	if jobStatus == "HOLDING" {
		holdReason = strValue(classad["holdreason"])
	}

	hepJobType := strValue(classad["hepjob_jobtype"])
	jobID := fmt.Sprintf("%d.%d", safeInt(classad["clusterid"]), safeInt(classad["procid"]))
	submitTime := toShanghaiTime(classad["qdate"])
	owner := strValue(classad["owner"])

	raw := map[string]any{
		"jobId":            jobID,
		"jobType":          hepJobType,
		"jobSubmitTime":    submitTime,
		"jobStatus":        jobStatus,
		"jobStartTime":     jobStartTime,
		"JobNodeList":      jobNodeList,
		"jobrunos":         strValue(classad["hepjob_requestos"]),
		"jobtimelimit":     "24:00:00",
		"hold_reason":      holdReason,
		"owner":            owner,
		"HepJob_RealGroup": strValue(classad["hepjob_realgroup"]),
		"HepJob_JobType":   hepJobType,
		"schedd":           schedd,
		// 调度器组字段原值快照（HepJob_RealGroup / AcctGroup 双源，不逐行 fallback）。
		"scheduler_groups": CondorJobGroups(classad),
	}
	// 申请内存（MiB，>0 才落键；缺失不伪装成 0）。Slurm 的 memory 字段为
	// 带单位字符串（如 "1875M"）且分 per-node/per-cpu 形态，归一规则未定，
	// 暂不下发——待与组维度统一设计（R6）一并处理。
	if memRequest := condorRequestMemoryMB(classad["requestmemory"]); memRequest > 0 {
		raw["mem_request_mb"] = memRequest
	}
	return Job{
		Attempt:   AttemptFromFields(classad["globaljobid"], classad["numjobstarts"], classad["jobcurrentstartdate"], classad["remotehost"]),
		JobID:     jobID,
		Owner:     owner,
		Status:    jobStatus,
		QueueTime: submitTime,
		Host:      jobNodeList,
		Raw:       raw,
	}
}

// normalizeClassadKeys 将 condor_q -json 的 CamelCase 键小写化，
// 使 CLI 输出与 restd classad 键名同构（restd 即 ClassAd 属性名的全小写形式）。
func normalizeClassadKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

// filterByOwner 客户端 Owner 精确匹配：Slurm 为对齐 slurm_restd_jobs.py:111 的
// 客户端过滤；Condor 为服务端 constraint（:138）的等价兜底。
func filterByOwner(jobs []Job, q Query) []Job {
	out := make([]Job, 0, len(jobs))
	for _, j := range jobs {
		if j.Owner == q.Username {
			out = append(out, j)
		}
	}
	return out
}
