package jobs

// cache.go 进程内缓存：JobQueryCache（查询结果 TTL）与 VisibilityCache
// （作业可见性正/负 TTL + 单飞）。移植权威：legacy/backend/services/job_query.py。

import (
	"context"
	"sync"
	"time"

	"github.com/joblens/tap/internal/scheduler"
)

// CachedQuery 是 JobQueryCache 缓存的值：汇聚后的全量作业列表 + partial 标记。
type CachedQuery struct {
	Jobs    []map[string]any
	Partial bool
}

type jobQueryEntry struct {
	jobs    []map[string]any
	partial bool
	ts      time.Time
}

// JobQueryCache 对齐 Python JobQueryCache：进程内 TTL 缓存汇聚后的全量作业列表。
// ttlSeconds <= 0 时禁用（Python 中 elapsed >= 0 恒过期）。now 为时间接缝（测试注入）。
type JobQueryCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]jobQueryEntry
	now     func() time.Time
}

// NewJobQueryCache 构造 TTL 缓存；ttlSeconds <= 0 表示禁用。
func NewJobQueryCache(ttlSeconds int) *JobQueryCache {
	return &JobQueryCache{
		ttl:     time.Duration(ttlSeconds) * time.Second,
		entries: make(map[string]jobQueryEntry),
		now:     time.Now,
	}
}

// Get 取缓存；未命中/过期（惰性删除）返回 (nil, false)。
func (c *JobQueryCache) Get(key string) (*CachedQuery, bool) {
	if c.ttl <= 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if c.now().Sub(entry.ts) >= c.ttl {
		delete(c.entries, key) // 过期惰性删除
		return nil, false
	}
	return &CachedQuery{Jobs: entry.jobs, Partial: entry.partial}, true
}

// Set 写入缓存（对齐 Python set：无条件记录 ts，过期判定只在 Get）。
func (c *JobQueryCache) Set(key string, jobs []map[string]any, partial bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = jobQueryEntry{jobs: jobs, partial: partial, ts: c.now()}
}

// Invalidate 删除指定 key。
func (c *JobQueryCache) Invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// visibilityEntry 是单条可见性缓存（值 + 过期时刻）。
type visibilityEntry struct {
	value     bool
	expiresAt time.Time
}

// pendingLookup 是单飞槽位：同一 key 的并发未命中合并为一次 loader 调用。
type pendingLookup struct {
	done  chan struct{}
	value bool
	err   error
}

// 默认值对齐 Python VisibilityCache 的 negative_ttl_seconds=2.0 / max_entries=1024。
const (
	defaultNegativeVisibilityTTL = 2 * time.Second
	defaultVisibilityMaxEntries  = 1024
)

// VisibilityCache 对齐 Python VisibilityCache：作业可见性正结果缓存 + 并发单飞。
//
//   - 正结果（调度器报告存在）缓存 positiveTTL；
//   - 负结果缓存 negativeTTL（默认 2s），避免刚提交、尚未被调度器索引到的作业被隐藏；
//   - 单飞：同 key 并发未命中合并为一次上游调用；
//   - 容量上限：超限时按插入顺序淘汰最旧条目（Python dict 保序惰性淘汰）。
type VisibilityCache struct {
	mu          sync.Mutex
	positiveTTL time.Duration
	negativeTTL time.Duration
	maxEntries  int
	store       map[string]visibilityEntry
	order       []string // 插入顺序（覆盖已有 key 不改变位置，与 dict 语义一致）
	pending     map[string]*pendingLookup
	now         func() time.Time
}

// NewVisibilityCache 以默认负 TTL（2s）与容量（1024）构造。
func NewVisibilityCache(positiveTTLSeconds int) *VisibilityCache {
	return NewVisibilityCacheWithOptions(positiveTTLSeconds, defaultNegativeVisibilityTTL, defaultVisibilityMaxEntries)
}

// NewVisibilityCacheWithOptions 显式指定负 TTL 与容量（测试与特殊配置用）。
func NewVisibilityCacheWithOptions(positiveTTLSeconds int, negativeTTL time.Duration, maxEntries int) *VisibilityCache {
	return &VisibilityCache{
		positiveTTL: time.Duration(positiveTTLSeconds) * time.Second,
		negativeTTL: negativeTTL,
		maxEntries:  maxEntries,
		store:       make(map[string]visibilityEntry),
		pending:     make(map[string]*pendingLookup),
		now:         time.Now,
	}
}

// Clear 清空缓存与单飞槽位（测试用，对齐 Python clear）。
func (c *VisibilityCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store = make(map[string]visibilityEntry)
	c.order = nil
	c.pending = make(map[string]*pendingLookup)
}

// get 读缓存（调用方须持锁）：now >= expiresAt 视为过期并惰性删除。
func (c *VisibilityCache) get(key string, now time.Time) (bool, bool) {
	entry, ok := c.store[key]
	if !ok {
		return false, false
	}
	if !now.Before(entry.expiresAt) {
		c.removeLocked(key)
		return false, false
	}
	return entry.value, true
}

// set 写缓存（调用方须持锁）：按正/负 TTL 计算过期；ttl<=0 不缓存；
// 容量超限时淘汰最旧插入条目。
func (c *VisibilityCache) set(key string, value bool, now time.Time) {
	ttl := c.positiveTTL
	if !value {
		ttl = c.negativeTTL
	}
	if ttl <= 0 {
		return
	}
	if _, exists := c.store[key]; !exists {
		if c.maxEntries > 0 && len(c.store) >= c.maxEntries {
			oldest := c.order[0]
			c.order = c.order[1:]
			delete(c.store, oldest)
		}
		c.order = append(c.order, key)
	}
	c.store[key] = visibilityEntry{value: value, expiresAt: now.Add(ttl)}
}

// removeLocked 删除条目并从插入序中移除（保持 order 与 store 一致）。
func (c *VisibilityCache) removeLocked(key string) {
	delete(c.store, key)
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

// Lookup 对齐 Python VisibilityCache.lookup：返回 key 的可见性；未命中时用 loader
// 拉取并按结果 TTL 缓存；同 key 的并发未命中合并为一次调用，异常原样向等待者重抛。
func (c *VisibilityCache) Lookup(ctx context.Context, key string, loader func(context.Context) (bool, error)) (bool, error) {
	c.mu.Lock()
	if value, ok := c.get(key, c.now()); ok {
		c.mu.Unlock()
		return value, nil
	}
	if pending, ok := c.pending[key]; ok {
		c.mu.Unlock()
		select {
		case <-pending.done:
			return pending.value, pending.err
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	pending := &pendingLookup{done: make(chan struct{})}
	c.pending[key] = pending
	c.mu.Unlock()

	value, err := loader(ctx)

	c.mu.Lock()
	if err == nil {
		c.set(key, value, c.now())
	}
	pending.value = value
	pending.err = err
	delete(c.pending, key)
	close(pending.done)
	c.mu.Unlock()
	return value, err
}

// lookupEntry 是单条调度器权威查询缓存：job 为 nil 表示「调度器确认不存在」（负缓存）。
type lookupEntry struct {
	job       *scheduler.Job
	expiresAt time.Time
}

// JobLookupCache 进程内 TTL 缓存：AuthorizeJob 的 per-tag LookupJob 结果。
//
//   - 正结果（调度器报告作业存在）缓存 positiveTTL（取 VisibilityCacheTTL，默认 30s）：
//     joblist 每 30s 静默刷新整页作业时，同一作业的调度器探测直接命中，不再逐次打上游；
//   - 负结果（调度器确认不存在）与正结果同 TTL：探测语义是「该 jobID 是否在此
//     schedd」，作业实例不会迁移 schedd，负结果翻转仅发生在跨 schedd 撞号（罕见）。
//     若沿用秒级负 TTL，「1 个 tag 命中、其余 tag 未命中」的多 schedd 集群会在每次
//     刷新时对全部未命中 tag 重新串行探测，成为授权热路径的主导成本；对称缓存的
//     最坏影响是刚提交作业的可见延迟与正缓存同阶（≤30s，前端下轮刷新自愈）；
//   - 上游错误不缓存：调度器暂时不可用不得在 TTL 内被固化为不可见；
//   - positiveTTLSeconds <= 0 时禁用（测试与特殊配置）。
//
// 不做单飞合并：joblist 的状态查询已收敛为单条批量请求，批内作业天然去重，
// 剩余的并发未命中重叠极小，重复一次探测的代价低于单飞槽位的复杂度。
type JobLookupCache struct {
	mu       sync.Mutex
	positive time.Duration
	negative time.Duration
	entries  map[string]lookupEntry
	now      func() time.Time
}

// NewJobLookupCache 构造；positiveTTLSeconds <= 0 表示禁用（负结果对称同 TTL）。
func NewJobLookupCache(positiveTTLSeconds int) *JobLookupCache {
	ttl := time.Duration(positiveTTLSeconds) * time.Second
	return &JobLookupCache{
		positive: ttl,
		negative: ttl,
		entries:  make(map[string]lookupEntry),
		now:      time.Now,
	}
}

// Get 取缓存；未命中/过期（惰性删除）返回 (nil, false)。
func (c *JobLookupCache) Get(key string) (*scheduler.Job, bool) {
	if c.positive <= 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !c.now().Before(entry.expiresAt) {
		delete(c.entries, key)
		return nil, false
	}
	return entry.job, true
}

// Set 写缓存：job 非 nil 按正 TTL，nil 按负 TTL；TTL 禁用时为空操作。
func (c *JobLookupCache) Set(key string, job *scheduler.Job) {
	if c.positive <= 0 {
		return
	}
	ttl := c.positive
	if job == nil {
		ttl = c.negative
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = lookupEntry{job: job, expiresAt: c.now().Add(ttl)}
}
