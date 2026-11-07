package vizapi

// services_cache.go query_services 的 registry 转发缓存：
//   - 短 TTL 进程内缓存：joblist 每客户端 30s 轮询 + 多客户端并发时共享同一条目，
//     不再把每次轮询原样放大到 registry；
//   - stale-while-error：registry 单次故障时回退最近一次成功列表（记 warn），
//     「哪些节点可采集」的健康门不因一次抖动全灭；从未成功过才维持旧 500 形态。
//     节点宕机的感知延迟上界 = TTL + registry 自身检测周期，与健康门用途相称。

import (
	"sync"
	"time"
)

// registryServicesCacheTTL 是 query_services 转发的进程缓存 TTL。
const registryServicesCacheTTL = 15 * time.Second

// servicesEntry 是一次成功取数的结果。
type servicesEntry struct {
	data      any
	fetchedAt time.Time
}

// servicesCache 是 registry /services 的进程缓存（字段均在 mu 内访问；
// 取数本身在锁外进行，并发过期至多造成少量重复转发，结果幂等）。
type servicesCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	fresh    *servicesEntry
	lastGood *servicesEntry
	now      func() time.Time
}

// newServicesCache 构造缓存；ttl <= 0 时使用默认 TTL（测试可覆盖）。
func newServicesCache(ttl time.Duration) *servicesCache {
	if ttl <= 0 {
		ttl = registryServicesCacheTTL
	}
	return &servicesCache{ttl: ttl, now: time.Now}
}

// get 返回 TTL 内的新鲜条目。
func (c *servicesCache) get() (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fresh != nil && c.now().Sub(c.fresh.fetchedAt) < c.ttl {
		return c.fresh.data, true
	}
	return nil, false
}

// remember 记录一次成功取数（同时成为 fresh 与 lastGood）。
func (c *servicesCache) remember(data any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := &servicesEntry{data: data, fetchedAt: c.now()}
	c.fresh = entry
	c.lastGood = entry
}

// stale 返回最近一次成功条目（不论 TTL；供 registry 故障时回退）。
func (c *servicesCache) stale() (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastGood != nil {
		return c.lastGood.data, true
	}
	return nil, false
}
