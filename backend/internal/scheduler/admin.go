package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// AdminProvider 独立承载跨属主查询；普通 Provider 的用户过滤契约不变。
type AdminProvider interface {
	QueryAdmin(context.Context, AdminJobFilter) (AdminSnapshot, error)
	LookupAdminJob(context.Context, string) (*AdminJob, error)
}

// AdminJob 保留权威调度身份和全部执行节点，供管理员查询与采集复核使用。
// StartedAt 是调度器报告的真实开始时间（Condor JobStartDate / Slurm
// start_time，UTC RFC3339）；未开始的作业没有该时间，恒为空串——不把提交
// 时间冒充开始时间，也不制造时间。
type AdminJob struct {
	JobID        string
	Owner        string
	Status       string
	SubmittedAt  string
	StartedAt    string
	Nodes        []string
	Slot         string
	HepJobType   string
	HepRealGroup string
	// MemRequestMB 是申请内存（MiB，Condor RequestMemory 归一值；0 = 未上报）。
	// Slurm 带单位字符串的归一规则未定，暂不填充。
	MemRequestMB float64
	// Groups 是调度器组字段原值快照（scheduler_groups），由两类 admin mapper
	// 统一填充；仅供展示与聚合，不参与筛选（AdminJobFilter 仍按 HepRealGroup）。
	Groups JobGroupMetadata
}

// AdminNode 仅提供调度状态注释，不定义注册中心的节点全集。
type AdminNode struct {
	Name  string
	State string
}

// AdminSnapshot 明确报告来源完整性，部分结果不提供总数承诺。
type AdminSnapshot struct {
	Jobs     []AdminJob
	Nodes    []AdminNode
	Complete bool
	Status   string
	Error    string
}

// ErrAdminJobNotFound 表示精确数据源未返回当前作业，不能据此触发采集。
var ErrAdminJobNotFound = errors.New("admin scheduler job not found")

// adminOptionalTimestamp 解析可选时间戳（开始时间类字段）：缺失 / 未设置
// （{"set":false}）/ 非法 / 零值一律返回空串——真实调度器对未开始的作业不报告
// 开始时间，缺省不构成证据错误（与必填的 adminTimestamp 提交时间区分）。
func adminOptionalTimestamp(value any) string {
	if object, ok := value.(map[string]any); ok {
		if set, ok := object["set"].(bool); ok && !set {
			return ""
		}
		value = object["number"]
	}
	if !validSchedulerInteger(value) {
		return ""
	}
	seconds := safeInt(value)
	if seconds <= 0 || seconds > 253402300799 {
		return ""
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
}

func adminCondorLimit() (int, error) {
	value := strings.TrimSpace(os.Getenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT"))
	if value == "" {
		return 10000, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 0 {
		return 0, fmt.Errorf("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT must be a nonnegative integer")
	}
	return limit, nil
}

func adminSnapshot(jobs []AdminJob, nodes []AdminNode, nodeErr error) AdminSnapshot {
	result := AdminSnapshot{Jobs: jobs, Nodes: nodes, Complete: true, Status: "ok"}
	if result.Jobs == nil {
		result.Jobs = []AdminJob{}
	}
	if result.Nodes == nil {
		result.Nodes = []AdminNode{}
	}
	if nodeErr != nil {
		result.Complete, result.Status = false, "partial"
		result.Error = "scheduler nodes: " + nodeErr.Error()
	}
	return result
}

func adminCondorSnapshot(jobs []AdminJob, nodes []AdminNode, nodeErr error, limit int) AdminSnapshot {
	result := adminSnapshot(jobs, nodes, nodeErr)
	warning := ""
	if limit == 0 {
		result.Complete, result.Status = false, "unknown"
		warning = "Condor result limit is unknown; completeness cannot be verified"
	} else if len(jobs) >= limit {
		result.Jobs = jobs[:limit]
		result.Complete, result.Status = false, "partial"
		warning = "Condor result limit reached; additional jobs may be omitted"
	}
	if warning != "" {
		if result.Error != "" {
			result.Error += "; "
		}
		result.Error += warning
	}
	return result
}

func adminHTTPGet(ctx context.Context, client *http.Client, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("scheduler HTTP %d", response.StatusCode)
	}
	return io.ReadAll(response.Body)
}

func adminDecodeClassads(data []byte, restd bool) ([]map[string]any, error) {
	var raws []map[string]any
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJobEvidence, err)
	}
	if raws == nil {
		return nil, ErrInvalidJobEvidence
	}
	for i, raw := range raws {
		if restd {
			var ok bool
			raw, ok = raw["classad"].(map[string]any)
			if !ok {
				return nil, ErrInvalidJobEvidence
			}
		}
		if raw == nil {
			return nil, ErrInvalidJobEvidence
		}
		raws[i] = normalizeClassadKeys(raw)
	}
	return raws, nil
}

func adminTimestamp(value any) (string, error) {
	if object, ok := value.(map[string]any); ok {
		if set, ok := object["set"].(bool); ok && !set {
			return "", ErrInvalidJobEvidence
		}
		value = object["number"]
	}
	if !validSchedulerInteger(value) {
		return "", ErrInvalidJobEvidence
	}
	seconds := safeInt(value)
	if seconds <= 0 || seconds > 253402300799 {
		return "", ErrInvalidJobEvidence
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339), nil
}

func adminCondorJob(raw map[string]any) (AdminJob, error) {
	if !validCondorIdentity(raw) {
		return AdminJob{}, ErrInvalidJobEvidence
	}
	submitted, err := adminTimestamp(raw["qdate"])
	if err != nil {
		return AdminJob{}, err
	}
	status := "UNKNOWN"
	switch safeInt(raw["jobstatus"]) {
	case 1:
		status = "IDLE"
	case 2:
		status = "RUNNING"
	case 3:
		status = "REMOVED"
	case 4:
		status = "COMPLETED"
	case 5:
		status = "HOLDING"
	case 6:
		status = "TRANSFERRING"
	case 7:
		status = "SUSPENDED"
	}
	job := AdminJob{JobID: fmt.Sprintf("%d.%d", safeInt(raw["clusterid"]), safeInt(raw["procid"])), Owner: strValue(raw["owner"]), Status: status, SubmittedAt: submitted, StartedAt: adminOptionalTimestamp(raw["jobstartdate"]), Nodes: []string{}}
	job.HepJobType, _ = raw["hepjob_jobtype"].(string)
	job.HepRealGroup, _ = raw["hepjob_realgroup"].(string)
	// 申请内存（MiB；0 = 未上报，不落 wire 键）。
	job.MemRequestMB = condorRequestMemoryMB(raw["requestmemory"])
	// 组字段原值快照（RealGroup / AcctGroup 双源）。
	job.Groups = CondorJobGroups(raw)
	hosts := strings.FieldsFunc(strValue(raw["remotehost"]), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
	for _, host := range hosts {
		slot, node, ok := strings.Cut(host, "@")
		if ok {
			if slot == "" || node == "" || strings.Contains(node, "@") {
				return AdminJob{}, ErrInvalidJobEvidence
			}
			if len(hosts) == 1 {
				job.Slot = slot
			}
		} else {
			node = host
		}
		job.Nodes = append(job.Nodes, node)
	}
	job.Nodes = adminUniqueStrings(job.Nodes)
	return job, nil
}

func adminSlurmJob(raw map[string]any) (AdminJob, error) {
	if !validSchedulerInteger(raw["job_id"]) || safeInt(raw["job_id"]) <= 0 || strings.TrimSpace(strValue(raw["user_name"])) == "" {
		return AdminJob{}, ErrInvalidJobEvidence
	}
	submitted, err := adminTimestamp(raw["submit_time"])
	if err != nil {
		return AdminJob{}, err
	}
	nodes, err := expandAdminHostlist(strValue(raw["nodes"]))
	if err != nil {
		return AdminJob{}, err
	}
	// 组字段原值快照（account / group_name / group_id 三源分立）。
	return AdminJob{JobID: idString(raw["job_id"]), Owner: strValue(raw["user_name"]), Status: adminSlurmState(raw["job_state"]), SubmittedAt: submitted, StartedAt: adminOptionalTimestamp(raw["start_time"]), Nodes: nodes, Groups: SlurmJobGroups(raw)}, nil
}

func adminStateWords(value any) []string {
	if single, ok := value.(string); ok {
		return strings.FieldsFunc(strings.ToUpper(single), func(r rune) bool { return r == '+' || r == ',' || r == ' ' })
	}
	return strSlice(value)
}

func adminSlurmState(value any) string {
	states := adminStateWords(value)
	if len(states) != 1 {
		// 清理中的作业仍可占用节点，不能将其提前计为已完成。
		for _, state := range states {
			if state == "COMPLETING" {
				return "COMPLETING"
			}
		}
		return "UNKNOWN"
	}
	switch states[0] {
	case "PENDING":
		return "IDLE"
	case "RUNNING", "COMPLETING", "COMPLETED", "CANCELLED", "SUSPENDED":
		return states[0]
	case "FAILED", "TIMEOUT", "NODE_FAIL", "OUT_OF_MEMORY", "BOOT_FAIL", "DEADLINE", "PREEMPTED":
		return "FAILED"
	default:
		return "UNKNOWN"
	}
}

func adminMapJobs(raws []map[string]any, mapper func(map[string]any) (AdminJob, error)) ([]AdminJob, error) {
	jobs := make([]AdminJob, 0, len(raws))
	seen := make(map[string]bool, len(raws))
	for _, raw := range raws {
		job, err := mapper(raw)
		if err != nil {
			return nil, err
		}
		if seen[job.JobID] {
			return nil, ErrAmbiguousJob
		}
		seen[job.JobID] = true
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func adminUniqueJob(jobs []AdminJob, id string) (*AdminJob, error) {
	if len(jobs) == 0 {
		return nil, ErrAdminJobNotFound
	}
	if len(jobs) != 1 {
		return nil, ErrAmbiguousJob
	}
	if jobs[0].JobID != id {
		return nil, errJobIDMismatch
	}
	return &jobs[0], nil
}

func adminUniqueStrings(values []string) []string {
	sort.Strings(values)
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" && (len(result) == 0 || result[len(result)-1] != value) {
			result = append(result, value)
		}
	}
	return result
}

func adminMergeNodes(nodes []AdminNode) []AdminNode {
	byName := make(map[string]string, len(nodes))
	ranks := map[string]int{"unknown": 0, "idle": 1, "busy": 2, "unavailable": 3}
	for _, node := range nodes {
		previous, ok := byName[node.Name]
		if !ok || ranks[node.State] > ranks[previous] {
			byName[node.Name] = node.State
		}
	}
	result := make([]AdminNode, 0, len(byName))
	for name, state := range byName {
		result = append(result, AdminNode{Name: name, State: state})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}
