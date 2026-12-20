// peak.go 实现运行中作业内存峰值查询 PeakByJobs（running_jobs_live 的
// mem_peak_mb 数据源，2026-11 需求 R2b）。
//
// 口径：峰值 = 自作业开始时间（调度器 jobStartTime）以来，ES cpumem 族样本
// data.summary.mem_rss_kb 的最大值（KiB → MiB）。查询按授权配对 (tag, jobid)
// 下发（具名 filters 一 ref 一桶，与 LatestByJobs 同构），每桶自带
// @timestamp >= 作业开始时间 的下界——不设全局时间窗，长跑作业能取到完整
// 生命周期峰值。
//
// 成本控制（进程内 TTL 缓存）：running_jobs_live 每 30s 轮询一次，而峰值是
// 单调不减的慢变量——每 (cluster, tag, jobid) 至多每 peakCacheTTL 重算一次，
// 其余轮次直接回放缓存值。两次重算之间的新高点由调用方以
// max(peak, 当前最新样本) 折叠（见 vizapi runningJobsLiveRows），峰值不会
// 因缓存而回退。作业无开始时间（无法安全设下界）时跳过 ES 查询、峰值缺席，
// 不做无界扫描。
//
// 缓存条目为已完成作业残留时按 TTL 惰性淘汰（容量兜底见 peakCacheCap）。
package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

// peakCacheTTL 是单作业峰值的重算间隔。
const peakCacheTTL = 10 * time.Minute

// peakCacheCap 是缓存容量兜底：超过时先清理过期条目，仍超则丢弃最旧条目
// （峰值只增不减，丢失的条目下一轮会被重算，不影响正确性）。
const peakCacheCap = 8192

// peakAggName / peakMetricAggName 是峰值查询聚合的固定名称。
const (
	peakAggName       = "by_ref"
	peakMetricAggName = "mem_max"
)

// PeakRef 是峰值查询单元：授权配对 + 该作业的开始时间（Since，调度器字符串，
// 上海裸格式 "YYYY-MM-DD HH:MM:SS" 或 RFC3339 均可；空 = 无法确定下界，跳过）。
type PeakRef struct {
	JobID string
	Tag   string
	Since string
}

// JobPeak 是单作业峰值结果（MemMaxMB = MiB；0 = 无样本或无开始时间）。
type JobPeak struct {
	JobID    string
	Tag      string
	MemMaxMB float64
}

// peakEntry 是缓存条目：峰值 + 计算时刻（按 Service.now 读取）。
type peakEntry struct {
	value float64
	at    time.Time
}

// PeakByJobs 查询授权配对 refs 自各自动作开始以来的内存峰值，输出顺序与
// 入参一致（重复配对合并为一桶）。全部 refs 命中新鲜缓存时不发 ES 查询。
// ES 查询失败返回错误（调用方决定降级语义）；空 refs 不发查询。
func (s *Service) PeakByJobs(ctx context.Context, rc *jobs.ResolvedCluster, refs []PeakRef) ([]JobPeak, error) {
	if rc == nil {
		return nil, errors.New("cluster not resolved")
	}
	if len(refs) == 0 {
		return []JobPeak{}, nil
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	nowTime := now()
	realName := realClusterName(rc)

	// 去重（保序）+ 缓存命中分流：stale 集合进本轮 ES 查询。
	type uniqueRef struct {
		ref   PeakRef
		since time.Time
		ok    bool // Since 解析成功且非空
	}
	unique := make([]uniqueRef, 0, len(refs))
	indexesByKey := make(map[string][]int, len(refs))
	out := make([]JobPeak, len(refs))
	for i, ref := range refs {
		key := realName + "\x00" + ref.Tag + "\x00" + ref.JobID
		if _, seen := indexesByKey[key]; !seen {
			since, ok := parsePeakSince(ref.Since)
			unique = append(unique, uniqueRef{ref: ref, since: since, ok: ok})
		}
		indexesByKey[key] = append(indexesByKey[key], i)
	}

	pending := make([]int, 0, len(unique))
	s.peakMu.Lock()
	s.ensurePeakCacheLocked()
	for i, item := range unique {
		key := realName + "\x00" + item.ref.Tag + "\x00" + item.ref.JobID
		if !item.ok {
			continue // 无开始时间：不做无界查询，峰值保持 0
		}
		if entry, hit := s.peakCache[key]; hit && nowTime.Sub(entry.at) < peakCacheTTL {
			continue // 新鲜缓存：本轮不重算
		}
		pending = append(pending, i)
	}
	s.peakMu.Unlock()

	if len(pending) > 0 {
		searcher, err := s.searcherFor(realName)
		if err != nil {
			return nil, err
		}
		refsPending := make([]PeakRef, 0, len(pending))
		sinces := make([]time.Time, 0, len(pending))
		for _, index := range pending {
			refsPending = append(refsPending, unique[index].ref)
			sinces = append(sinces, unique[index].since)
		}
		query := peakByJobsQuery(refsPending, sinces)
		result, err := searcher.Search(ctx, latestIndices(s.registry(), "cpumem"), query, "")
		if err != nil {
			return nil, fmt.Errorf("peak mem aggregation: %w", err)
		}
		values := walkPeakBuckets(result, len(refsPending))
		s.peakMu.Lock()
		for pos, index := range pending {
			key := realName + "\x00" + unique[index].ref.Tag + "\x00" + unique[index].ref.JobID
			s.peakCache[key] = peakEntry{value: values[pos], at: nowTime}
		}
		s.prunePeakCacheLocked(nowTime)
		s.peakMu.Unlock()
	}

	// 回填输出（去重配对的所有下标共享同一峰值；无开始时间/无样本 → 0）。
	s.peakMu.Lock()
	for _, item := range unique {
		key := realName + "\x00" + item.ref.Tag + "\x00" + item.ref.JobID
		value := 0.0
		if item.ok {
			if entry, hit := s.peakCache[key]; hit {
				value = entry.value
			}
		}
		for _, outIndex := range indexesByKey[key] {
			out[outIndex] = JobPeak{JobID: item.ref.JobID, Tag: item.ref.Tag, MemMaxMB: value}
		}
	}
	s.peakMu.Unlock()
	return out, nil
}

// ensurePeakCacheLocked 惰性初始化缓存 map（测试直接构造 Service 字面量时零值
// 可用）。调用方须已持有 peakMu。
func (s *Service) ensurePeakCacheLocked() {
	if s.peakCache == nil {
		s.peakCache = make(map[string]peakEntry)
	}
}

// prunePeakCacheLocked 超容量时清理：先淘汰过期条目，仍超则丢弃最旧条目。
// 调用方须已持有 peakMu。
func (s *Service) prunePeakCacheLocked(nowTime time.Time) {
	if len(s.peakCache) <= peakCacheCap {
		return
	}
	for key, entry := range s.peakCache {
		if nowTime.Sub(entry.at) >= peakCacheTTL {
			delete(s.peakCache, key)
		}
	}
	if len(s.peakCache) <= peakCacheCap {
		return
	}
	var oldestKey string
	var oldestAt time.Time
	first := true
	for key, entry := range s.peakCache {
		if first || entry.at.Before(oldestAt) {
			oldestKey, oldestAt, first = key, entry.at, false
		}
	}
	if !first {
		delete(s.peakCache, oldestKey)
	}
}

// peakByJobsQuery 构造峰值查询体：外层 filter = 全部待查配对（should 任一命中）；
// 具名 filters 一 ref 一桶，桶内 = 配对精确匹配 + @timestamp >= 该作业开始时间
// （RFC3339 带时区，ES 不做时区猜测）；桶内 max 聚合取 mem_rss_kb（KiB）。
func peakByJobsQuery(refs []PeakRef, sinces []time.Time) map[string]any {
	should := make([]map[string]any, 0, len(refs))
	namedFilters := make(map[string]any, len(refs))
	for i, ref := range refs {
		pair := refPairFilter(JobRef{JobID: ref.JobID, Tag: ref.Tag})
		should = append(should, pair)
		namedFilters[latestBucketKey(i)] = map[string]any{"bool": map[string]any{"filter": []map[string]any{
			pair,
			{"range": map[string]any{"@timestamp": map[string]any{
				"gte": sinces[i].UTC().Format(time.RFC3339),
			}}},
		}}}
	}
	return map[string]any{
		"size": 0,
		"query": map[string]any{"bool": map[string]any{"filter": []map[string]any{
			{"bool": map[string]any{"should": should, "minimum_should_match": 1}},
		}}},
		"aggs": map[string]any{
			peakAggName: map[string]any{
				"filters": map[string]any{"other_bucket": false, "filters": namedFilters},
				"aggs": map[string]any{
					peakMetricAggName: map[string]any{
						"max": map[string]any{"field": "data.summary.mem_rss_kb"},
					},
				},
			},
		},
	}
}

// peakAggRoot 是峰值聚合响应的解析结构（与 latestAggRoot 同构，桶内换 max）。
type peakAggRoot struct {
	ByRef struct {
		Buckets map[string]peakRefBucket `json:"buckets"`
	} `json:"by_ref"`
}

// peakRefBucket 是单 ref 桶：max 聚合值（无样本桶缺席或 value 为 null → 0）。
type peakRefBucket struct {
	MemMax struct {
		Value *float64 `json:"value"`
	} `json:"mem_max"`
}

// walkPeakBuckets 遍历 by_ref 具名桶，返回 ref 下标 → 峰值（KiB → MiB）。
// 解析失败/桶越界按 0 处理（正常响应不会出现）。
func walkPeakBuckets(result *repository.SearchResult, count int) []float64 {
	out := make([]float64, count)
	if result == nil || len(result.Aggregations) == 0 {
		return out
	}
	payload, err := json.Marshal(result.Aggregations)
	if err != nil {
		return out
	}
	var root peakAggRoot
	if json.Unmarshal(payload, &root) != nil {
		return out
	}
	for key, bucket := range root.ByRef.Buckets {
		index, ok := latestBucketIndex(key)
		if !ok || index < 0 || index >= count {
			continue
		}
		if bucket.MemMax.Value != nil {
			out[index] = *bucket.MemMax.Value / 1024 // KiB → MiB
		}
	}
	return out
}

// parsePeakSince 解析调度器作业开始时间：用户路径为上海裸格式
// "YYYY-MM-DD HH:MM:SS"（scheduler.ParseShanghaiTime 语义），admin 路径为
// RFC3339；空串/两种格式均不符 → (zero, false)。
func parsePeakSince(value string) (time.Time, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return parsed, true
	}
	return scheduler.ParseShanghaiTime(trimmed)
}
