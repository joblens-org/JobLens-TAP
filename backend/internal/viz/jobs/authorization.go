package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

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

// maxConcurrentProbes 限制进程内并发调度器探测总数：批量授权（作业间并行 × tag
// 并行）的瞬时并发上界，保护 RESTD/condor_q 不被单机突发打爆。
const maxConcurrentProbes = 32

// grantSaveEntry 记录最近一次成功落库的 grant：同 owner/submitted 且窗口内跳过重复写。
type grantSaveEntry struct {
	owner     string
	submitted time.Time
	savedAt   time.Time
}

// grantSaveDedupTTL 是 grant 写入去重窗口（探测正缓存 TTL 的一半，缓存禁用时为 0
// 即不去重）。窗口内跳过落库只影响 VerifiedUntil 推进粒度（≤ 窗口长），
// 历史窗口在窗口过期后的下次落库追平。
func (s *Service) grantSaveDedupTTL() time.Duration {
	if s.lookupCache == nil || s.lookupCache.positive <= 0 {
		return 0
	}
	return s.lookupCache.positive / 2
}

// shouldSaveGrant 报告该 grant 是否需要落库：与去重窗口内已落库记录的
// owner/submitted 一致时跳过（重复轮询仅推进 VerifiedUntil，无需每次持久化）。
func (s *Service) shouldSaveGrant(key store.JobGrantKey, grant *store.JobOwnershipGrant, observed time.Time) bool {
	ttl := s.grantSaveDedupTTL()
	if ttl <= 0 || s.grantSaves == nil {
		return true
	}
	k := grantSaveKey(key)
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	entry, ok := s.grantSaves[k]
	return !ok || entry.owner != grant.Owner || !entry.submitted.Equal(grant.SubmittedAt) || observed.Sub(entry.savedAt) >= ttl
}

// rememberGrantSave 记录一次成功落库；容量超限时整体重置（去重仅是写频优化，
// 丢失窗口只造成一次多余写入）。
func (s *Service) rememberGrantSave(key store.JobGrantKey, grant *store.JobOwnershipGrant, observed time.Time) {
	if s.grantSaves == nil {
		return
	}
	const maxGrantSaveEntries = 8192
	k := grantSaveKey(key)
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	if len(s.grantSaves) >= maxGrantSaveEntries {
		s.grantSaves = make(map[string]grantSaveEntry)
	}
	s.grantSaves[k] = grantSaveEntry{owner: grant.Owner, submitted: grant.SubmittedAt, savedAt: observed}
}

// grantSaveKey 归一 grant 写入去重键（与 store 键字段一一对应）。
func grantSaveKey(key store.JobGrantKey) string {
	return key.ClusterName + "|" + key.Tag + "|" + key.JobID
}

// cachedLookupJob 走进程内 TTL 缓存的权威查询：正结果与负结果对称缓存
// VisibilityCacheTTL（默认 30s，见 JobLookupCache），错误不缓存。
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

// recordLiveGrant 校验一次调度器命中证据并落库/推进 grant（含去重窗口与
// stale 观测处理），语义与抽取前的 AuthorizeJob live 分支完全一致：
// 无效/超前的提交时间 → ErrInvalidJobEvidence；写冲突且 owner/submitted 变化
// → ErrJobNotVisible；返回实际生效的 grant（store 缺省时仅构造不落库）。
func (s *Service) recordLiveGrant(ctx context.Context, key store.JobGrantKey, jobID, queueTime, owner string, observed time.Time) (*store.JobOwnershipGrant, error) {
	submitted, err := parseJobTime(queueTime)
	if err != nil {
		return nil, fmt.Errorf("%w: job %s has invalid queue time %q: %v", ErrInvalidJobEvidence, jobID, queueTime, err)
	}
	if submitted.After(observed) {
		// 调度器时间明显超前（时钟漂移/脏数据）属于证据异常，不是“不可见”。
		return nil, fmt.Errorf("%w: job %s queue time %s is after now %s", ErrInvalidJobEvidence, jobID, submitted, observed)
	}
	grant := &store.JobOwnershipGrant{JobGrantKey: key, Owner: owner, SubmittedAt: submitted, VerifiedUntil: observed}
	// 活跃作业的重复轮询会以相同 owner/submitted 反复落库（仅 VerifiedUntil
	// 推进），SQLite 写频从每请求每作业降为每去重窗口每作业；窗口内跳过
	// 落库只影响 VerifiedUntil 推进粒度（≤ 窗口长），历史窗口在下次落库追平。
	if s.store != nil && s.shouldSaveGrant(key, grant, observed) {
		if err := s.store.SaveJobOwnershipGrant(ctx, *grant); err != nil {
			if errors.Is(err, store.ErrStaleJobObservation) {
				current, currentErr := s.store.GetJobOwnershipGrant(ctx, key)
				if currentErr != nil {
					return nil, currentErr
				}
				if current == nil || current.Owner != grant.Owner || !current.SubmittedAt.Equal(grant.SubmittedAt) {
					return nil, ErrJobNotVisible
				}
				return current, nil
			}
			return nil, err
		}
		s.rememberGrantSave(key, grant, observed)
	}
	return grant, nil
}

func (s *Service) AuthorizeJob(ctx context.Context, req JobAccessRequest) (*AuthorizedJobScope, error) {
	return s.authorizeJob(ctx, req, false)
}

// AuthorizeProfileJob 每次开流都查询调度器。仅返回唯一在运行的 Condor 作业的
// schedd；历史可见性、缓存命中和节点上的同号记录都不能代替本次查询。
func (s *Service) AuthorizeProfileJob(ctx context.Context, req JobAccessRequest) (string, error) {
	tag, _, err := s.AuthorizeProfileAttempt(ctx, req)
	return tag, err
}

// AuthorizeProfileAttempt 返回与本次实时归属查询同一条 ClassAd 的尝试见证。
// 旧版中继只使用 tag；委托给 Agent 时必须另行核对非空见证。
func (s *Service) AuthorizeProfileAttempt(ctx context.Context, req JobAccessRequest) (string, scheduler.CondorAttempt, error) {
	req.LiveOnly = true
	scope, err := s.authorizeJob(ctx, req, true)
	if err != nil {
		return "", scheduler.CondorAttempt{}, err
	}
	if len(scope.tags) != 1 {
		return "", scheduler.CondorAttempt{}, scheduler.ErrAmbiguousJob
	}
	if scope.tags[0] == "" {
		return "", scheduler.CondorAttempt{}, ErrJobNotVisible
	}
	return scope.tags[0], scope.attempt, nil
}

func (s *Service) authorizeJob(ctx context.Context, req JobAccessRequest, profile bool) (*AuthorizedJobScope, error) {
	if req.Username == "" || req.JobID == "" {
		return nil, ErrJobNotVisible
	}
	rc, err := s.ResolveCluster(req.ClusterName)
	if err != nil {
		return nil, err
	}
	if profile && rc.Type != "condor" {
		return nil, ErrJobNotVisible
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
	// 先并行探测全部 tag（调度器查询相互独立，是授权时延的大头）；grant 判定与
	// 落库保持串行，保持既有失败降级、窗口交叉与去重语义。probeSem 限制进程内
	// 并发探测总数，避免批量授权瞬间打爆 RESTD/condor_q。
	type tagProbe struct {
		job *scheduler.Job
		err error
	}
	probes := make([]tagProbe, len(tags))
	var probeWg sync.WaitGroup
	for i, tag := range tags {
		probeWg.Add(1)
		go func(i int, tag string) {
			defer probeWg.Done()
			if s.probeSem != nil {
				s.probeSem <- struct{}{}
				defer func() { <-s.probeSem }()
			}
			var job *scheduler.Job
			var err error
			if profile {
				job, err = s.LookupJobFunc(ctx, rc, tag, req.JobID)
			} else {
				job, err = s.cachedLookupJob(ctx, rc, name, tag, req.JobID)
			}
			probes[i] = tagProbe{job: job, err: err}
		}(i, tag)
	}
	probeWg.Wait()

	// lookupErrs 记录失败的 tag：管理员路径允许个别 schedd 下线时继续尝试其它 tag，
	// 但只要最终没有命中任何作业/grant，就不能断言“作业不存在”（那会变成 J01）。
	lookupErrs := make([]error, 0, len(tags))
	for i, tag := range tags {
		key := store.JobGrantKey{ClusterName: name, Tag: tag, JobID: req.JobID}
		observed := s.now().UTC()
		job, err := probes[i].job, probes[i].err
		if err != nil {
			// 管理员全量 tag 是"尽力覆盖"语义：个别 schedd 下线时降级跳过，
			// 最坏结果是该 tag 上的作业对管理员不可见（fail-closed 拒绝，不越权）；
			// 普通用户维持整体失败关闭（上游故障不得回退到历史授权）。
			if req.IsAdmin && !profile {
				slog.Warn("admin authorization skipped unreachable tag",
					"cluster", name, "tag", tag, "job_id", req.JobID, "error", err)
				lookupErrs = append(lookupErrs, fmt.Errorf("tag %q: %w", tag, err))
				continue
			}
			return nil, fmt.Errorf("%w: authorize job tag %q: %w", ErrSchedulerUnavailable, tag, err)
		}
		var grant *store.JobOwnershipGrant
		if job != nil {
			if job.JobID != req.JobID || job.Owner == "" || (profile && job.Status != "RUNNING") {
				continue
			}
			grant, err = s.recordLiveGrant(ctx, key, req.JobID, job.QueueTime, job.Owner, observed)
			if err != nil {
				return nil, err
			}
			if job.Owner != req.Username {
				if !req.IsAdmin {
					continue
				}
				slog.Info("admin authorized foreign live job",
					"username", req.Username, "cluster", name, "job_id", req.JobID, "owner", job.Owner)
			}
			scope.attempt = job.Attempt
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
