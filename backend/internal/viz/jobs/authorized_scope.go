package jobs

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/joblens/tap/internal/scheduler"
)

var ErrJobNotVisible = errors.New("job not visible")
var ErrInvalidJobWindow = errors.New("invalid authorized job window")

// 上游/配置异常与「作业不存在」必须区分：前者不能返回 J01，否则依赖故障会被
// 伪装成合法的“作业已删除”，前端也无法提示重试。
var ErrSchedulerUnavailable = errors.New("scheduler temporarily unavailable")
var ErrNoSchedulerTags = errors.New("no scheduler tags configured")
var ErrInvalidJobEvidence = errors.New("invalid scheduler job evidence")

type JobAccessRequest struct {
	ClusterName string
	Username    string
	JobID       string
	Groups      []string
	LiveOnly    bool
	// IsAdmin 允许跨属主授权（管理员快照）：tag 取集群全量，live 与可信
	// grant 的属主不匹配时放行；窗口仍以真实属主的 grant 为准。
	IsAdmin bool
}

type JobTimeBounds struct {
	SubmittedAt   time.Time
	VerifiedUntil time.Time
}

type AuthorizedJobScope struct {
	attempt    scheduler.CondorAttempt
	username   string
	jobID      string
	cluster    ResolvedCluster
	tags       []string
	bounds     map[string]JobTimeBounds
	jobs       []map[string]any
	owners     []string
	historical bool
}

func (s *AuthorizedJobScope) Username() string                    { return s.username }
func (s *AuthorizedJobScope) JobID() string                       { return s.jobID }
func (s *AuthorizedJobScope) ClusterName() string                 { return s.cluster.Name }
func (s *AuthorizedJobScope) Tags() []string                      { return slices.Clone(s.tags) }
func (s *AuthorizedJobScope) Owners() []string                    { return slices.Clone(s.owners) }
func (s *AuthorizedJobScope) Historical() bool                    { return s.historical }
func (s *AuthorizedJobScope) TagBounds() map[string]JobTimeBounds { return maps.Clone(s.bounds) }
func (s *AuthorizedJobScope) ResolvedCluster() *ResolvedCluster {
	rc := s.cluster
	rc.Tags = s.Tags()
	return &rc
}
func (s *AuthorizedJobScope) ClusterRefs() []string {
	refs := make([]string, 0, len(s.tags))
	for _, tag := range s.tags {
		ref := s.ClusterName()
		if tag != "" {
			ref += ":" + tag
		}
		refs = append(refs, ref)
	}
	return refs
}
func (s *AuthorizedJobScope) Jobs() []map[string]any {
	out := make([]map[string]any, len(s.jobs))
	for i, job := range s.jobs {
		out[i] = maps.Clone(job)
	}
	return out
}

// Bounds 是展示用包络；多 tag 查询须使用各 TagBounds 或 ClampWindow 的交集。
func (s *AuthorizedJobScope) Bounds() (time.Time, time.Time) {
	var from, to time.Time
	for _, bound := range s.bounds {
		if from.IsZero() || bound.SubmittedAt.Before(from) {
			from = bound.SubmittedAt
		}
		if bound.VerifiedUntil.After(to) {
			to = bound.VerifiedUntil
		}
	}
	return from, to
}

// ClampWindow 取各 tag 生命周期的交集，避免同 ID 不同实例的窗口交叉泄露。
func (s *AuthorizedJobScope) ClampWindow(from, to string) (string, string, error) {
	var lower, upper time.Time
	for _, bound := range s.bounds {
		if bound.SubmittedAt.After(lower) {
			lower = bound.SubmittedAt
		}
		if upper.IsZero() || bound.VerifiedUntil.Before(upper) {
			upper = bound.VerifiedUntil
		}
	}
	if from != "" {
		parsed, err := parseJobTime(from)
		if err != nil {
			return "", "", fmt.Errorf("%w: %v", ErrInvalidJobWindow, err)
		}
		if parsed.After(lower) {
			lower = parsed
		}
	}
	if to != "" {
		parsed, err := parseJobTime(to)
		if err != nil {
			return "", "", fmt.Errorf("%w: %v", ErrInvalidJobWindow, err)
		}
		if parsed.Before(upper) {
			upper = parsed
		}
	}
	if lower.IsZero() || upper.IsZero() || lower.After(upper) {
		return "", "", ErrInvalidJobWindow
	}
	return lower.UTC().Format(time.RFC3339Nano), upper.UTC().Format(time.RFC3339Nano), nil
}

func parseJobTime(value string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed, nil
	}
	return time.ParseInLocation("2006-01-02 15:04:05", value, time.FixedZone("Asia/Shanghai", 8*3600))
}
