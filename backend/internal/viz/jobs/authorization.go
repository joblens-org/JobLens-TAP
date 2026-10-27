package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

// LookupJobFunc 的 tag 必须绑定实际数据源，不能使用按用户过滤的存在性查询。
type LookupJobFunc func(ctx context.Context, rc *ResolvedCluster, tag, jobID string) (*scheduler.Job, error)

func (s *Service) lookupJob(ctx context.Context, rc *ResolvedCluster, tag, jobID string) (*scheduler.Job, error) {
	if err := requirePool(s.vizConfig(), rc, "authorization"); err != nil {
		return nil, err
	}
	provider, err := providerForTag(s.vizConfig(), rc.Type, tag, rc.Entry)
	if err != nil {
		return nil, err
	}
	lookup, ok := provider.(scheduler.JobLookup)
	if !ok {
		return nil, fmt.Errorf("scheduler does not support authoritative lookup")
	}
	return lookup.LookupJob(ctx, scheduler.Query{JobID: jobID})
}

// cachedLookupJob 走进程内 TTL 缓存的权威查询：正结果（调度器命中）缓存
// VisibilityCacheTTL（默认 30s），负结果（调度器确认不存在）缓存 2s，错误不缓存。
// key 绑定真实集群名 + tag + jobID，避免跨集群/跨 schedd 串扰。
func (s *Service) cachedLookupJob(ctx context.Context, rc *ResolvedCluster, clusterName, tag, jobID string) (*scheduler.Job, error) {
	if s.lookupCache == nil {
		return s.LookupJobFunc(ctx, rc, tag, jobID)
	}
	key := clusterName + "|" + tag + "|" + jobID
	if job, ok := s.lookupCache.Get(key); ok {
		return job, nil
	}
	job, err := s.LookupJobFunc(ctx, rc, tag, jobID)
	if err != nil {
		return job, err
	}
	s.lookupCache.Set(key, job)
	return job, nil
}

func (s *Service) AuthorizeJob(ctx context.Context, req JobAccessRequest) (*AuthorizedJobScope, error) {
	if req.Username == "" || req.JobID == "" {
		return nil, ErrJobNotVisible
	}
	rc, err := s.ResolveCluster(req.ClusterName)
	if err != nil {
		return nil, err
	}
	tags := slices.Clone(rc.Tags)
	name := rc.Name
	if rc.Meta != nil {
		tags = cluster.ResolveTags(rc.Meta, rc.Entry, req.Groups)
		if req.IsAdmin {
			// 管理员跨属主代查：组映射可能不含目标作业所在 schedd，取集群全量 tag。
			tags = slices.Clone(rc.Meta.Tags)
		}
		if rc.Meta.Name != "" {
			name = rc.Meta.Name
		}
	}
	slices.Sort(tags)
	tags = slices.Compact(tags)
	if len(tags) == 0 {
		// 没有可查询的 tag 是配置/元数据问题，不能返回 J01 误导成“作业不存在”。
		return nil, fmt.Errorf("%w: cluster %q", ErrNoSchedulerTags, name)
	}
	if rc.Type == "slurm" && s.vizConfig().SlurmBackend == "restd" && !s.slurmSourceBound(name, tags) {
		return nil, ErrJobNotVisible
	}
	scope := &AuthorizedJobScope{username: req.Username, jobID: req.JobID, cluster: ResolvedCluster{Name: name, DisplayName: rc.DisplayName, Type: rc.Type}, bounds: make(map[string]JobTimeBounds), historical: true}
	// lookupErrs 记录失败的 tag：管理员路径允许个别 schedd 下线时继续尝试其它 tag，
	// 但只要最终没有命中任何作业/grant，就不能断言“作业不存在”（那会变成 J01）。
	lookupErrs := make([]error, 0, len(tags))
	for _, tag := range tags {
		key := store.JobGrantKey{ClusterName: name, Tag: tag, JobID: req.JobID}
		observed := s.now().UTC()
		job, err := s.cachedLookupJob(ctx, rc, name, tag, req.JobID)
		if err != nil {
			// 管理员全量 tag 是"尽力覆盖"语义：个别 schedd 下线时降级跳过，
			// 最坏结果是该 tag 上的作业对管理员不可见（fail-closed 拒绝，不越权）；
			// 普通用户维持整体失败关闭（上游故障不得回退到历史授权）。
			if req.IsAdmin {
				slog.Warn("admin authorization skipped unreachable tag",
					"cluster", name, "tag", tag, "job_id", req.JobID, "error", err)
				lookupErrs = append(lookupErrs, fmt.Errorf("tag %q: %w", tag, err))
				continue
			}
			return nil, fmt.Errorf("%w: authorize job tag %q: %w", ErrSchedulerUnavailable, tag, err)
		}
		var grant *store.JobOwnershipGrant
		if job != nil {
			if job.JobID != req.JobID || job.Owner == "" {
				continue
			}
			submitted, err := parseJobTime(job.QueueTime)
			if err != nil {
				return nil, fmt.Errorf("%w: job %s has invalid queue time %q: %v", ErrInvalidJobEvidence, req.JobID, job.QueueTime, err)
			}
			if submitted.After(observed) {
				// 调度器时间明显超前（时钟漂移/脏数据）属于证据异常，不是“不可见”。
				return nil, fmt.Errorf("%w: job %s queue time %s is after now %s", ErrInvalidJobEvidence, req.JobID, submitted, observed)
			}
			grant = &store.JobOwnershipGrant{JobGrantKey: key, Owner: job.Owner, SubmittedAt: submitted, VerifiedUntil: observed}
			if s.store != nil {
				if err := s.store.SaveJobOwnershipGrant(ctx, *grant); err != nil {
					if errors.Is(err, store.ErrStaleJobObservation) {
						current, currentErr := s.store.GetJobOwnershipGrant(ctx, key)
						if currentErr != nil {
							return nil, currentErr
						}
						if current == nil || current.Owner != grant.Owner || !current.SubmittedAt.Equal(grant.SubmittedAt) {
							return nil, ErrJobNotVisible
						}
						grant = current
					} else {
						return nil, err
					}
				}
			}
			if job.Owner != req.Username {
				if !req.IsAdmin {
					continue
				}
				slog.Info("admin authorized foreign live job",
					"username", req.Username, "cluster", name, "job_id", req.JobID, "owner", job.Owner)
			}
			scope.jobs = append(scope.jobs, job.Raw)
			scope.historical = false
		} else {
			if req.LiveOnly || s.store == nil {
				continue
			}
			grant, err = s.store.GetJobOwnershipGrant(ctx, key)
			if err != nil {
				return nil, err
			}
			if grant == nil {
				continue
			}
			if grant.Owner != req.Username {
				if !req.IsAdmin {
					continue
				}
				slog.Info("admin authorized foreign history job",
					"username", req.Username, "cluster", name, "job_id", req.JobID, "owner", grant.Owner)
			}
			// 实例已被调度器明确确认不存在（≠ 上游失败）。ClusterTag+JobID 在集群内
			// 全局唯一不复用：实例终结后不再产生样本，历史窗口可安全推进到本次确认
			// 时刻，覆盖终结前的尾部样本；同 ID 新实例一旦提交，live 查询会优先命中
			// 并按其提交时间覆盖 grant，迟到观测不得覆盖更新的实例（fail-closed）。
			if observed.After(grant.VerifiedUntil) {
				advanced := *grant
				advanced.VerifiedUntil = observed
				if saveErr := s.store.SaveJobOwnershipGrant(ctx, advanced); saveErr != nil {
					if !errors.Is(saveErr, store.ErrStaleJobObservation) {
						return nil, saveErr
					}
					current, currentErr := s.store.GetJobOwnershipGrant(ctx, key)
					if currentErr != nil {
						return nil, currentErr
					}
					if current == nil || current.Owner != grant.Owner || !current.SubmittedAt.Equal(grant.SubmittedAt) {
						return nil, ErrJobNotVisible
					}
					grant = current
				} else {
					grant = &advanced
				}
			}
		}
		scope.tags = append(scope.tags, tag)
		if !slices.Contains(scope.owners, grant.Owner) {
			scope.owners = append(scope.owners, grant.Owner)
		}
		scope.bounds[tag] = JobTimeBounds{SubmittedAt: grant.SubmittedAt, VerifiedUntil: grant.VerifiedUntil}
	}
	if len(scope.tags) == 0 {
		if len(lookupErrs) > 0 {
			// 只要有一个 tag 没查成，就无法确认作业不存在；返回上游异常，
			// 由端点映射为可重试状态（J07），绝不返回 J01。
			return nil, fmt.Errorf("%w: %d of %d tags failed: %w", ErrSchedulerUnavailable, len(lookupErrs), len(tags), errors.Join(lookupErrs...))
		}
		return nil, ErrJobNotVisible
	}
	return scope, nil
}

// 全局 RESTD 只能绑定唯一启用的 Slurm 集群和 tag；隐藏集群仍共享该源。
func (s *Service) slurmSourceBound(name string, tags []string) bool {
	if len(tags) != 1 || tags[0] == "" {
		return false
	}
	if s.clusters == nil {
		return false
	}
	count := 0
	for _, meta := range s.clusters.EnabledMetas() {
		if meta.Type != "slurm" {
			continue
		}
		count++
		if meta.Name != name || len(meta.Tags) != 1 || meta.Tags[0] != tags[0] {
			return false
		}
	}
	return count == 1
}
