package jobs

// cache_test.go 移植 test_job_query_service.py 的 JobQueryCache 断言，并新增
// VisibilityCache 的正/负 TTL、容量淘汰与单飞合并断言（源 job_service.py 用例）。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/scheduler"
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

func TestLookupCacheNegativeHitWithinShortTTL(t *testing.T) {
	cache := NewJobLookupCache(30)
	now := time.Unix(1_000_000, 0)
	cache.now = func() time.Time { return now }
	cache.Set("c|tag|1.0", nil)
	if _, ok := cache.Get("c|tag|1.0"); !ok {
		t.Fatal("负结果在 2s 内应命中（含 job=nil 与未命中的区分）")
	}
	now = now.Add(2 * time.Second)
	if _, ok := cache.Get("c|tag|1.0"); ok {
		t.Fatal("到达负 TTL 应过期")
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
