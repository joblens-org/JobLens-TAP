package share

import (
	"context"
	"encoding/json"
)

// ---------------------------------------------------------------------------
// TAP presence 响应语义（移植 legacy/backend/tap/presence.py）
//
// 背景：legacy availability 逐 tag × 逐采集器请求 `/data/raw?size=1&full_range`,
// 用 PresenceEnvelope.count_for 读取每个采集器的计数并累加。合并后改为单次
// ES terms 聚合，但 count_for / omitted-total 的**判定语义**必须保持一致，
// 故保留本组类型供回归测试与其它预检复用。
//
// 字段统一用 json.RawMessage 保留「键缺失 / 显式 null / 类型错误」三态，
// 以复刻 pydantic strict 的 model_fields_set 与 ValidationError 语义。
// ---------------------------------------------------------------------------

// PresenceError 表示 presence 响应在结构或分页一致性上不可信（对齐 Python
// PresenceError；Go 侧仅保留 collector 上下文，文案一致）。
type PresenceError struct {
	Collector string
}

// Error 实现 error（文案对齐 Python "invalid collector presence response"）。
func (e *PresenceError) Error() string {
	return "invalid collector presence response"
}

// PresencePagination 是 presence 响应的分页块（RawMessage 三态字段）。
type PresencePagination struct {
	Total    json.RawMessage `json:"total"`
	Returned json.RawMessage `json:"returned"`
	HasMore  json.RawMessage `json:"has_more"`
}

// PresenceRecord 是 presence 记录（最多 1 条，只关心 collector 三态）。
type PresenceRecord struct {
	Collector json.RawMessage `json:"collector"`
}

// PresenceData 是 presence 响应的 data 块（records 最多 1 条）。
type PresenceData struct {
	Records    json.RawMessage `json:"records"`
	Pagination json.RawMessage `json:"pagination"`
}

// PresenceEnvelope 是 TAP presence 响应信封（code + data）。
type PresenceEnvelope struct {
	Code json.RawMessage `json:"code"`
	Data json.RawMessage `json:"data"`
}

// isJSONNull 判定 RawMessage 是否为缺失或显式 null。
func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// hasJSONKey 判定 RawMessage 对应的键是否显式出现（含显式 null）。
func hasJSONKey(raw json.RawMessage) bool {
	return len(raw) > 0
}

// decodePresenceInt 解析严格整数（拒绝 null / bool / string / 小数）。
func decodePresenceInt(raw json.RawMessage) (int, bool) {
	if isJSONNull(raw) {
		return 0, false
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	return value, true
}

// decodePresenceBool 解析严格布尔（拒绝 null / 数字 / 字符串）。
func decodePresenceBool(raw json.RawMessage) (bool, bool) {
	if isJSONNull(raw) {
		return false, false
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, false
	}
	return value, true
}

// decodePresenceString 解析严格字符串（拒绝 null / 数字 / 布尔）。
func decodePresenceString(raw json.RawMessage) (string, bool) {
	if isJSONNull(raw) {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// CountFor 读取指定采集器的存在计数（对齐 legacy PresenceEnvelope.count_for）。
//
// 规则（逐条镜像 Python）：
//  1. total 未提供时，必须同时提供 returned 与 has_more，否则不可信；
//  2. code!=0、记录 collector 不匹配、returned 与记录数矛盾、has_more 与空记录
//     矛盾、total 的有无与记录的有无矛盾 → 一律不可信（返回 PresenceError）。
func (e PresenceEnvelope) CountFor(collector string) (int, error) {
	fail := func() (int, error) { return 0, &PresenceError{Collector: collector} }

	code, ok := decodePresenceInt(e.Code)
	if !ok {
		return fail()
	}
	if isJSONNull(e.Data) {
		return fail()
	}
	var data PresenceData
	if err := json.Unmarshal(e.Data, &data); err != nil {
		return fail()
	}
	if isJSONNull(data.Pagination) || isJSONNull(data.Records) {
		return fail()
	}
	var pagination PresencePagination
	if err := json.Unmarshal(data.Pagination, &pagination); err != nil {
		return fail()
	}

	suppliedTotal := hasJSONKey(pagination.Total) && !isJSONNull(pagination.Total)
	suppliedReturned := hasJSONKey(pagination.Returned) && !isJSONNull(pagination.Returned)
	suppliedHasMore := hasJSONKey(pagination.HasMore) && !isJSONNull(pagination.HasMore)
	// 显式 null 视为类型错误（pydantic strict 对 int/bool 字段拒绝 None）。
	if (hasJSONKey(pagination.Total) && isJSONNull(pagination.Total)) ||
		(hasJSONKey(pagination.Returned) && isJSONNull(pagination.Returned)) ||
		(hasJSONKey(pagination.HasMore) && isJSONNull(pagination.HasMore)) {
		return fail()
	}
	if !suppliedTotal && !(suppliedReturned && suppliedHasMore) {
		return fail()
	}

	total := 0
	if suppliedTotal {
		value, ok := decodePresenceInt(pagination.Total)
		if !ok || value < 0 {
			return fail()
		}
		total = value
	}
	returned := 0
	if suppliedReturned {
		value, ok := decodePresenceInt(pagination.Returned)
		if !ok || value < 0 {
			return fail()
		}
		returned = value
	}
	hasMore := false
	if suppliedHasMore {
		value, ok := decodePresenceBool(pagination.HasMore)
		if !ok {
			return fail()
		}
		hasMore = value
	}

	var records []PresenceRecord
	if err := json.Unmarshal(data.Records, &records); err != nil {
		return fail()
	}
	if len(records) > 1 {
		return fail()
	}
	if code != 0 {
		return fail()
	}
	for i := range records {
		value, ok := decodePresenceString(records[i].Collector)
		if !ok || value != collector {
			return fail()
		}
	}
	if suppliedReturned && returned != len(records) {
		return fail()
	}
	if hasMore && len(records) == 0 {
		return fail()
	}
	if (total != 0) != (len(records) != 0) {
		return fail()
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// availability 单次聚合（合并自 legacy api/stream_availability.py 的 tags×5 次请求）
// ---------------------------------------------------------------------------

// AvailabilityCounter 是单 tag 的单次 ES terms 聚合接缝。
//
// CountByCollector 对单个 clusterRef（集群名或 `name:tag`）执行**一次**聚合，
// 返回「采集器 → 命中数」；未出现在 map 中的采集器表示 0（对齐 omitted-total）。
type AvailabilityCounter interface {
	CountByCollector(ctx context.Context, clusterRef, job string, collectors []string) (map[string]int, error)
}

// AvailabilityResult 是 availability 端点的响应体（字段与 legacy 完全一致）。
type AvailabilityResult struct {
	Exists      bool   `json:"exists"`
	Count       int    `json:"count"`
	JobID       string `json:"job_id"`
	ClusterName string `json:"cluster_name"`
}

// SumCollectorCounts 汇总各采集器计数；缺失采集器按 0 计
// （对齐 count_for 的 omitted-total：空页不贡献计数）。
func SumCollectorCounts(counts map[string]int, collectors []string) int {
	total := 0
	for _, collector := range collectors {
		total += counts[collector]
	}
	return total
}
