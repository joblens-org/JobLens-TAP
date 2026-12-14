package scheduler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
)

// JobLookup 是可选的权威身份查询接口，不扩展 Provider 的既有契约。
// 忽略 Username，仅按 JobID 查询；不存在返回 nil，多条匹配返回错误。
type JobLookup interface {
	LookupJob(ctx context.Context, q Query) (*Job, error)
}

// ErrAmbiguousJob 表示同一数据源返回多个匹配作业，不能用于授权。
var ErrAmbiguousJob = errors.New("ambiguous scheduler job")

func uniqueJob(jobs []Job, jobID string) (*Job, error) {
	var found *Job
	for _, job := range jobs {
		if job.JobID == "" || job.Owner == "" {
			return nil, ErrInvalidJobEvidence
		}
		if job.JobID != jobID {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%w: %s", ErrAmbiguousJob, jobID)
		}
		found = &job
	}
	if found == nil && len(jobs) > 0 {
		return nil, errJobIDMismatch
	}
	return found, nil
}

const condorLookupProjection = condorExistProjection + ",GlobalJobId,NumJobStarts,JobCurrentStartDate"

func (p *CondorCLIProvider) LookupJob(ctx context.Context, q Query) (*Job, error) {
	clusterID, procID, err := parseCondorJobID(q.JobID)
	if err != nil {
		return nil, err
	}
	constraint := fmt.Sprintf("ClusterId==%d && ProcId==%d", clusterID, procID)
	args := append([]string{"-json", "-constraint", constraint, "-attributes", condorLookupProjection}, p.condorArgs()...)
	jobs, err := p.runCondorQ(ctx, args)
	if err != nil {
		return nil, err
	}
	return uniqueJob(jobs, fmt.Sprintf("%d.%d", clusterID, procID))
}

func (p *CondorRestdProvider) LookupJob(ctx context.Context, q Query) (*Job, error) {
	clusterID, procID, err := parseCondorJobID(q.JobID)
	if err != nil {
		return nil, err
	}
	constraint := fmt.Sprintf("ClusterId==%d && ProcId==%d", clusterID, procID)
	jobs, err := p.fetch(ctx, constraint, condorLookupProjection)
	if err != nil {
		return nil, err
	}
	return uniqueJob(jobs, fmt.Sprintf("%d.%d", clusterID, procID))
}

func (p *SlurmCLIProvider) LookupJob(ctx context.Context, q Query) (*Job, error) {
	jobs, err := p.runSqueue(ctx, []string{"-j", q.JobID})
	if err != nil {
		return nil, err
	}
	return uniqueJob(jobs, q.JobID)
}

func (p *SlurmRestdProvider) LookupJob(ctx context.Context, q Query) (*Job, error) {
	raws, err := p.getJobs(ctx,
		fmt.Sprintf("%s/slurm/%s/job/%s", p.baseURL, p.apiVersion, url.PathEscape(q.JobID)))
	if errors.Is(err, errSlurmJobNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return uniqueJob(mapSlurmJobs(raws), q.JobID)
}
