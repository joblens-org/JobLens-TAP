package share

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// 数据中转的缓存与聚合预算常量（对齐 legacy share/relay.py）。
const (
	// RelayPageSize 是单页记录数的等价预算（legacy PAGE_SIZE = 10000）。
	RelayPageSize = 10000
	// RelayPageCap 是页数上限（legacy PAGE_CAP = 20）。
	RelayPageCap = 20
	// RelayRecordBudget 是单条 PIT 流最多消费的记录数（等价 20 页预算）。
	RelayRecordBudget = RelayPageSize * RelayPageCap
	// RelayWallClockBudget 是整体 wall-clock 预算（legacy 90s）。
	RelayWallClockBudget = 90 * time.Second
	// RelayCacheTTL 是不带时间范围查询的缓存 TTL（legacy 60s）。
	RelayCacheTTL = 60 * time.Second
	// RelayCacheCapacity 是缓存容量（legacy 16）。
	RelayCacheCapacity = 16
	// RelayCacheMaxEntryBytes 是单条缓存条目大小上限（legacy 32MB）。
	RelayCacheMaxEntryBytes = 32 * 1024 * 1024
)

// errRelayTruncated 是 sink 达到页数/记录预算时的内部哨兵错误：
// 生产适配器应把它视为「已截断的正常终止」，而非上游失败。
//
// # 已知偏差（相对 legacy share/relay.py）
//
//   - pages_fetched 语义：legacy 计 TAP 页循环次数；Go 计共享 PIT 的就绪交付批次数，
//     上限同样为 RelayPageCap=20（PIT 单批大小由 StreamPageSize 决定，而非 PAGE_SIZE）。
//     为对齐 legacy「空结果仍计 1 页」的语义，任一 Consume 正常返回（未截断/未报错）而
//     尚无交付批次时，pages_fetched 兜底为 1（见 AggregateJobData 的 completedFetches）。
//   - 多 tag（condor）：legacy 用逗号拼接 cluster_param 一次性交给 TAP；Go 逐 tag 打开
//     一条共享 PIT 流（每 tag 单流、多采集器分支），页数预算跨 tag 共享。
//   - 墙钟截断：legacy 用 time.monotonic 判定；Go 用 context deadline，超时由 pager
//     返回 context.DeadlineExceeded 或 QueryError，二者之一被识别为截断。
var errRelayTruncated = errors.New("relay aggregation truncated")

// ---------------------------------------------------------------------------
// TTL / LRU 缓存（对齐 legacy share/relay.py 的 TTLCache）
// ---------------------------------------------------------------------------

// TTLCache 是进程内线程安全 TTL + LRU 缓存（stdlib 实现，无外部依赖）。
//
// 语义逐条对齐 legacy：
//   - Get 命中且未过期返回值并刷新 LRU 次序；过期条目惰性删除；
//   - Set 时序列化体积超过单条上限则跳过；超过容量淘汰最旧条目；
//   - 失败结果不缓存（由调用方保证只在成功后 Set）。
type TTLCache struct {
	ttl           time.Duration
	capacity      int
	maxEntryBytes int
	// now 是时间接缝（测试可注入；生产为 time.Now）。
	now func() time.Time
	// sizeOf 计算条目体积（测试可注入，避免真实序列化大对象）。
	sizeOf func(value any) int

	mu    sync.Mutex
	store map[string]cacheEntry
	// order 维护 LRU 次序：队首最旧、队尾最新（对齐 Python dict 插入序）。
	order []string
}

// cacheEntry 是缓存中的一条记录：写入时刻 + 值。
type cacheEntry struct {
	storedAt time.Time
	value    any
}

// NewTTLCache 构造 TTL/LRU 缓存。
func NewTTLCache(ttl time.Duration, capacity, maxEntryBytes int) *TTLCache {
	return &TTLCache{
		ttl:           ttl,
		capacity:      capacity,
		maxEntryBytes: maxEntryBytes,
		now:           time.Now,
		sizeOf:        jsonSize,
		store:         map[string]cacheEntry{},
	}
}

// jsonSize 返回值的 JSON 序列化字节数；不可序列化返回 -1（调用方跳过缓存）。
func jsonSize(value any) int {
	data, err := json.Marshal(value)
	if err != nil {
		return -1
	}
	return len(data)
}

// Get 命中且未过期则返回值并刷新 LRU 次序，否则返回 (nil,false)。
func (c *TTLCache) Get(key string) (any, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.store[key]
	if !ok {
		return nil, false
	}
	if now.Sub(entry.storedAt) > c.ttl {
		delete(c.store, key)
		c.removeOrder(key)
		return nil, false
	}
	// LRU：命中后移到队尾（重新插入维持插入序）。
	c.removeOrder(key)
	c.order = append(c.order, key)
	return entry.value, true
}

// Set 写入缓存；超过单条大小上限或不可序列化则跳过，超过容量淘汰最旧条目。
func (c *TTLCache) Set(key string, value any) {
	size := c.sizeOf(value)
	if size < 0 || size > c.maxEntryBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.store, key)
	c.removeOrder(key)
	c.store[key] = cacheEntry{storedAt: c.now(), value: value}
	c.order = append(c.order, key)
	for len(c.store) > c.capacity {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.store, oldest)
	}
}

// removeOrder 从 LRU 次序中摘除 key（不存在时为 no-op）。
func (c *TTLCache) removeOrder(key string) {
	for i, existing := range c.order {
		if existing == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

// Clear 清空缓存（测试隔离用）。
func (c *TTLCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store = map[string]cacheEntry{}
	c.order = nil
}

// relayCache 是进程内缓存单例（调用方必须先校验 token 有效性再查询缓存，
// 保证撤销即时生效）。
var relayCache = NewTTLCache(RelayCacheTTL, RelayCacheCapacity, RelayCacheMaxEntryBytes)

// RelayCache 获取进程内缓存单例（测试可 Clear() 隔离）。
func RelayCache() *TTLCache {
	return relayCache
}

// ---------------------------------------------------------------------------
// 单条 PIT 流聚合（替代 legacy 的 20 页 TAP HTTP 循环）
// ---------------------------------------------------------------------------

// RelaySource 是「单条 PIT 流」的消费接缝：生产由 QueryService 共享 PIT 适配，
// 测试注入分页替身。
//
// 语义约定：Consume 对同一 clusterRef 打开**一个**共享 PIT，所有 specs（采集器
// 分支）复用它；每条就绪页经 sink 回调。sink 返回 errRelayTruncated 表示调用方
// 已取够，Consume 应立即释放 PIT 并返回该错误。
type RelaySource interface {
	Consume(ctx context.Context, clusterRef string, specs []service.BranchSpec, sink func([]model.Record) error) error
}

// RelayInput 是单次聚合的输入（集群路由已由调用方解析为 tags）。
type RelayInput struct {
	Windows map[string]CoverageWindow
	// AuthorizedRefs 非 nil 时是授权服务给出的精确引用，禁止重新展开 tag；空切片表示无查询范围。
	AuthorizedRefs []string
	// ClusterName 为真实集群名（Manager 元数据 Name）。
	ClusterName string
	// ClusterType 为 slurm / condor（决定是否拼 tag 后缀）。
	ClusterType string
	// Tags 为解析后的已授权 tag 列表（slurm 可忽略）。
	Tags []string
	// JobID 为作业标识。
	JobID string
	// FromTime/ToTime 为空表示 full_range（无时间范围，交由 PIT 层做时间发现）。
	FromTime string
	ToTime   string
	// Collectors 为当前采集器集合（对齐 CURRENT_COLLECTORS）。
	Collectors []string
}

// FullRange 判定是否全量查询：from/to 必须成对，缺一即视为无范围。
func (in RelayInput) FullRange() bool {
	return in.FromTime == "" || in.ToTime == ""
}

// Pagination 对齐 legacy relay 响应的 data.pagination 四键。
type Pagination struct {
	Total        int  `json:"total"`
	HasMore      bool `json:"has_more"`
	Truncated    bool `json:"truncated"`
	PagesFetched int  `json:"pages_fetched"`
}

// Aggregate 对齐 legacy relay 响应的 data：records + pagination。
type Aggregate struct {
	Records    []model.Record `json:"records"`
	Pagination Pagination     `json:"pagination"`
	// TruncationReason 仅供进程内流式协议区分截断原因（不进入 compat JSON）：
	// record_limit = 页/记录预算或客户端 max_records 截断（缩窗有效）；
	// upstream_partial = wall-clock 预算或上游部分失败（缩窗/重试都不保证完整）。
	TruncationReason string `json:"-"`
}

// QueryRelaySource 是 RelaySource 的生产实现：基于 Phase 2 共享 PIT 的
// StreamRawInProc（单集群多分支共享一个 PIT，记录直出，不经 HTTP/NDJSON）。
type QueryRelaySource struct {
	Query *service.QueryService
}

// Consume 实现 RelaySource：把 sink 透传给 StreamRawInProc，并把截断哨兵错误
// 原样上抛（由 AggregateJobData 识别为正常截断）。
func (s *QueryRelaySource) Consume(ctx context.Context, clusterRef string, specs []service.BranchSpec, sink func([]model.Record) error) error {
	if s.Query == nil {
		return errors.New("query service unavailable")
	}
	svc := service.NewStreamService(s.Query)
	_, err := svc.StreamRawInProc(ctx, clusterRef, specs, func(_ string, records []model.Record) error {
		return sink(records)
	})
	return err
}

// ClusterRefs 把已授权 tags 展开为 PIT 的 clusterRef 列表：
// slurm 直接用集群名；condor 逐 tag 拼 `name:tag`（每个 tag 一条 PIT 流）。
// 导出供 vizapi 分享流构造 meta.clusters（与 relay 聚合口径一致）。
func ClusterRefs(in RelayInput) []string {
	if in.AuthorizedRefs != nil {
		return append([]string{}, in.AuthorizedRefs...)
	}
	if in.ClusterType == "slurm" || len(in.Tags) == 0 {
		return []string{in.ClusterName}
	}
	refs := make([]string, 0, len(in.Tags))
	for _, tag := range in.Tags {
		refs = append(refs, in.ClusterName+":"+tag)
	}
	return refs
}

// AggregateJobData 消费单条 PIT 流并按 legacy 语义有界聚合。
//
// 有界口径（合并自 20 页循环）：
//   - 页数上限 RelayPageCap=20，达到即截断（等价 legacy PAGE_CAP）；
//   - 记录上限 RelayRecordBudget=200000，达到即截断（等价 20×10000）；
//   - wall-clock 上限 RelayWallClockBudget=90s，超时即截断；
//   - full_range（无 from/to）由 PIT 层做时间发现；无数据返回空列表且不报错；
//   - pages_fetched 对齐 legacy：每次正常完成的 Consume（未截断/未报错）至少计 1 页，
//     即使该次消费未交付任何记录（空结果）。
//
// 任一上游错误上抛（由端点映射 502），绝不静默丢数据。
func AggregateJobData(ctx context.Context, src RelaySource, in RelayInput) (*Aggregate, error) {
	records := make([]model.Record, 0)
	pagesFetched := 0
	completedFetches := 0
	truncated := false

	streamCtx, cancel := context.WithTimeout(ctx, RelayWallClockBudget)
	defer cancel()

	fullRange := in.FullRange()
	truncationReason := ""
	sink := func(page []model.Record) error {
		if pagesFetched >= RelayPageCap {
			truncated = true
			truncationReason = "record_limit"
			return errRelayTruncated
		}
		pagesFetched++
		for i := range page {
			if len(records) >= RelayRecordBudget {
				truncated = true
				truncationReason = "record_limit"
				return errRelayTruncated
			}
			records = append(records, page[i])
		}
		return nil
	}

	for _, clusterRef := range ClusterRefs(in) {
		from, to := in.FromTime, in.ToTime
		if in.Windows != nil {
			window, ok := in.Windows[clusterRef]
			if !ok {
				return nil, errors.New("authorized tag window missing")
			}
			from, to = window.From, window.To
		}
		specs := make([]service.BranchSpec, 0, len(in.Collectors))
		for _, collector := range in.Collectors {
			specs = append(specs, service.BranchSpec{
				BranchID:  collector,
				Collector: collector,
				Job:       in.JobID,
				From:      from,
				To:        to,
				FullRange: fullRange && in.Windows == nil,
				// 对齐 legacy /data/raw 默认 flatten=true；共享 PIT 层按此产出记录。
				Flatten: true,
			})
		}
		err := src.Consume(streamCtx, clusterRef, specs, sink)
		if errors.Is(err, errRelayTruncated) || errors.Is(err, context.DeadlineExceeded) {
			truncated = true
			if truncationReason == "" {
				truncationReason = "upstream_partial"
			}
			break
		}
		if err != nil {
			return nil, err
		}
		completedFetches++
	}

	// 空结果兜底：legacy 的页循环即便未交付记录也至少完成一次 fetch，故 pages_fetched>=1。
	if pagesFetched == 0 && completedFetches > 0 {
		pagesFetched = 1
	}

	return &Aggregate{
		Records: records,
		Pagination: Pagination{
			// legacy：pagination.total 由上游 total 与已取条数取大者；单 PIT 流无
			// 独立 total，取已消费条数（空结果 → 0）。
			Total:        len(records),
			HasMore:      truncated,
			Truncated:    truncated,
			PagesFetched: pagesFetched,
		},
		TruncationReason: truncationReason,
	}, nil
}
