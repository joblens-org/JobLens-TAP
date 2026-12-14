package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

func authorizationFixture(t *testing.T) (*Service, JobAccessRequest, map[string]*scheduler.Job) {
	t.Helper()
	svc := NewService(nil, nil, openTestStore(t))
	svc.now = func() time.Time { return time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC) }
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: "canonical", Type: "condor", Tags: []string{"a", "b"}, Meta: &model.ClusterMeta{Name: "canonical", Type: "condor", Tags: []string{"a", "b"}}, Entry: cluster.MappingEntry{GroupScheddMap: map[string]string{"ga": "a", "gb": "b"}}}, nil
	}
	live := map[string]*scheduler.Job{"a": {JobID: "1.0", Owner: "alice", QueueTime: "2026-09-20T10:00:00Z", Raw: map[string]any{"jobId": "1.0"}}}
	svc.LookupJobFunc = func(_ context.Context, _ *ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		return live[tag], nil
	}
	return svc, JobAccessRequest{ClusterName: "alias", Username: "alice", JobID: "1.0", Groups: []string{"ga", "gb"}}, live
}

func TestProfileRequiresFreshUniqueRunningCondorJob(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	ctx := context.Background()
	svc.lookupCache = NewJobLookupCache(90)
	live["a"].Status = "RUNNING"
	if _, err := svc.AuthorizeJob(ctx, req); err != nil {
		t.Fatal(err)
	}
	if tag, err := svc.AuthorizeProfileJob(ctx, req); err != nil || tag != "a" {
		t.Fatalf("running job: tag=%q err=%v", tag, err)
	}
	live["b"] = live["a"]
	if _, err := svc.AuthorizeProfileJob(ctx, req); !errors.Is(err, scheduler.ErrAmbiguousJob) {
		t.Fatalf("two live schedds: %v", err)
	}
	delete(live, "a")
	delete(live, "b")
	if _, err := svc.AuthorizeProfileJob(ctx, req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("cache or history used for a disappeared job: %v", err)
	}
	live["a"] = &scheduler.Job{JobID: req.JobID, Owner: req.Username, Status: "HOLDING", QueueTime: "2026-09-20T10:00:00Z"}
	if _, err := svc.AuthorizeProfileJob(ctx, req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("held job: %v", err)
	}
}

func TestAuthorizeJobTrustedHistory(t *testing.T) {
	// 给定：唯一可信来源是一次权威所有权查询。
	svc, req, live := authorizationFixture(t)
	first, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Historical() || first.ClusterName() != "canonical" || !reflect.DeepEqual(first.Tags(), []string{"a"}) {
		t.Fatalf("scope=%+v", first)
	}
	delete(live, "a")
	svc.now = func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) }
	req.Groups = []string{"gb", "ga", "ga"}
	req.ClusterName = "canonical"
	// 当：再次查询已确认不存在的作业。
	history, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// 则：实例终结确认把历史窗口上界推进到本次观测时刻（覆盖尾部样本）。
	from, to, err := history.ClampWindow("", "")
	if err != nil || !history.Historical() || from != "2026-09-20T10:00:00Z" || to != "2026-09-21T12:00:00Z" {
		t.Fatalf("window=%s %s historical=%v err=%v", from, to, history.Historical(), err)
	}
	// 且推进已持久化；LiveOnly（采集触发）仍不接受历史。
	saved, err := svc.store.GetJobOwnershipGrant(context.Background(), store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"})
	if err != nil || saved == nil || !saved.VerifiedUntil.Equal(time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
	req.LiveOnly = true
	if _, err = svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("write err=%v", err)
	}
}

func TestAuthorizeJobForeignOwnerRevokesSavedGrant(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	live["a"] = &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-09-20T11:00:00Z"}
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("foreign err=%v", err)
	}
	delete(live, "a")
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("stale err=%v", err)
	}
}

func TestAuthorizeJobFailsClosed(t *testing.T) {
	svc, req, _ := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	upstream := errors.New("scheduler offline")
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) { return nil, upstream }
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, upstream) {
		t.Fatalf("err=%v", err)
	}
}

func TestAuthorizeJobRecordsNeverGrant(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	delete(live, "a")
	addRecord(t, svc.store, "alice", "1.0", "canonical")
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("err=%v", err)
	}
}

func TestAuthorizeJobTagCollisionAndCopies(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	live["b"] = &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-09-20T11:00:00Z"}
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	scope.Tags()[0] = "b"
	rc := scope.ResolvedCluster()
	if rc.Meta != nil {
		t.Fatal("元数据不可重新拓宽 tag")
	}
	rc.Tags[0] = "b"
	if !reflect.DeepEqual(scope.Tags(), []string{"a"}) || !reflect.DeepEqual(scope.ClusterRefs(), []string{"canonical:a"}) {
		t.Fatalf("tags=%v refs=%v", scope.Tags(), scope.ClusterRefs())
	}
	req.Groups = []string{"gb"}
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("group err=%v", err)
	}
}

func TestAuthorizeJobSlurmRESTDAmbiguity(t *testing.T) {
	svc, req, _ := authorizationFixture(t)
	svc.cfg = &config.Config{Viz: config.VizConfig{SlurmBackend: "restd"}}
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: "slurm", Type: "slurm", Tags: []string{"a", "b"}}, nil
	}
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("err=%v", err)
	}
}

func TestAuthorizeJobAdminSeesForeignLiveJob(t *testing.T) {
	svc, req, _ := authorizationFixture(t)
	// live["a"] 属主为 alice；管理员（非属主）请求应放行。
	req.Username = "ops-admin"
	req.IsAdmin = true
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if scope.Historical() || !reflect.DeepEqual(scope.Tags(), []string{"a"}) {
		t.Fatalf("scope tags=%v historical=%v", scope.Tags(), scope.Historical())
	}
	// 普通用户（非属主）仍不可见。
	req.IsAdmin = false
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("non-admin err=%v", err)
	}
}

func TestAuthorizeJobAdminSeesForeignHistory(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	// alice 以属主身份建立可信 grant。
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	delete(live, "a")
	svc.now = func() time.Time { return time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC) }
	adminReq := req
	adminReq.Username = "ops-admin"
	adminReq.IsAdmin = true
	history, err := svc.AuthorizeJob(context.Background(), adminReq)
	if err != nil {
		t.Fatal(err)
	}
	// 管理员读取他人历史：下界沿用真实属主的可信 grant，终结确认同样推进上界。
	if !history.Historical() {
		t.Fatal("history.Historical() want=true")
	}
	from, to, err := history.ClampWindow("", "")
	if err != nil || from != "2026-09-20T10:00:00Z" || to != "2026-09-22T12:00:00Z" {
		t.Fatalf("window=%s %s err=%v", from, to, err)
	}
	// 普通用户读取他人历史仍不可见。
	adminReq.IsAdmin = false
	if _, err := svc.AuthorizeJob(context.Background(), adminReq); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("non-admin err=%v", err)
	}
}

func TestAuthorizeJobAdminResolvesAllTags(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	// live["b"] 为 bob 的作业；组 ga 只映射 tag a，普通解析看不到 b。
	live["b"] = &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-09-20T11:00:00Z", Raw: map[string]any{"jobId": "1.0"}}
	req.Username = "ops-admin"
	req.IsAdmin = true
	req.Groups = []string{"ga"}
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// 管理员取全量 tag，b 上 bob 的作业同样授权。
	if !reflect.DeepEqual(scope.Tags(), []string{"a", "b"}) {
		t.Fatalf("tags=%v want=[a b]", scope.Tags())
	}
	if len(scope.Jobs()) != 2 {
		t.Fatalf("jobs=%v want=2（a+b 各一条）", scope.Jobs())
	}
}

func TestAuthorizeJobAdminSkipsUnreachableTag(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	live["b"] = &scheduler.Job{JobID: "1.0", Owner: "bob", QueueTime: "2026-09-20T11:00:00Z", Raw: map[string]any{"jobId": "1.0"}}
	inner := svc.LookupJobFunc
	// tag b 的上游（如已下线 schedd）查询失败。
	svc.LookupJobFunc = func(ctx context.Context, rc *ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		if tag == "b" {
			return nil, errors.New("condor restd GET: HTTP 503")
		}
		return inner(ctx, rc, tag, id)
	}
	req.Username = "ops-admin"
	req.IsAdmin = true
	req.Groups = []string{"ga"}
	// 管理员：故障 tag 降级跳过，其余 tag 命中仍可授权。
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(scope.Tags(), []string{"a"}) {
		t.Fatalf("tags=%v want=[a]", scope.Tags())
	}
	// 管理员且全部 tag 失败 → 无法确认作业不存在，返回上游异常（fail-closed，
	// 且不能伪装成 J01）。
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		return nil, errors.New("condor restd GET: HTTP 503")
	}
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrSchedulerUnavailable) {
		t.Fatalf("all-tags-down err=%v want=ErrSchedulerUnavailable", err)
	}
	// 普通用户：单 tag 上游失败仍整体失败关闭（既有契约回归锁定）。
	req.IsAdmin = false
	if _, err := svc.AuthorizeJob(context.Background(), req); err == nil || errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("non-admin err=%v want=upstream error", err)
	}
}
