package scheduler

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// admin 投影在 legacy 基础上追加 AcctGroup（scheduler_groups 双源需要）。
// adminCondorProjection admin 全量查询投影；RequestMemory 为 2026-11 R2 新增
// （mem_request_mb 申请内存来源）。
const adminCondorProjection = "Owner,ClusterId,ProcId,Qdate,JobStatus,JobStartDate,RemoteHost,HepJob_JobType,HepJob_RealGroup,AcctGroup,RequestMemory"

func (p *CondorRestdProvider) QueryAdmin(ctx context.Context, filter AdminJobFilter) (AdminSnapshot, error) {
	constraint, err := filter.condorConstraint()
	if err != nil {
		return AdminSnapshot{}, err
	}
	limit, err := adminCondorLimit()
	if err != nil {
		return AdminSnapshot{}, err
	}
	jobs, err := p.adminJobs(ctx, constraint, limit)
	if err != nil {
		return AdminSnapshot{}, err
	}
	params := url.Values{"query": {"startd"}, "pool": {p.pool}, "projection": {"Name,Machine,State,Activity"}}
	data, nodeErr := adminHTTPGet(ctx, p.client, strings.TrimRight(p.baseURL, "/")+"/v1/status?"+params.Encode())
	var nodes []AdminNode
	if nodeErr == nil {
		nodes, nodeErr = adminCondorNodes(data, true)
	}
	return filterAdminSnapshot(adminCondorSnapshot(jobs, nodes, nodeErr, limit), filter), nil
}

func (p *CondorRestdProvider) LookupAdminJob(ctx context.Context, id string) (*AdminJob, error) {
	constraint, err := adminCondorJobConstraint(id)
	if err != nil {
		return nil, err
	}
	// 单作业复核不使用列表上限，列表截断或失败不能改变权威查询结果。
	jobs, err := p.adminJobs(ctx, constraint, 0)
	if err != nil {
		return nil, err
	}
	return adminUniqueJob(jobs, id)
}

func (p *CondorRestdProvider) adminJobs(ctx context.Context, constraint string, limit int) ([]AdminJob, error) {
	if strings.TrimSpace(p.schedd) == "" || strings.TrimSpace(p.pool) == "" {
		return nil, fmt.Errorf("Condor admin query requires an exact schedd and pool")
	}
	params := url.Values{"pool": {p.pool}, "constraint": {constraint}, "projection": {adminCondorProjection}}
	if limit > 0 {
		params.Set("limit", strconv.Itoa(limit))
	}
	endpoint := strings.TrimRight(p.baseURL, "/") + "/v1/jobs/" + url.PathEscape(p.schedd) + "?" + params.Encode()
	data, err := adminHTTPGet(ctx, p.client, endpoint)
	if err != nil {
		return nil, err
	}
	raws, err := adminDecodeClassads(data, true)
	if err != nil {
		return nil, err
	}
	return adminMapJobs(raws, adminCondorJob)
}

func (p *CondorCLIProvider) QueryAdmin(ctx context.Context, filter AdminJobFilter) (AdminSnapshot, error) {
	constraint, err := filter.condorConstraint()
	if err != nil {
		return AdminSnapshot{}, err
	}
	if strings.TrimSpace(p.schedd) == "" {
		return AdminSnapshot{}, fmt.Errorf("Condor admin query requires an exact schedd")
	}
	limit, err := adminCondorLimit()
	if err != nil {
		return AdminSnapshot{}, err
	}
	args := []string{"-allusers", "-json", "-attributes", adminCondorProjection}
	if filter.Active() {
		args = append(args, "-constraint", constraint)
	}
	if limit > 0 {
		args = append(args, "-limit", strconv.Itoa(limit))
	}
	jobs, err := p.adminJobs(ctx, args)
	if err != nil {
		return AdminSnapshot{}, err
	}
	statusArgs := []string{"-json", "-attributes", "Name,Machine,State,Activity"}
	if p.pool != "" {
		statusArgs = append(statusArgs, "-pool", p.pool)
	}
	data, nodeErr := execCommand(ctx, nil, "condor_status", statusArgs...)
	var nodes []AdminNode
	if nodeErr == nil {
		nodes, nodeErr = adminCondorNodes(data, false)
	}
	return filterAdminSnapshot(adminCondorSnapshot(jobs, nodes, nodeErr, limit), filter), nil
}

func (p *CondorCLIProvider) LookupAdminJob(ctx context.Context, id string) (*AdminJob, error) {
	if strings.TrimSpace(p.schedd) == "" {
		return nil, fmt.Errorf("Condor admin lookup requires an exact schedd")
	}
	constraint, err := adminCondorJobConstraint(id)
	if err != nil {
		return nil, err
	}
	jobs, err := p.adminJobs(ctx, []string{"-allusers", "-json", "-constraint", constraint, "-attributes", adminCondorProjection})
	if err != nil {
		return nil, err
	}
	return adminUniqueJob(jobs, id)
}

func (p *CondorCLIProvider) adminJobs(ctx context.Context, args []string) ([]AdminJob, error) {
	data, err := execCommand(ctx, nil, "condor_q", append(args, p.condorArgs()...)...)
	if err != nil {
		return nil, err
	}
	raws, err := adminDecodeClassads(data, false)
	if err != nil {
		return nil, err
	}
	return adminMapJobs(raws, adminCondorJob)
}

func adminCondorJobConstraint(id string) (string, error) {
	clusterID, procID, err := parseCondorJobID(id)
	if err != nil || clusterID < 0 || procID < 0 || fmt.Sprintf("%d.%d", clusterID, procID) != id {
		return "", fmt.Errorf("invalid Condor job ID")
	}
	return fmt.Sprintf("ClusterId==%d && ProcId==%d", clusterID, procID), nil
}

func adminCondorNodes(data []byte, restd bool) ([]AdminNode, error) {
	raws, err := adminDecodeClassads(data, restd)
	if err != nil {
		return nil, err
	}
	nodes := make([]AdminNode, 0, len(raws))
	for _, raw := range raws {
		name := strValue(raw["machine"])
		if name == "" {
			name = strValue(raw["name"])
		}
		if _, host, ok := strings.Cut(name, "@"); ok {
			name = host
		}
		if strings.TrimSpace(name) == "" {
			return nil, ErrInvalidJobEvidence
		}
		state := "unknown"
		switch strings.ToLower(strValue(raw["state"])) {
		case "claimed", "matched", "preempting":
			state = "busy"
		case "unclaimed":
			state = "idle"
		case "owner", "drained", "shutdown", "delete":
			state = "unavailable"
		}
		nodes = append(nodes, AdminNode{Name: name, State: state})
	}
	return adminMergeNodes(nodes), nil
}
