// restd_condor.go HTCondor RESTD Provider（HTTP 实现）。
// 移植权威：legacy/backend/schedulers/htc_restd_jobs.py。
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Condor RESTD 投影字段清单（对齐 htc_restd_jobs.py:139 / :170 的两个 projection）；
// 普通投影在 legacy 基础上追加 AcctGroup（scheduler_groups 双源需要，不新增
// AccountingGroup）与 RequestMemory（mem_request_mb 申请内存，2026-11 R2），
// 存在性校验投影保持最小字段集。
const (
	condorUserProjection  = "Owner,ClusterId,ProcId,HepJob_RealGroup,AcctGroup,Qdate,JobStatus,JobStartDate,RemoteHost,HepJob_JobType,HepJob_RequestOS,HoldReason,RequestMemory"
	condorExistProjection = "Owner,ClusterId,ProcId,Qdate,JobStatus,JobStartDate,RemoteHost"
)

// CondorRestdProvider 通过 htcondor-restd 查询作业。
type CondorRestdProvider struct {
	baseURL string
	schedd  string
	pool    string
	client  *http.Client
}

// NewCondorRestdProvider 构造 Condor RESTD Provider；client 为 nil 时用 10s 超时
// 默认客户端（对齐 RESTD_TIMEOUT=10）。pool 经 WithPool 注入（legacy 来自 ClusterConfig）。
func NewCondorRestdProvider(baseURL, schedd string, client *http.Client) *CondorRestdProvider {
	if client == nil {
		client = &http.Client{Timeout: restdTimeout}
	}
	return &CondorRestdProvider{baseURL: baseURL, schedd: schedd, client: client}
}

// WithPool 注入 condor 收集池（对齐 params pool，htc_restd_jobs.py:137/:164）。
func (p *CondorRestdProvider) WithPool(pool string) *CondorRestdProvider {
	p.pool = pool
	return p
}

// Name 实现 Provider。
func (p *CondorRestdProvider) Name() string { return "condor-restd" }

// GetUserJobs 查询用户作业（对齐 htc_restd_jobs.get_user_jobs :134-148）：
// constraint Owner 精确匹配 + 客户端 Owner 兜底过滤。
func (p *CondorRestdProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	jobs, err := p.fetch(ctx, condorOwnerConstraint(q.Username), condorUserProjection)
	if err != nil {
		return nil, err
	}
	return filterByOwner(jobs, q), nil
}

// JobExists 检查作业是否存在（对齐 job_is_exist :145-179，constraint 形态）：
// jobid 整数校验（:153-161）+ constraint Owner&&ClusterId&&ProcId（:163-171）。
func (p *CondorRestdProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	clusterID, procID, err := parseCondorJobID(q.JobID)
	if err != nil {
		return false, err
	}
	constraint := fmt.Sprintf("%s && ClusterId==%d && ProcId==%d",
		condorOwnerConstraint(q.Username), clusterID, procID)
	jobs, err := p.fetch(ctx, constraint, condorExistProjection)
	if err != nil {
		return false, err
	}
	wantJobID := fmt.Sprintf("%d.%d", clusterID, procID)
	job, err := uniqueJob(jobs, wantJobID)
	return ownedJob(job, err, q.Username)
}

// fetch GET {base}/v1/jobs/{schedd}?pool&constraint&projection（对齐 :247-254；
// schedd 为路径段），响应顶层数组、每元素 classad 嵌套（:144），HTTP 错误直接返回。
func (p *CondorRestdProvider) fetch(ctx context.Context, constraint, projection string) ([]Job, error) {
	if p.schedd == "" {
		return nil, fmt.Errorf("schedd is required for htcondor restd cluster query")
	}
	params := url.Values{}
	if p.pool != "" {
		params.Set("pool", p.pool)
	}
	params.Set("constraint", constraint)
	params.Set("projection", projection)
	reqURL := fmt.Sprintf("%s/v1/jobs/%s?%s", p.baseURL, url.PathEscape(p.schedd), params.Encode())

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
	// 顶层数组，每元素 {"classad": {...}}（对齐 :142-146 的遍历方式）
	var raws []struct {
		Classad map[string]any `json:"classad"`
	}
	decoder := json.NewDecoder(resp.Body)
	if err := decoder.Decode(&raws); err != nil {
		return nil, fmt.Errorf("condor restd 响应解析失败: %w", err)
	}
	strict := projection == condorExistProjection || projection == condorLookupProjection
	if strict {
		var trailing json.RawMessage
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return nil, ErrInvalidJobEvidence
		}
	}
	if strict && raws == nil {
		return nil, ErrInvalidJobEvidence
	}
	jobs := make([]Job, 0, len(raws))
	for _, r := range raws {
		if strict && !validCondorIdentity(r.Classad) {
			return nil, ErrInvalidJobEvidence
		}
		if r.Classad == nil {
			continue
		}
		jobs = append(jobs, mapCondorClassad(r.Classad, p.schedd))
	}
	return jobs, nil
}
