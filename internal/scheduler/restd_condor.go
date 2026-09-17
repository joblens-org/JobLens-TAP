// restd_condor.go HTCondor RESTD Provider（HTTP 实现）。
// 移植权威：legacy/backend/schedulers/htc_restd_jobs.py。
// 差异（brief 契约）：请求路径为 {base}/jobs（schedd 走 query 参数），
// 响应为顶层 {"jobs":[...]} 且字段 CamelCase（与 condor_q -json 同构）。
package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// Condor RESTD 投影字段清单（对齐 htc_restd_jobs.py:139 / :170 的两个 projection）。
const (
	condorUserProjection  = "Owner,ClusterId,ProcId,HepJob_RealGroup,Qdate,JobStatus,JobStartDate,RemoteHost,HepJob_JobType,HepJob_RequestOS,HoldReason"
	condorExistProjection = "Owner,ClusterId,ProcId,Qdate,JobStatus,JobStartDate,RemoteHost"
)

// CondorRestdProvider 通过 htcondor-restd 查询作业。
type CondorRestdProvider struct {
	baseURL string
	schedd  string
	client  *http.Client
}

// NewCondorRestdProvider 构造 Condor RESTD Provider；client 为 nil 时用 10s 超时默认客户端
// （对齐 RESTD_TIMEOUT=10）。
func NewCondorRestdProvider(baseURL, schedd string, client *http.Client) *CondorRestdProvider {
	if client == nil {
		client = &http.Client{Timeout: restdTimeout}
	}
	return &CondorRestdProvider{baseURL: baseURL, schedd: schedd, client: client}
}

// Name 实现 Provider。
func (p *CondorRestdProvider) Name() string { return "condor-restd" }

// GetUserJobs 查询用户作业（对齐 htc_restd_jobs.get_user_jobs）：
// constraint Owner 精确匹配 + 客户端过滤（owner + 组白名单）。
func (p *CondorRestdProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	raws, err := p.fetch(ctx, condorOwnerConstraint(q.Username), condorUserProjection)
	if err != nil {
		return nil, err
	}
	return filterJobs(mapCondorJobs(raws), q, "HepJob_RealGroup"), nil
}

// JobExists 检查作业是否存在（对齐 htc_restd_jobs.job_is_exist:151-179）：
// jobid 整数校验 + constraint Owner/ClusterId/ProcId，命中且 Owner 匹配即存在。
func (p *CondorRestdProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	clusterID, procID, err := parseCondorJobID(q.JobID)
	if err != nil {
		return false, err
	}
	constraint := fmt.Sprintf("%s && ClusterId==%d && ProcId==%d",
		condorOwnerConstraint(q.Username), clusterID, procID)
	raws, err := p.fetch(ctx, constraint, condorExistProjection)
	if err != nil {
		return false, err
	}
	wantJobID := fmt.Sprintf("%d.%d", clusterID, procID)
	for _, j := range mapCondorJobs(raws) {
		if j.Owner == q.Username && j.JobID == wantJobID {
			return true, nil
		}
	}
	return false, nil
}

// fetch GET {base}/jobs，返回 jobs 数组（对齐 _restd_get_jobs：HTTP 错误直接返回 error）。
func (p *CondorRestdProvider) fetch(ctx context.Context, constraint, projection string) ([]map[string]any, error) {
	params := url.Values{}
	if p.schedd != "" {
		params.Set("schedd", p.schedd)
	}
	params.Set("constraint", constraint)
	params.Set("projection", projection)
	reqURL := p.baseURL + "/jobs?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("condor restd 请求构造失败: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("condor restd 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("condor restd GET %s: HTTP %d", reqURL, resp.StatusCode)
	}
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("condor restd 响应解析失败: %w", err)
	}
	return body.Jobs, nil
}

// mapCondorJobs 批量映射（跳过非对象条目，对齐 Python isinstance(classad, dict) 检查）。
func mapCondorJobs(raws []map[string]any) []Job {
	jobs := make([]Job, 0, len(raws))
	for _, raw := range raws {
		if raw == nil {
			continue
		}
		jobs = append(jobs, mapCondorJob(raw))
	}
	return jobs
}
