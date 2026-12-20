// Package collectors 移植 legacy/backend/collectors 的 6 个 Transform 插件与注册表。
// 接口形态对齐 base.py 的 Transform 协议（init/accumulate/finalize），
// acc 采用与 Python dict 同构的 map[string]any 作为无类型累积容器。
package collectors

import (
	"fmt"
	"math"
	"strconv"
)

// pythonStr 对齐 Python str() 的数值/字符串形式，用于 dict 键序列化。
//
// 为什么必需：JSON 整数在 Go 解码为 float64，直接 fmt.Sprint 会退化为科学计数法
// （pid 1655140 → "1.65514e+06"），而 Python 的 int 键序列化为 "1655140"
// （基准：base.py L141 的 str(proc.get("pid", ""))）。真实数据对拍暴露此差异。
// 整数值一律输出十进制整数形式；非整数走定点（贴近 Python str(float) 主体）。
func pythonStr(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case string:
		return n
	case bool:
		if n {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(n)
	case int64:
		return strconv.FormatInt(n, 10)
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Sprint(n)
		}
		if n == math.Trunc(n) && math.Abs(n) < 1e16 {
			return strconv.FormatInt(int64(n), 10)
		}
		if math.Abs(n) < 1e16 {
			return strconv.FormatFloat(n, 'f', -1, 64)
		}
		return strconv.FormatFloat(n, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// Transform 是一个 output 从 TAP raw records 累积成时序的算法
// （对齐 base.py L47-51 的 Transform 协议）。
// Finalize 对 GpuSummary 无时间点时返回 nil（base.py L340-342）。
type Transform interface {
	Init() map[string]any
	Accumulate(acc map[string]any, t string, data, summary map[string]any)
	Finalize(acc map[string]any) map[string]any
}

// OutputDef 定义单个输出的元数据、key 及其依赖的 raw 字段。
//
// Name/Unit/Chart 逐字对齐 legacy 插件 outputs = [...] 条目的 name/unit/chart
// （cpumem.py/net.py/gpu.py/new_io_usage.py/fsmetadata.py），供 /collectors
// 元数据端点投影使用；Fields 对齐 services/detail_fields.py 的 FIELDS 表。
type OutputDef struct {
	Key    string
	Name   string
	Unit   string
	Chart  string
	Fields []string
}

// CollectorDef 是单个采集器定义；Trigger/Metric/Section 逐字对齐 legacy
// CollectorPlugin 的 trigger/metric/section；Transforms 以 output key 索引
// （对齐 CollectorPlugin.transforms）。
type CollectorDef struct {
	ID         string
	Trigger    string
	Metric     string
	Section    string
	Outputs    []OutputDef
	Transforms map[string]Transform
}

// Registry 按 collector ID 索引全部采集器定义（对齐 registry.py COLLECTOR_REGISTRY）。
var Registry = map[string]CollectorDef{}

// PluginOrder 采集器注册顺序（对齐 registry.py L98 的 _PLUGIN_ORDER）。
var PluginOrder = []string{"cpumem", "net", "gpu", "new_io_usage", "fs_metadata"}

func register(def CollectorDef) { Registry[def.ID] = def }

// 注册顺序对齐 registry.py L98 的 _PLUGIN_ORDER。
func init() {
	registerCpumem()
	registerNet()
	registerGpu()
	registerNewIO()
	registerFsMeta()
}

// ---- 共享辅助（对齐 base.py 的 dict.get / list.reverse 惯用法） ----

// toFloat 提取 JSON 数值为 float64（正常数据只有 int/float64）。
func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	default:
		return 0, false
	}
}

// numOr 数值读取 m[key]，缺失/不可数值化时返回 def（对齐 dict.get 的数值消费）。
func numOr(m map[string]any, key string, def float64) float64 {
	if f, ok := toFloat(m[key]); ok {
		return f
	}
	return def
}

// appendAny 直接把原值追加到 acc[listKey] 列表。
func appendAny(acc map[string]any, listKey string, v any) {
	acc[listKey] = append(acc[listKey].([]any), v)
}

// appendOr 把 m[key]（缺失时 def）原样追加到 acc[listKey]，透传保留原始类型。
func appendOr(acc map[string]any, listKey string, m map[string]any, key string, def any) {
	v := def
	if raw, ok := m[key]; ok {
		v = raw
	}
	appendAny(acc, listKey, v)
}

// strOr 字符串读取 m[key]，缺失时返回 def。
func strOr(m map[string]any, key, def string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return def
}

// reverseAny 原地反转列表（对齐 Python list.reverse）。
func reverseAny(s []any) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

// reverseEntryLists 反转 entry 内全部列表值（对齐 base.py L279-282）。
func reverseEntryLists(entry map[string]any) {
	for _, v := range entry {
		if s, ok := v.([]any); ok {
			reverseAny(s)
		}
	}
}
