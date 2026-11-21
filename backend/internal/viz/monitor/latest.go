// latest.go 实现运行中作业实时样本查询 LatestByJobs（集群/管理员总览用，Task 2）。
//
// 授权边界：JobRef 是服务端授权产生的 (tag, jobid) 配对——查询与分桶都按
// 完整配对（具名 filters，一 ref 一桶）下发，禁止拆成两个独立 terms，
// 否则同 jobid 的双 tag 作业会在桶间串数据。桶键 ref_N 即 ref 下标，
// 规避 terms 聚合的 size 截断问题。
//
// 字段级合并：cpumem/net 两族各查一次同一查询体，CPU/内存/PID 只来自
// cpumem 族，连接数只来自 net 族；两族时间戳独立（缺族时对应字段零值、
// 对应时间戳为空串，展示端据此显示 — 而非 0）。

package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
)

const (
	// latestWindow 是实时样本的时间窗下界（ES date math，由 ES 求值）。
	latestWindow = "now-10m"
	// latestAggName / latestHitsAggName 是聚合与子聚合的固定名称。
	latestAggName     = "by_ref"
	latestHitsAggName = "latest"
)

// JobRef 是服务端授权产生的 (tag, jobid) 配对，禁止拆成两个独立 terms。
type JobRef struct {
	JobID string
	Tag   string
}

// JobLive 是单个运行中作业的实时样本（两族字段级合并结果）。
type JobLive struct {
	JobID         string  `json:"job_id"`
	Tag           string  `json:"cluster_tag"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemMB         float64 `json:"mem_mb"`
	Connections   int     `json:"connections"`
	PID           string  `json:"pid"`
	CPUSampleTime string  `json:"cpu_sample_time"` // cpumem 族最新样本时间；空=该族无样本
	NetSampleTime string  `json:"net_sample_time"` // net 族最新样本时间；空=该族无样本
}

// LatestByJobs 查询授权配对 refs 的实时样本，输出顺序与 refs 入参一致
// （重复 (tag, jobid) 先合并为一桶）。空 refs 不发查询。
func (s *Service) LatestByJobs(ctx context.Context, rc *jobs.ResolvedCluster, refs []JobRef) ([]JobLive, error) {
	if rc == nil {
		return nil, errors.New("cluster not resolved")
	}
	refs, err := dedupeJobRefs(refs)
	if err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return []JobLive{}, nil
	}
	searcher, err := s.searcherFor(realClusterName(rc))
	if err != nil {
		return nil, err
	}
	query := latestByJobsQuery(refs)
	reg := s.registry()
	cpuResult, err := searcher.Search(ctx, latestIndices(reg, "cpumem"), query, "")
	if err != nil {
		return nil, fmt.Errorf("latest cpumem samples: %w", err)
	}
	netResult, err := searcher.Search(ctx, latestIndices(reg, "net"), query, "")
	if err != nil {
		return nil, fmt.Errorf("latest net samples: %w", err)
	}
	return mergeLatestByJobs(refs, cpuResult, netResult), nil
}

// dedupeJobRefs 按 (tag, jobid) 去重并保持首次出现顺序；空串 tag 直接拒绝
// （ref 的 tag 来自调度器授权结果，缺失即上游缺陷，不得静默放行）。
func dedupeJobRefs(refs []JobRef) ([]JobRef, error) {
	out := make([]JobRef, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if ref.Tag == "" {
			return nil, fmt.Errorf("job ref %q has empty cluster tag", ref.JobID)
		}
		key := ref.Tag + "\x00" + ref.JobID
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ref)
	}
	return out, nil
}

// latestByJobsQuery 构造单族查询体：外层 filter = 时间窗 + 授权配对（一 ref
// 一个 should 子句）；聚合用具名 filters（ref_N 一桶，other_bucket 关闭），
// 桶内 top_hits 取 @timestamp 最新的一条样本。
func latestByJobsQuery(refs []JobRef) map[string]any {
	should := make([]map[string]any, 0, len(refs))
	namedFilters := make(map[string]any, len(refs))
	for i, ref := range refs {
		pair := refPairFilter(ref)
		should = append(should, pair)
		namedFilters[latestBucketKey(i)] = pair
	}
	return map[string]any{
		"size": 0,
		"query": map[string]any{"bool": map[string]any{"filter": []map[string]any{
			{"range": map[string]any{"@timestamp": map[string]any{"gte": latestWindow}}},
			{"bool": map[string]any{"should": should, "minimum_should_match": 1}},
		}}},
		"aggs": map[string]any{
			latestAggName: map[string]any{
				"filters": map[string]any{"other_bucket": false, "filters": namedFilters},
				"aggs": map[string]any{
					latestHitsAggName: map[string]any{
						"top_hits": map[string]any{
							"size": 1,
							"sort": []any{map[string]any{"@timestamp": "desc"}},
						},
					},
				},
			},
		},
	}
}

// refPairFilter 是单 ref 的精确配对条件：tag 与 jobid 必须同文档同时命中
// （字段为 text 映射，精确匹配走 .keyword 子字段）。
func refPairFilter(ref JobRef) map[string]any {
	return map[string]any{"bool": map[string]any{"filter": []map[string]any{
		{"term": map[string]any{"job_info.clusterTag.keyword": ref.Tag}},
		service.NativeJobIDFilterClause(ref.JobID),
	}}}
}

// latestIndices 返回单族采集器的通配索引（注册中心渲染优先，缺省回退默认模式）。
func latestIndices(reg *model.CollectorRegistry, collector string) []string {
	if reg != nil {
		return []string{reg.RenderIndexName(collector, "*")}
	}
	return []string{collector + "_collector_*"}
}

// ---- 聚合解析（结构体与 ES 响应 JSON 形状逐层对齐） ----

// latestAggRoot 是 by_ref filters 聚合响应的解析结构；具名 filters 的
// buckets 是对象（键 = ref_N），匿名 filters 才是数组。
type latestAggRoot struct {
	ByRef struct {
		Buckets map[string]latestRefBucket `json:"buckets"`
	} `json:"by_ref"`
}

// latestRefBucket 是单 ref 桶：doc_count 与 top_hits 最新样本。
type latestRefBucket struct {
	Latest latestTopHits `json:"latest"`
}

// latestTopHits 是子聚合 latest（top_hits）的解析结构。
type latestTopHits struct {
	Hits struct {
		Hits []latestHit `json:"hits"`
	} `json:"hits"`
}

// latestHit 是 top_hits 命中（只需 _source）。
type latestHit struct {
	Source latestDocSource `json:"_source"`
}

// latestDocSource 是样本文档的最小投影。
type latestDocSource struct {
	Timestamp string        `json:"@timestamp"`
	Data      latestDocData `json:"data"`
}

// latestDocData 按 cpumem/net 两族的字段形状定义（缺失字段解码为零值）。
type latestDocData struct {
	Summary     latestDocSummary   `json:"summary"`
	ProcessData []latestDocProcess `json:"process_data"`
}

// latestDocSummary：cpuPercent / mem_rss_kb（KiB）来自 cpumem 族，
// connections（数组，长度即连接数）来自 net 族。
type latestDocSummary struct {
	CPUPercent  float64 `json:"cpuPercent"`
	MemRSSKB    float64 `json:"mem_rss_kb"`
	Connections []any   `json:"connections"`
}

// latestDocProcess 是进程行（pid 供取最小值）。
type latestDocProcess struct {
	PID any `json:"pid"`
}

// mergeLatestByJobs 字段级合并两族样本：CPU/内存/PID 只来自 cpumem 族，
// 连接数只来自 net 族；任一族缺失时对应字段保持零值、时间戳独立。
func mergeLatestByJobs(refs []JobRef, cpuResult, netResult *repository.SearchResult) []JobLive {
	cpuDocs := walkLatestBuckets(cpuResult, len(refs))
	netDocs := walkLatestBuckets(netResult, len(refs))
	rows := make([]JobLive, 0, len(refs))
	for i, ref := range refs {
		row := JobLive{JobID: ref.JobID, Tag: ref.Tag}
		if doc, ok := cpuDocs[i]; ok {
			row.CPUPercent = doc.Data.Summary.CPUPercent
			row.MemMB = doc.Data.Summary.MemRSSKB / 1024 // KiB → MB
			row.PID = minProcessPID(doc.Data.ProcessData)
			row.CPUSampleTime = doc.Timestamp
		}
		if doc, ok := netDocs[i]; ok {
			row.Connections = len(doc.Data.Summary.Connections)
			row.NetSampleTime = doc.Timestamp
		}
		rows = append(rows, row)
	}
	return rows
}

// walkLatestBuckets 遍历 by_ref 具名桶，返回 ref 下标 → 最新样本 source。
// 桶键 ref_N 解析失败或超出 refs 范围时忽略（正常响应不会出现）。
func walkLatestBuckets(result *repository.SearchResult, count int) map[int]latestDocSource {
	out := make(map[int]latestDocSource)
	if result == nil || len(result.Aggregations) == 0 {
		return out
	}
	// repository 的聚合是 map[string]any；经一次 marshal/unmarshal 桥接为
	// 上述结构体，保证解析代码与 ES 响应形状逐字段对齐。
	payload, err := json.Marshal(result.Aggregations)
	if err != nil {
		return out
	}
	var root latestAggRoot
	if json.Unmarshal(payload, &root) != nil {
		return out
	}
	for key, bucket := range root.ByRef.Buckets {
		index, ok := latestBucketIndex(key)
		if !ok || index < 0 || index >= count {
			continue
		}
		hits := bucket.Latest.Hits.Hits
		if len(hits) == 0 {
			continue
		}
		out[index] = hits[0].Source
	}
	return out
}

// latestBucketKey / latestBucketIndex 是 ref 下标与具名桶键的双向映射。
func latestBucketKey(index int) string { return "ref_" + strconv.Itoa(index) }

func latestBucketIndex(key string) (int, bool) {
	raw, ok := strings.CutPrefix(key, "ref_")
	if !ok {
		return 0, false
	}
	index, err := strconv.Atoi(raw)
	if err != nil || index < 0 {
		return 0, false
	}
	return index, true
}

// minProcessPID 取 process_data[].pid 的最小值（ES 数值经 JSON 解码为
// float64，整数直接格式化为十进制，避免 fmt.Sprint 的科学计数法）。
func minProcessPID(processes []latestDocProcess) string {
	best := ""
	var bestNum float64
	have := false
	for _, process := range processes {
		text, num, ok := pidCandidate(process.PID)
		if !ok {
			continue
		}
		if !have || num < bestNum {
			have, bestNum, best = true, num, text
		}
	}
	return best
}

// pidCandidate 把 pid 值转为（展示串, 数值）对；非数值 pid 跳过。
func pidCandidate(value any) (string, float64, bool) {
	switch num := value.(type) {
	case float64:
		return formatPIDNumber(num), num, true
	case json.Number:
		parsed, err := num.Float64()
		if err != nil {
			return "", 0, false
		}
		return num.String(), parsed, true
	case int:
		return strconv.Itoa(num), float64(num), true
	case int64:
		return strconv.FormatInt(num, 10), float64(num), true
	}
	return "", 0, false
}

// formatPIDNumber 把数值 pid 格式化为十进制整数（pid 恒为整数）。
func formatPIDNumber(num float64) string {
	if math.IsNaN(num) || math.IsInf(num, 0) {
		return strconv.FormatFloat(num, 'g', -1, 64)
	}
	if num == math.Trunc(num) {
		return strconv.FormatInt(int64(num), 10)
	}
	return strconv.FormatFloat(num, 'f', -1, 64)
}
