package detail

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// 叶子名分类集合（对齐 detail_downsample.py 的 _COUNTER_KEYS/_STATIC_KEYS/_LAST_KEYS）。
var (
	counterKeys = map[string]bool{
		"rchar": true, "wchar": true, "syscr": true, "syscw": true,
		"calls": true, "success": true, "errors": true, "ops_total": true,
	}
	staticKeys = map[string]bool{
		"paths": true, "mount_point": true, "fs_type": true, "gpu_name": true,
		"process_type": true, "gpu_count": true, "total_gpu_mem_bytes": true,
		"gpu_mem_total_bytes": true,
	}
	lastKeys = map[string]bool{"source": true, "alive": true, "last_errno": true}
)

// BucketIndex 把 epoch 时间映射到 [0, bucketCount-1] 的桶下标（边界夹取）。
// raw 表示的窗口相对语义：桶下标由查询窗口与桶数决定，不跨请求对齐。
func BucketIndex(instant, start, end float64, bucketCount int) int {
	span := math.Max(end-start, 1.0)
	idx := int(math.Floor((instant - start) * float64(bucketCount) / span))
	if idx < 0 {
		return 0
	}
	if idx > bucketCount-1 {
		return bucketCount - 1
	}
	return idx
}

// BucketEpoch 桶起点 epoch。
func BucketEpoch(start, end float64, bucketCount, index int) float64 {
	span := math.Max(end-start, 1.0)
	return start + span*float64(index)/float64(bucketCount)
}

// BucketTimestamp 桶起点 ISO 时间戳（UTC，对齐 Python datetime.isoformat()）。
func BucketTimestamp(start, end float64, bucketCount, index int) string {
	return isoFormatUTC(BucketEpoch(start, end, bucketCount, index))
}

// BucketTimestamps 桶起点时间戳列表（gauge min/max 与稀疏树的 x 轴）。
func BucketTimestamps(start, end float64, count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = BucketTimestamp(start, end, count, i)
	}
	return out
}

// LeafKind 按叶子名/形态判定降采样种类（static/last/histogram/counter/gauge）。
func LeafKind(key string, value any) string {
	if staticKeys[key] {
		return "static"
	}
	if lastKeys[key] {
		return "last"
	}
	if strings.HasSuffix(key, "_hist") {
		return "histogram"
	}
	if counterKeys[key] || strings.HasSuffix(key, "_total") {
		return "counter"
	}
	if isHistogramValue(value) {
		return "histogram"
	}
	if list, ok := value.([]any); ok && len(list) > 0 && !isPythonNumber(list[0]) {
		return "last"
	}
	return "gauge"
}

func isHistogramValue(value any) bool {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return false
	}
	_, inner := list[0].([]any)
	return inner
}

// isPythonNumber 对齐 isinstance(v, (int, float))——bool 是 int 子类，视为数值。
func isPythonNumber(v any) bool {
	switch v.(type) {
	case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, bool:
		return true
	}
	return false
}

// GaugeSeries 瞬时量：每桶保留 min 与 max（raw 表示的 gauge 包络）。
type GaugeSeries struct {
	start, end float64
	count      int
	min        map[int]float64
	max        map[int]float64
}

func NewGaugeSeries(start, end float64, bucketCount int) *GaugeSeries {
	return &GaugeSeries{start: start, end: end, count: bucketCount, min: map[int]float64{}, max: map[int]float64{}}
}

// Add 记录一个观测；value 为 nil 时跳过（对齐 Python None 语义）。
func (g *GaugeSeries) Add(instant float64, value *float64) {
	if value == nil {
		return
	}
	index := BucketIndex(instant, g.start, g.end, g.count)
	if prev, ok := g.min[index]; !ok || *value < prev {
		g.min[index] = *value
	}
	if prev, ok := g.max[index]; !ok || *value > prev {
		g.max[index] = *value
	}
}

// Payload 输出 {"min": [...], "max": [...]}，缺失桶为 nil。
func (g *GaugeSeries) Payload() map[string]any {
	mins := make([]any, g.count)
	maxs := make([]any, g.count)
	for i := 0; i < g.count; i++ {
		if v, ok := g.min[i]; ok {
			mins[i] = v
		}
		if v, ok := g.max[i]; ok {
			maxs[i] = v
		}
	}
	return map[string]any{"min": mins, "max": maxs}
}

// isoFormatUTC 对齐 Python datetime.fromtimestamp(epoch, tz.utc).isoformat()：
// 微秒为 0 时省略小数位，UTC 后缀为 "+00:00"（与 RFC3339 的 "Z" 不同）。
func isoFormatUTC(epoch float64) string {
	usec := int64(math.Round(epoch * 1e6))
	sec := usec / 1_000_000
	frac := usec % 1_000_000
	if frac < 0 {
		frac += 1_000_000
		sec--
	}
	t := time.Unix(sec, frac*1000).UTC()
	if frac == 0 {
		return t.Format("2006-01-02T15:04:05+00:00")
	}
	return t.Format("2006-01-02T15:04:05.000000+00:00")
}

// pythonFloatRepr 近似 Python repr(float)：整数浮点保留 ".0"（仅用于预算计量）。
func pythonFloatRepr(v float64) string {
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}
