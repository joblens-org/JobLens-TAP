package jobs

// providers.go 多 schedd / 多 tag 并行编排：按集群映射解析 tag，逐 tag 构造
// scheduler.Provider 并发查询并聚合。移植权威：legacy/backend/schedulers/
// htc_restd_jobs.py（get_user_jobs_multi / job_is_exist_multi）、slurm_restd_jobs.py、
// htc_jobs.py、slurm_jobs.py 的 *_by_cluster 编排语义。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
)

// ResolvedCluster 是集群解析结果（对齐 legacy ClusterConfig 的消费面）。
// Meta 为调度器/ES 元数据，Entry 为 CLUSTER_MAPPINGS 补充配置。
type ResolvedCluster struct {
	Meta        *model.ClusterMeta
	Entry       cluster.MappingEntry
	Name        string
	DisplayName string
	Type        string
	Tags        []string
}

// DisplayName 对齐 scheme.alias or scheme.cluster_name。
func displayName(meta *model.ClusterMeta) string {
	if meta == nil {
		return ""
	}
	if meta.Alias != "" {
		return meta.Alias
	}
	return meta.Name
}

// providerForTag 为单个 tag（condor schedd / slurm cluster）构造 Provider：
// 先经 scheduler.NewProvider 完成 backend 选择，再按具体类型注入 tag/pool/conf。
// 这样 backend 选择/非法类型错误与 Phase 1 的 factory 语义保持一致。
func providerForTag(viz *config.VizConfig, clusterType, tag string, entry cluster.MappingEntry) (scheduler.Provider, error) {
	base, err := scheduler.NewProvider(viz, clusterType)
	if err != nil {
		return nil, err
	}
	switch p := base.(type) {
	case *scheduler.CondorRestdProvider:
		return scheduler.NewCondorRestdProvider(viz.CondorRestdBaseURL, tag, nil).WithPool(entry.Pool), nil
	case *scheduler.CondorCLIProvider:
		return p.WithSchedd(tag).WithPool(entry.Pool), nil
	case *scheduler.SlurmRestdProvider:
		return scheduler.NewSlurmRestdProvider(viz.SlurmRestdBaseURL, viz.SlurmAPIVersion, nil), nil
	case *scheduler.SlurmCLIProvider:
		return p.WithCluster(tag).WithSlurmConf(entry.SlurmConf), nil
	default:
		return nil, fmt.Errorf("unsupported provider type %T for cluster type %q", base, clusterType)
	}
}

// requirePool 对齐 htc_restd_jobs 的 pool 校验：condor + restd 后端缺 pool 时
// 在并发查询前整体报错（Python raise ValueError → 端点 500）。
func requirePool(viz *config.VizConfig, rc *ResolvedCluster, operation string) error {
	if rc.Type != "condor" {
		return nil
	}
	if viz != nil && viz.CondorBackend != "restd" {
		return nil // CLI 后端不强制 pool（对齐 htc_jobs.py）
	}
	if strings.TrimSpace(rc.Entry.Pool) == "" {
		slog.Error("condor restd query rejected: cluster has no pool in CLUSTER_MAPPINGS",
			"cluster", rc.Name, "operation", operation,
			"hint", "management-side cluster rename requires syncing CLUSTER_MAPPINGS to the new name")
		return fmt.Errorf("pool is required for htcondor restd %s query.", operation)
	}
	return nil
}

// scanResult 是单个 tag 的查询结果（jobs 与 error 二选一）。
// err 保留上游原因，供调用方区分「确实不存在」与「没查成」。
type scanResult struct {
	jobs  []map[string]any
	isErr bool
	err   error
}

// queryUserJobsAcrossTags 对齐 *_by_cluster 的 get_user_jobs 编排：
// resolve_tags → 并发逐 tag 查询 → 合并 jobs、任一失败置 partial。
// jobSubmitTime 倒序排序（复刻 get_user_jobs_multi）。
func queryUserJobsAcrossTags(ctx context.Context, viz *config.VizConfig, rc *ResolvedCluster, username string, groups []string) ([]map[string]any, bool, error) {
	if err := requirePool(viz, rc, "cluster"); err != nil {
		return nil, false, err
	}
	tags := cluster.ResolveTags(rc.Meta, rc.Entry, groups)
	results := runParallel(ctx, viz, rc, tags, func(ctx context.Context, provider scheduler.Provider, tag string) scanResult {
		jobs, err := provider.GetUserJobs(ctx, scheduler.Query{Username: username, UserGroups: groups})
		if err != nil {
			return scanResult{isErr: true, err: fmt.Errorf("tag %q: %w", tag, err)}
		}
		raws := make([]map[string]any, 0, len(jobs))
		for _, job := range jobs {
			// 来源 tag 注入（方案 v4.1 Task 1，二选一依据）：选回调注入而非
			// Raw["schedd"] 直读——Raw["schedd"] 仅 condor provider 写入
			//（scheduler/provider.go mapCondorClassad），slurm 的 mapSlurmJob
			// 12 键 Raw 无 schedd，直读会在 slurm 集群静默得到空 tag；回调内的
			// tag 即路由 tag，condor/slurm × restd/CLI 四种 backend 统一成立
			//（Task 0 已核实 condor 的 Raw["schedd"] ≡ 路由 tag，二者同值不冲突）。
			// 下划线前缀避免撞 classad 键；既有消费者不读该键，行为不变。
			job.Raw["_cluster_tag"] = tag
			raws = append(raws, job.Raw)
		}
		return scanResult{jobs: raws}
	})

	allJobs := make([]map[string]any, 0)
	partial := false
	for _, res := range results {
		if res.isErr {
			partial = true
			if res.err != nil {
				slog.Warn("job list tag query failed", "cluster", rc.Name, "user", username, "error", res.err)
			}
			continue
		}
		allJobs = append(allJobs, res.jobs...)
	}
	sort.SliceStable(allJobs, func(i, j int) bool {
		return jobString(allJobs[i], "jobSubmitTime") > jobString(allJobs[j], "jobSubmitTime")
	})
	return allJobs, partial, nil
}

// jobExistsAcrossTags 对齐 *_by_cluster 的 job_is_exist 编排：OR 合并各 tag 结果。
// 任一 tag 命中即存在；若没有命中但有 tag 查询失败，则返回上游异常而不是 false——
// false 会被端点解释成 J01「作业不存在」，从而掩盖依赖故障。
func jobExistsAcrossTags(ctx context.Context, viz *config.VizConfig, rc *ResolvedCluster, username, jobid string, groups []string) (bool, error) {
	if err := requirePool(viz, rc, "job_is_exist"); err != nil {
		return false, err
	}
	tags := cluster.ResolveTags(rc.Meta, rc.Entry, groups)
	results := runParallel(ctx, viz, rc, tags, func(ctx context.Context, provider scheduler.Provider, tag string) scanResult {
		exists, err := provider.JobExists(ctx, scheduler.Query{Username: username, JobID: jobid, UserGroups: groups})
		if err != nil {
			return scanResult{isErr: true, err: fmt.Errorf("tag %q: %w", tag, err)}
		}
		if exists {
			return scanResult{jobs: []map[string]any{{"exists": true}}}
		}
		return scanResult{}
	})
	var lookupErrs []error
	for _, res := range results {
		if !res.isErr && len(res.jobs) > 0 {
			return true, nil
		}
		if res.err != nil {
			lookupErrs = append(lookupErrs, res.err)
		}
	}
	if len(lookupErrs) > 0 {
		return false, fmt.Errorf("%w: %d of %d tags failed: %w", ErrSchedulerUnavailable, len(lookupErrs), len(tags), errors.Join(lookupErrs...))
	}
	return false, nil
}

// findJobsAcrossTags 对齐 job_service.job_exists 的 list[dict] 返回：跨 tag 并行取
// 用户作业并按 jobId 精确匹配，返回命中条目（空结果表示作业不存在）。若没有命中
// 但有 tag 查询失败，返回上游异常而不是空列表（与 jobExistsAcrossTags 同口径）。
func findJobsAcrossTags(ctx context.Context, viz *config.VizConfig, rc *ResolvedCluster, username, jobid string, groups []string) ([]map[string]any, error) {
	if err := requirePool(viz, rc, "job_is_exist"); err != nil {
		return nil, err
	}
	tags := cluster.ResolveTags(rc.Meta, rc.Entry, groups)
	results := runParallel(ctx, viz, rc, tags, func(ctx context.Context, provider scheduler.Provider, tag string) scanResult {
		jobs, err := provider.GetUserJobs(ctx, scheduler.Query{Username: username, UserGroups: groups})
		if err != nil {
			return scanResult{isErr: true, err: fmt.Errorf("tag %q: %w", tag, err)}
		}
		raws := make([]map[string]any, 0, len(jobs))
		for _, job := range jobs {
			if jobString(job.Raw, "jobId") != jobid {
				continue
			}
			raws = append(raws, job.Raw)
		}
		return scanResult{jobs: raws}
	})
	out := make([]map[string]any, 0, 1)
	var lookupErrs []error
	for _, res := range results {
		if res.isErr {
			if res.err != nil {
				lookupErrs = append(lookupErrs, res.err)
			}
			continue
		}
		out = append(out, res.jobs...)
	}
	if len(out) == 0 && len(lookupErrs) > 0 {
		return nil, fmt.Errorf("%w: %d of %d tags failed: %w", ErrSchedulerUnavailable, len(lookupErrs), len(tags), errors.Join(lookupErrs...))
	}
	return out, nil
}

// runParallel 并发对每个 tag 构造 Provider 并执行 fn；返回与 tags 同序的结果。
// 单 tag 的 Provider 构造失败按查询失败处理（partial/不存在），与 Python 在
// query_one 内捕获异常一致。
func runParallel(
	ctx context.Context,
	viz *config.VizConfig,
	rc *ResolvedCluster,
	tags []string,
	fn func(ctx context.Context, provider scheduler.Provider, tag string) scanResult,
) []scanResult {
	results := make([]scanResult, len(tags))
	var wg sync.WaitGroup
	for i, tag := range tags {
		wg.Add(1)
		go func(i int, tag string) {
			defer wg.Done()
			provider, err := providerForTag(viz, rc.Type, tag, rc.Entry)
			if err != nil {
				results[i] = scanResult{isErr: true, err: fmt.Errorf("tag %q provider: %w", tag, err)}
				return
			}
			results[i] = fn(ctx, provider, tag)
		}(i, tag)
	}
	wg.Wait()
	return results
}
