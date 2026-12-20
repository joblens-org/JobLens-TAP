// restd_slurm.go Slurm RESTD Provider（HTTP 实现）+ Slurm 域映射（CLI 复用）。
// 移植权威：legacy/backend/schedulers/slurm_restd_jobs.py（裸 GET，无认证头）。
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// slurmDefaultAPIVersion 对齐 Python SLURM_API_VERSION 默认 "v0.0.44"（:31）。
const slurmDefaultAPIVersion = "v0.0.44"

// errSlurmJobNotFound 单作业端点 404（对齐 :118-119 return None）。
// 仅 JobExists 将其视为"不存在"；GetUserJobs 的 /jobs 端点 404 属配置故障，
// 对齐 :108-109 raise_for_status 直接报错。
var errSlurmJobNotFound = errors.New("slurm restd job not found")

// SlurmRestdProvider 通过 slurmrestd 查询作业。
type SlurmRestdProvider struct {
	baseURL    string
	apiVersion string
	client     *http.Client
}

// NewSlurmRestdProvider 构造 Slurm RESTD Provider；apiVersion 空时回退 v0.0.44
// （对齐 :31），client 为 nil 时用 10s 超时默认客户端（对齐 RESTD_TIMEOUT=10）。
func NewSlurmRestdProvider(baseURL, apiVersion string, client *http.Client) *SlurmRestdProvider {
	if apiVersion == "" {
		apiVersion = slurmDefaultAPIVersion
	}
	if client == nil {
		client = &http.Client{Timeout: restdTimeout}
	}
	return &SlurmRestdProvider{baseURL: baseURL, apiVersion: apiVersion, client: client}
}

// Name 实现 Provider。
func (p *SlurmRestdProvider) Name() string { return "slurm-restd" }

// GetUserJobs 查询用户作业（对齐 :104-141）：GET /slurm/<ver>/jobs 裸请求
// （无任何认证头，:106-108），全量拉取后客户端按 user_name 过滤（:111）。
func (p *SlurmRestdProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	raws, err := p.getJobs(ctx, fmt.Sprintf("%s/slurm/%s/jobs", p.baseURL, p.apiVersion))
	if err != nil {
		return nil, err
	}
	return filterByOwner(mapSlurmJobs(raws), q), nil
}

// JobExists 仅在作业编号唯一匹配且归属请求用户时返回 true。
func (p *SlurmRestdProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	job, err := p.LookupJob(ctx, q)
	return ownedJob(job, err, q.Username)
}

// getJobs 裸 GET 并解析 {"jobs": [...]}；404 以 errSlurmJobNotFound 返回，
// 由调用方决定语义（GetUserJobs 视为错误，JobExists 视为不存在）。
func (p *SlurmRestdProvider) getJobs(ctx context.Context, reqURL string) ([]map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("slurm restd 请求构造失败: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("slurm restd 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errSlurmJobNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("slurm restd GET %s: HTTP %d", reqURL, resp.StatusCode)
	}
	raws, err := decodeSlurmJobs(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("slurm restd 响应解析失败: %w", err)
	}
	return raws, nil
}

// mapSlurmState job_state 数组 → 状态字符串
// （对齐 _map_job_state :49-58，取首元素）：
// PENDING→IDLE / RUNNING→RUNNING / SUSPENDED|COMPLETING→HOLDING / 其余（含空）→OTHER。
func mapSlurmState(states []string) string {
	state := ""
	if len(states) > 0 {
		state = states[0]
	}
	switch state {
	case "PENDING":
		return "IDLE"
	case "RUNNING":
		return "RUNNING"
	case "SUSPENDED", "COMPLETING":
		return "HOLDING"
	default:
		return "OTHER"
	}
}

// mapSlurmJob 将 Slurm 作业对象映射为 Job（对齐 _build_job_dict :61-87）：
// job_id 直接使用（0/缺失→""，:72）；submit_time→上海时间；
// JobNodeList ← nodes 不按状态过滤（:67）；jobStartTime 仅 RUNNING（:66）。
func mapSlurmJob(raw map[string]any) Job {
	jobStatus := mapSlurmState(strSlice(raw["job_state"]))
	startTime := ""
	if jobStatus == "RUNNING" {
		startTime = toShanghaiTime(raw["start_time"])
	}
	nodeList := strValue(raw["nodes"])
	jobName := strValue(raw["name"])
	owner := strValue(raw["user_name"])
	jobID := idString(raw["job_id"])
	submitTime := toShanghaiTime(raw["submit_time"])

	mapped := map[string]any{
		"jobId":            jobID,
		"jobType":          jobName,
		"jobSubmitTime":    submitTime,
		"jobStatus":        jobStatus,
		"jobStartTime":     startTime,
		"JobNodeList":      nodeList,
		"jobrunos":         strValue(raw["partition"]),
		"jobtimelimit":     "24:00:00",
		"hold_reason":      "",
		"owner":            owner,
		"HepJob_RealGroup": strValue(raw["account"]),
		"HepJob_JobType":   jobName,
		// 调度器组字段原值快照（account / group_name / group_id 三源分立）；
		// 旧 HepJob_RealGroup=account 兼容映射保持不变。
		"scheduler_groups": SlurmJobGroups(raw),
	}
	return Job{
		JobID:     jobID,
		Owner:     owner,
		Status:    jobStatus,
		QueueTime: submitTime,
		Host:      nodeList,
		Raw:       mapped,
	}
}

// mapSlurmJobs 批量映射（RESTD 与 squeue --json 复用）。
func mapSlurmJobs(raws []map[string]any) []Job {
	jobs := make([]Job, 0, len(raws))
	for _, raw := range raws {
		if raw == nil {
			continue
		}
		jobs = append(jobs, mapSlurmJob(raw))
	}
	return jobs
}
