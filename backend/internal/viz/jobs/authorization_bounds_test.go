package jobs

import (
	"context"
	"errors"
	"testing"

	"github.com/joblens/tap/internal/scheduler"
)

func TestAuthorizeJobWindowsKeepTagInstancesSeparate(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	live["b"] = &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-09-20T11:00:00Z"}
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	lower, upper := scope.Bounds()
	if lower.UTC().Format("15:04") != "10:00" || upper.UTC().Format("15:04") != "12:00" {
		t.Fatalf("bounds=%v %v", lower, upper)
	}
	from, to, err := scope.ClampWindow("2026-09-20T09:00:00Z", "2026-09-20T13:00:00Z")
	if err != nil || from != "2026-09-20T11:00:00Z" || to != "2026-09-20T12:00:00Z" {
		t.Fatalf("window=%s %s err=%v", from, to, err)
	}
	bounds := scope.TagBounds()
	delete(bounds, "a")
	if len(scope.TagBounds()) != 2 {
		t.Fatal("bounds 被外部修改")
	}
	if _, _, err := scope.ClampWindow("2026-09-21T00:00:00Z", ""); !errors.Is(err, ErrInvalidJobWindow) {
		t.Fatalf("err=%v", err)
	}
}

func TestAuthorizeJobNewSubmissionReplacesOldInstance(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	live["a"] = &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-09-20T11:30:00Z"}
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	delete(live, "a")
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	from, _, err := scope.ClampWindow("", "")
	if err != nil || from != "2026-09-20T11:30:00Z" {
		t.Fatalf("from=%s err=%v", from, err)
	}
}

func TestAuthorizeJobMismatchedIDAndMissingSubmissionDeny(t *testing.T) {
	for _, job := range []*scheduler.Job{{JobID: "2.0", Owner: "alice", QueueTime: "2026-09-20T10:00:00Z"}, {JobID: "1.0", Owner: "alice"}} {
		svc, req, live := authorizationFixture(t)
		live["a"] = job
		if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
			t.Fatalf("err=%v", err)
		}
	}
}

func TestAuthorizeJobStoreFailurePropagates(t *testing.T) {
	svc, req, _ := authorizationFixture(t)
	if err := svc.store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AuthorizeJob(context.Background(), req); err == nil || errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("err=%v", err)
	}
}
