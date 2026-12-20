package service

import "sync"

// StreamBudget 单层上游拉取预算（跨分支共享，对齐 viz StreamClient 的 lease 记账语义）。
// 0 表示对应维度不限。超限错误 kind 为 logical_request_budget（对齐 Python）。
type StreamBudget struct {
	MaxRecords int   // 记录总数上限（JOBLENS_STREAM_MAX_RECORDS，默认 100000）
	MaxBytes   int64 // 拉取响应字节上限（JOBLENS_STREAM_MAX_BYTES，默认 128MiB）
}

// budgetTracker 跨分支共享的原子记账（记录数 + ES 响应字节）。
// 单层语义：同一逻辑流的所有分支共用一套配额，而非每分支各自记账。
type budgetTracker struct {
	mu      sync.Mutex
	limit   StreamBudget
	records int
	bytes   int64
}

func newBudgetTracker(limit StreamBudget) *budgetTracker {
	return &budgetTracker{limit: limit}
}

// Add 记账本页并检查；超限返回 *QueryError(kind=logical_request_budget)。
// nil 接收者安全（不限预算）。
func (t *budgetTracker) Add(records int, bytes int64) error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.records += records
	t.bytes += bytes
	if t.limit.MaxRecords > 0 && t.records > t.limit.MaxRecords {
		return NewQueryError(StatusBadGateway, "logical_request_budget",
			"detail stream record budget exceeded: %d > %d", t.records, t.limit.MaxRecords)
	}
	if t.limit.MaxBytes > 0 && t.bytes > t.limit.MaxBytes {
		return NewQueryError(StatusBadGateway, "logical_request_budget",
			"detail stream byte budget exceeded: %d > %d", t.bytes, t.limit.MaxBytes)
	}
	return nil
}
