package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

func TestAuthorizeJobBobCannotEraseAliceHistory(t *testing.T) {
	svc, req, live := authorizationFixture(t)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	req.Username = "bob"
	if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, ErrJobNotVisible) {
		t.Fatalf("bob err=%v", err)
	}
	delete(live, "a")
	req.Username = "alice"
	scope, err := svc.AuthorizeJob(context.Background(), req)
	if err != nil || !scope.Historical() {
		t.Fatalf("alice history err=%v", err)
	}
}

func TestAuthorizeJobInvalidEvidencePreservesGrant(t *testing.T) {
	cases := []struct {
		job  *scheduler.Job
		want error
	}{
		// jobId 不一致 / 缺失 owner：明确不属于该作业 → 不可见。
		{&scheduler.Job{JobID: "other", Owner: "alice"}, ErrJobNotVisible},
		{&scheduler.Job{JobID: "1.0", QueueTime: "2026-09-20T10:00:00Z"}, ErrJobNotVisible},
		// 缺少提交时间：证据异常，不能掩盖成“作业不存在”。
		{&scheduler.Job{JobID: "1.0", Owner: "alice"}, ErrInvalidJobEvidence},
	}
	for _, c := range cases {
		svc, req, live := authorizationFixture(t)
		if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		live["a"] = c.job
		if _, err := svc.AuthorizeJob(context.Background(), req); !errors.Is(err, c.want) {
			t.Fatalf("job=%+v err=%v want=%v", c.job, err, c.want)
		}
		delete(live, "a")
		if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
			t.Fatalf("history err=%v", err)
		}
	}
}

func TestOwnershipGrantReorderedObservationPreservesNewInstance(t *testing.T) {
	st := openTestStore(t)
	key := store.JobGrantKey{ClusterName: "c", Tag: "a", JobID: "1"}
	at := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	current := store.JobOwnershipGrant{JobGrantKey: key, Owner: "bob", SubmittedAt: at.Add(-time.Hour), VerifiedUntil: at.Add(100 * time.Millisecond)}
	if err := st.SaveJobOwnershipGrant(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	older := store.JobOwnershipGrant{JobGrantKey: key, Owner: "alice", SubmittedAt: at.Add(-2 * time.Hour), VerifiedUntil: at}
	if err := st.SaveJobOwnershipGrant(context.Background(), older); !errors.Is(err, store.ErrStaleJobObservation) {
		t.Fatalf("stale err=%v", err)
	}
	got, err := st.GetJobOwnershipGrant(context.Background(), key)
	if err != nil || got.Owner != "bob" || !got.VerifiedUntil.Equal(current.VerifiedUntil) {
		t.Fatalf("grant=%+v err=%v", got, err)
	}
}

func TestAuthorizeJobSlurmGlobalSourceRequiresSingleton(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(string(rune('0'+count)), func(t *testing.T) {
			metas := []model.ClusterMeta{{Name: "first", Type: "slurm", Tags: []string{"a"}, Enabled: true, Extra: map[string]any{"es_url": "http://unused"}}}
			if count == 2 {
				metas = append(metas, model.ClusterMeta{Name: "second", Type: "slurm", Tags: []string{"b"}, Enabled: true, Extra: map[string]any{"es_url": "http://unused"}})
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewEncoder(w).Encode(model.ManagementAPIResponse{Clusters: metas}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			manager := cluster.NewManager(server.URL, time.Hour)
			if err := manager.InitialFetch(context.Background()); err != nil {
				t.Fatal(err)
			}
			svc := NewService(&config.Config{Viz: config.VizConfig{SlurmBackend: "restd"}}, manager, nil)
			calls := 0
			svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
				calls++
				return &scheduler.Job{JobID: "1", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
			}
			_, err := svc.AuthorizeJob(context.Background(), JobAccessRequest{ClusterName: "first", Username: "alice", JobID: "1"})
			if count == 2 {
				if !errors.Is(err, ErrJobNotVisible) || calls != 0 {
					t.Fatalf("ambiguous err=%v calls=%d", err, calls)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAuthorizeJobLateResponseCannotReplaceNewInstance(t *testing.T) {
	svc, req, _ := authorizationFixture(t)
	req.Groups = []string{"ga"}
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		close(started)
		<-release
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-09-20T10:00:00Z"}, nil
	}
	go func() { _, err := svc.AuthorizeJob(context.Background(), req); done <- err }()
	<-started
	key := store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"}
	newer := store.JobOwnershipGrant{JobGrantKey: key, Owner: "bob", SubmittedAt: time.Date(2026, 9, 20, 11, 0, 0, 0, time.UTC), VerifiedUntil: time.Date(2026, 9, 20, 12, 1, 0, 0, time.UTC)}
	err := svc.store.SaveJobOwnershipGrant(context.Background(), newer)
	close(release)
	result := <-done
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(result, ErrJobNotVisible) {
		t.Fatalf("late result=%v", result)
	}
	saved, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
	if err != nil || saved.Owner != "bob" {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
}

func TestAuthorizeJobLateResponseKeepsSameInstanceVisible(t *testing.T) {
	// Given：同一作业实例的较新授权已经落库，较旧请求随后才返回。
	svc, req, _ := authorizationFixture(t)
	req.Groups = []string{"ga"}
	key := store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"}
	submitted := time.Date(2026, 9, 20, 10, 0, 0, 0, time.UTC)
	newer := store.JobOwnershipGrant{
		JobGrantKey: key,
		Owner:       "alice",
		SubmittedAt: submitted,
		VerifiedUntil: time.Date(2026, 9, 20, 12, 0, 0,
			100_000_000, time.UTC),
	}
	if err := svc.store.SaveJobOwnershipGrant(context.Background(), newer); err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC) }
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: submitted.Format(time.RFC3339)}, nil
	}

	// When：旧响应完成授权。
	scope, err := svc.AuthorizeJob(context.Background(), req)

	// Then：同 owner、同提交时间代表同一实例，不应被误判为不可见；grant 保留较新验证时间。
	if err != nil {
		t.Fatalf("same instance should remain visible: %v", err)
	}
	if scope.Historical() || len(scope.Tags()) != 1 || scope.Tags()[0] != "a" {
		t.Fatalf("scope=%+v tags=%v", scope, scope.Tags())
	}
	saved, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil || !saved.VerifiedUntil.Equal(newer.VerifiedUntil) {
		t.Fatalf("saved=%+v", saved)
	}
}
