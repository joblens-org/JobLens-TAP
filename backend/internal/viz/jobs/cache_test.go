package jobs

// cache_test.go 移植 test_job_query_service.py 的 JobQueryCache 断言，并新增
// VisibilityCache 的正/负 TTL、容量淘汰与单飞合并断言（源 job_service.py 用例）。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
)

// ---- JobQueryCache ----

func TestCacheHitWithinTTL(t *testing.T) {
	cache := NewJobQueryCache(100)
	cache.Set("k", []map[string]any{job(nil)}, false)
	got, ok := cache.Get("k")
	if !ok || got == nil || len(got.Jobs) != 1 {
		t.Fatalf("got=%+v ok=%v", got, ok)
	}
}

func TestCacheMissAfterTTLDisabled(t *testing.T) {
	cache := NewJobQueryCache(0)
	cache.Set("k", []map[string]any{job(nil)}, false)
	if _, ok := cache.Get("k"); ok {
		t.Fatal("ttl<=0 应禁用缓存")
	}
}

func TestCacheExpiresAtTTL(t *testing.T) {
	cache := NewJobQueryCache(100)
	now := time.Unix(1_000_000, 0)
	cache.now = func() time.Time { return now }
	cache.Set("k", []map[string]any{job(nil)}, false)
	if _, ok := cache.Get("k"); !ok {
		t.Fatal("TTL 内应命中")
	}
	now = now.Add(100 * time.Second) // 对齐 Python elapsed >= ttl
	if _, ok := cache.Get("k"); ok {
		t.Fatal("到达 TTL 应过期")
	}
}

func TestCacheInvalidate(t *testing.T) {
	cache := NewJobQueryCache(100)
	cache.Set("k", []map[string]any{job(nil)}, false)
	cache.Invalidate("k")
	if _, ok := cache.Get("k"); ok {
		t.Fatal("invalidate 后应未命中")
	}
}

func TestCacheKeyIncludesPartial(t *testing.T) {
	cache := NewJobQueryCache(100)
	cache.Set("k", []map[string]any{job(nil)}, true)
	got, ok := cache.Get("k")
	if !ok || !got.Partial {
		t.Fatalf("got=%+v ok=%v", got, ok)
	}
}

// ---- VisibilityCache ----

func TestVisibilityPositiveResultCachedWithinTTL(t *testing.T) {
	cache := NewVisibilityCache(100)
	var calls int32
	loader := func(context.Context) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return true, nil
	}
	for i := 0; i < 3; i++ {
		ok, err := cache.Lookup(context.Background(), "k", loader)
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestVisibilityNegativeResultNotCachedBeyondTTL(t *testing.T) {
	cache := NewVisibilityCacheWithOptions(30, 0, 1024)
	var calls int32
	loader := func(context.Context) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return false, nil
	}
	for i := 0; i < 2; i++ {
		ok, err := cache.Lookup(context.Background(), "k", loader)
		if err != nil || ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestVisibilityNegativeResultCachedWithinTTL(t *testing.T) {
	cache := NewVisibilityCacheWithOptions(30, 2*time.Second, 1024)
	var calls int32
	loader := func(context.Context) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return false, nil
	}
	for i := 0; i < 3; i++ {
		_, _ = cache.Lookup(context.Background(), "k", loader)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls=%d want 1", got)
	}
}

func TestVisibilityKeyIsolation(t *testing.T) {
	cache := NewVisibilityCache(100)
	var calls int32
	loader := func(context.Context) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return true, nil
	}
	_, _ = cache.Lookup(context.Background(), "a", loader)
	_, _ = cache.Lookup(context.Background(), "b", loader)
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls=%d want 2", got)
	}
}

func TestVisibilityEvictsOldestWhenBounded(t *testing.T) {
	cache := NewVisibilityCacheWithOptions(100, 2*time.Second, 2)
	loader := func(context.Context) (bool, error) { return true, nil }
	for _, key := range []string{"k1", "k2", "k3"} {
		if _, err := cache.Lookup(context.Background(), key, loader); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := cache.get("k1", cache.now()); ok {
		t.Fatal("最旧条目 k1 应被淘汰")
	}
	if _, ok := cache.get("k3", cache.now()); !ok {
		t.Fatal("最新条目 k3 应保留")
	}
}

func TestVisibilityErrorPropagatesAndNotCached(t *testing.T) {
	cache := NewVisibilityCache(100)
	sentinel := context.Canceled
	var calls int32
	loader := func(context.Context) (bool, error) {
		atomic.AddInt32(&calls, 1)
		return false, sentinel
	}
	if _, err := cache.Lookup(context.Background(), "k", loader); err != sentinel {
		t.Fatalf("err=%v", err)
	}
	if _, err := cache.Lookup(context.Background(), "k", loader); err != sentinel {
		t.Fatalf("err=%v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("失败不应缓存：calls=%d want 2", got)
	}
}

func TestVisibilitySingleFlightCoalescesConcurrentMisses(t *testing.T) {
	cache := NewVisibilityCache(100)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls int32

	loader := func(context.Context) (bool, error) {
		atomic.AddInt32(&calls, 1)
		close(started)
		<-release
		return true, nil
	}

	const n = 5
	var (
		ready   sync.WaitGroup
		results = make([]bool, n)
		errs    = make([]error, n)
		start   = make(chan struct{})
		done    sync.WaitGroup
	)
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start // 全部就绪后同时冲入，最大化并发
			results[i], errs[i] = cache.Lookup(context.Background(), "k", loader)
		}(i)
	}
	ready.Wait()
	close(start)
	<-started
	// 给其余 goroutine 落入 pending 的机会（单飞合并的关键窗口）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cache.mu.Lock()
		n := len(cache.pending)
		cache.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	done.Wait()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("单飞应只调用 1 次：calls=%d", got)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil || !results[i] {
			t.Fatalf("i=%d ok=%v err=%v", i, results[i], errs[i])
		}
	}
}

func TestVisibilityClearResets(t *testing.T) {
	cache := NewVisibilityCache(100)
	if _, err := cache.Lookup(context.Background(), "k", func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	cache.Clear()
	if _, ok := cache.get("k", cache.now()); ok {
		t.Fatal("Clear 后应未命中")
	}
}

// ---- JobLookupCache ----

func TestLookupCachePositiveHitWithinTTL(t *testing.T) {
	cache := NewJobLookupCache(30)
	now := time.Unix(1_000_000, 0)
	cache.now = func() time.Time { return now }
	want := &scheduler.Job{JobID: "1.0", Owner: "alice"}
	cache.Set("c|tag|1.0", want)
	got, ok := cache.Get("c|tag|1.0")
	if !ok || got != want {
		t.Fatalf("got=%+v ok=%v", got, ok)
	}
	now = now.Add(30 * time.Second)
	if _, ok := cache.Get("c|tag|1.0"); ok {
		t.Fatal("到达正 TTL 应过期")
	}
}

func TestLookupCacheNegativeMatchesPositiveTTL(t *testing.T) {
	cache := NewJobLookupCache(30)
	now := time.Unix(1_000_000, 0)
	cache.now = func() time.Time { return now }
	cache.Set("c|tag|1.0", nil)
	if _, ok := cache.Get("c|tag|1.0"); !ok {
		t.Fatal("负结果在正 TTL 内应命中（含 job=nil 与未命中的区分）")
	}
	now = now.Add(30 * time.Second)
	if _, ok := cache.Get("c|tag|1.0"); ok {
		t.Fatal("对称 TTL 到期应过期")
	}
}

func TestLookupCacheDisabledWhenTTLNonPositive(t *testing.T) {
	cache := NewJobLookupCache(0)
	cache.Set("c|tag|1.0", &scheduler.Job{JobID: "1.0"})
	if _, ok := cache.Get("c|tag|1.0"); ok {
		t.Fatal("ttl<=0 应禁用缓存")
	}
}

func TestLookupCacheKeyIsolation(t *testing.T) {
	cache := NewJobLookupCache(30)
	cache.Set("c1|tag|1.0", &scheduler.Job{JobID: "1.0"})
	if _, ok := cache.Get("c2|tag|1.0"); ok {
		t.Fatal("不同集群/ tag 的 key 不应互相命中")
	}
}

// ---- AuthorizeJob 探测并行化与 grant 写入去重 ----

// TestGrantSaveDedupWindow：窗口内同 owner/submitted 跳过落库；
// owner 变化或窗口过期恢复落库。
func TestGrantSaveDedupWindow(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.VisibilityCacheTTL = 30
	svc := NewService(cfg, nil, nil)
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	key := store.JobGrantKey{ClusterName: "c", Tag: "a", JobID: "1.0"}
	grant := &store.JobOwnershipGrant{JobGrantKey: key, Owner: "alice", SubmittedAt: now.Add(-time.Hour)}
	other := &store.JobOwnershipGrant{JobGrantKey: key, Owner: "bob", SubmittedAt: grant.SubmittedAt}

	if !svc.shouldSaveGrant(key, grant, now) {
		t.Fatal("首次应落库")
	}
	svc.rememberGrantSave(key, grant, now)
	if svc.shouldSaveGrant(key, grant, now.Add(5*time.Second)) {
		t.Fatal("窗口内同 owner/submitted 应跳过")
	}
	if !svc.shouldSaveGrant(key, other, now.Add(6*time.Second)) {
		t.Fatal("owner 变化应落库")
	}
	if !svc.shouldSaveGrant(key, grant, now.Add(20*time.Second)) {
		t.Fatal("去重窗口过期应落库")
	}
}

// TestAuthorizeJobSkipsRedundantGrantSave：端到端验证活跃作业重复轮询不再
// 反复推进 VerifiedUntil 落库（去重窗口内），窗口过期后恢复推进。
func TestAuthorizeJobSkipsRedundantGrantSave(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.VisibilityCacheTTL = 30
	svc := NewService(cfg, nil, openTestStore(t))
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	svc.ResolveFunc = func(string) (*ResolvedCluster, error) {
		return &ResolvedCluster{Name: "canonical", Type: "condor", Tags: []string{"a"}, Meta: &model.ClusterMeta{Name: "canonical", Type: "condor", Tags: []string{"a"}}}, nil
	}
	svc.LookupJobFunc = func(context.Context, *ResolvedCluster, string, string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: "1.0", Owner: "alice", QueueTime: "2026-10-27T09:00:00Z"}, nil
	}
	req := JobAccessRequest{ClusterName: "canonical", Username: "alice", JobID: "1.0", Groups: []string{"ga"}}
	key := store.JobGrantKey{ClusterName: "canonical", Tag: "a", JobID: "1.0"}
	readVerifiedUntil := func() time.Time {
		t.Helper()
		saved, err := svc.store.GetJobOwnershipGrant(context.Background(), key)
		if err != nil || saved == nil {
			t.Fatalf("saved=%+v err=%v", saved, err)
		}
		return saved.VerifiedUntil
	}

	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := readVerifiedUntil(); !got.Equal(now) {
		t.Fatalf("首次落库 VerifiedUntil=%s want %s", got, now)
	}

	// 去重窗口（15s）内重复轮询：不再落库，VerifiedUntil 停在首次观测。
	now = now.Add(5 * time.Second)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := readVerifiedUntil(); !got.Equal(time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("窗口内不应推进落库：VerifiedUntil=%s", got)
	}

	// 窗口过期后恢复推进。
	now = now.Add(15 * time.Second)
	if _, err := svc.AuthorizeJob(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := readVerifiedUntil(); !got.Equal(now) {
		t.Fatalf("窗口过期应恢复推进：VerifiedUntil=%s want %s", got, now)
	}
}
