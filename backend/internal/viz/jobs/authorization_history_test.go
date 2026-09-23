package jobs

// authorization_history_test.go 锁定实例终结确认后的历史窗口推进语义：
// 调度器明确确认作业不存在时上界推进到本次确认时刻；非属主、更新实例与
// 上游故障路径都不推进（fail-closed）。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

func TestAuthorizeJobHistoryAdvanceCoversTail(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	delete(live, "a")
	svc.now = func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) }
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// 原上界（09-20T12:00）之外的尾部窗口在终结确认后可读。
	from, to, err := scope.ClampWindow("2026-09-20T13:00:00Z", "2026-09-20T18:00:00Z")
	if err != nil || from != "2026-09-20T13:00:00Z" || to != "2026-09-20T18:00:00Z" {
		t.Fatalf("tail window=%s %s err=%v", from, to, err)
	}
}

func TestAuthorizeJobHistoryAdvanceRejectsForeignUser(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	delete(live, "a")
	key := store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"}
	before, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
	if err != nil || before == nil {
		t.Fatalf("grant=%+v err=%v", before, err)
	}
	svc.now = func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) }
	req.Username = "bob"
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("bob err=%v", err)
	}
	after, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
	if err != nil || after == nil || !after.VerifiedUntil.Equal(before.VerifiedUntil) {
		t.Fatalf("grant changed: before=%+v after=%+v err=%v", before, after, err)
	}
}

func TestAuthorizeJobHistoryAdvanceFailsClosedOnUpstreamError(t *testing.T) {
	svc, req, _ := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	key := store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"}
	before, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
	if err != nil || before == nil {
		t.Fatalf("grant=%+v err=%v", before, err)
	}
	svc.now = func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) }
	upstream := errors.New("scheduler offline")
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		return nil, upstream
	}
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, upstream) {
		t.Fatalf("err=%v", err)
	}
	after, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
	if err != nil || after == nil || !after.VerifiedUntil.Equal(before.VerifiedUntil) {
		t.Fatalf("grant changed: before=%+v after=%+v err=%v", before, after, err)
	}
}

func TestAuthorizeJobHistoryNewInstanceRejectsOldOwner(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	delete(live, "a")
	// 历史确认期间同 ID 新实例（bob）已占据 grant：旧属主不得读取。
	inner := svc.LookupJobFunc
	svc.LookupJobFunc = func(ctx context.Context, rc *ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		if tag == "a" {
			_ = svc.store.SaveJobOwnershipGrant(ctx, store.JobOwnershipGrant{
				JobGrantKey:   store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"},
				Owner:         "bob",
				SubmittedAt:   time.Date(2026, 9, 21, 10, 0, 0, 0, time.UTC),
				VerifiedUntil: time.Date(2026, 9, 21, 11, 0, 0, 0, time.UTC),
			})
		}
		return inner(ctx, rc, tag, id)
	}
	svc.now = func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) }
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("alice err=%v", err)
	}
}
