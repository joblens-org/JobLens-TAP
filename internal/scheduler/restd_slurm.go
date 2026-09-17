// restd_slurm.go Slurm RESTD Provider（HTTP 实现）+ Slurm 域映射（CLI 复用）。
// 移植权威：legacy/backend/schedulers/slurm_restd_jobs.py。
package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// slurmDefaultAPIVersion 对齐 Python SLURM_API_VERSION 默认 "v0.0.44"。
const slurmDefaultAPIVersion = "v0.0.44"

// SlurmRestdProvider 通过 slurmrestd 查询作业。
type SlurmRestdProvider struct {
	baseURL    string
	apiVersion string
	token      string
	client     *http.Client
}

// NewSlurmRestdProvider 构造 Slurm RESTD Provider；apiVersion 空时回退 v0.0.44
// （对齐 slurm_restd_jobs.py:31），client 用 10s 超时默认值（对齐 RESTD_TIMEOUT=10）。
func NewSlurmRestdProvider(baseURL, apiVersion, token string) *SlurmRestdProvider {
	if apiVersion == "" {
		apiVersion = slurmDefaultAPIVersion
	}
	return &SlurmRestdProvider{
		baseURL:    baseURL,
		apiVersion: apiVersion,
		token:      token,
		client:     &http.Client{Timeout: restdTimeout},
	}
}

// Name 实现 Provider。
func (p *SlurmRestdProvider) Name() string { return "slurm-restd" }

// GetUserJobs 查询用户作业（对齐 slurm_restd_jobs.py:104-141）：
// GET /slurm/<ver>/jobs 全量拉取后客户端按 user_name 过滤（brief 附加组白名单），
// 请求头 X-SLURM-USER-NAME / X-SLURM-USER-TOKEN 对齐 slurmrestd 认证约定。
func (p *SlurmRestdProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	reqURL := fmt.Sprintf("%s/slurm/%s/jobs", p.baseURL, p.apiVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("slurm restd 请求构造失败: %w", err)
	}
	req.Header.Set("X-SLURM-USER-NAME", q.Username)
	if p.token != "" {
		req.Header.Set("X-SLURM-USER-TOKEN", p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("slurm restd 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("slurm restd GET %s: HTTP %d", reqURL, resp.StatusCode)
	}
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("slurm restd 响应解析失败: %w", err)
	}
	return filterJobs(mapSlurmJobs(body.Jobs), q, "account"), nil
}

// JobExists 检查作业是否存在（对齐 slurm_restd_jobs.py:114-123,144-161）：
// GET /slurm/<ver>/job/<id>，404 → false；200 且 jobs 非空 → true（不做用户过滤，对齐 Python）。
func (p *SlurmRestdProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	reqURL := fmt.Sprintf("%s/slurm/%s/job/%s", p.baseURL, p.apiVersion, url.PathEscape(q.JobID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return false, fmt.Errorf("slurm restd 请求构造失败: %w", err)
	}
	req.Header.Set("X-SLURM-USER-NAME", q.Username)
	if p.token != "" {
		req.Header.Set("X-SLURM-USER-TOKEN", p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("slurm restd 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("slurm restd GET %s: HTTP %d", reqURL, resp.StatusCode)
	}
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, fmt.Errorf("slurm restd 响应解析失败: %w", err)
	}
	return len(body.Jobs) > 0, nil
}

// mapSlurmState job_state 数组 → 状态字符串。
// 分组对齐 slurm_restd_jobs.py:49-58 _map_job_state（取首元素），
// 命名跟随 brief 为 Condor 定下的小写约定：PENDING→idle、RUNNING→running、
// SUSPENDED/COMPLETING→held、其余（含空）→other。
func mapSlurmState(states []string) string {
	state := ""
	if len(states) > 0 {
		state = states[0]
	}
	switch state {
	case "PENDING":
		return "idle"
	case "RUNNING":
		return "running"
	case "SUSPENDED", "COMPLETING":
		return "held"
	default:
		return "other"
	}
}

// mapSlurmJob 将 Slurm 作业对象映射为 Job（对齐 slurm_restd_jobs.py:61-87 _build_job_dict）：
// job_id 直接使用；QueueTime ← submit_time；Host（nodes）仅 running 填充。
func mapSlurmJob(raw map[string]any) Job {
	status := mapSlurmState(strSlice(raw["job_state"]))
	host := ""
	if status == "running" {
		host = strValue(raw["nodes"])
	}
	return Job{
		JobID:     idString(raw["job_id"]),
		Owner:     strValue(raw["user_name"]),
		Status:    status,
		QueueTime: toRFC3339(raw["submit_time"]),
		Host:      host,
		Raw:       raw,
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
