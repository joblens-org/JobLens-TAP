package difftest

import (
	"fmt"
	"reflect"
	"sort"
)

// Diff 首个差异：字段路径 + 两侧归一化值的摘要。
// json 用例路径形如 frames[0].data.list[3].host；
// 帧数不一致时为 frames[N]；HTTP 状态码不一致时为 http_status。
type Diff struct {
	Path     string `json:"path"`
	Baseline string `json:"baseline"`
	Target   string `json:"target"`
}

// summarizeLimit 单侧值摘要的截断长度
const summarizeLimit = 256

// Summarize 将归一化值序列化为摘要字符串：
// 规范化 JSON（map 按键排序）截断到 summarizeLimit。
func Summarize(v any) string {
	s := canonicalJSON(v)
	if len(s) > summarizeLimit {
		return s[:summarizeLimit] + "...(truncated)"
	}
	return s
}

// CompareFrames 比较两侧帧序列（json 为 1 帧，ndjson 为 N 帧）。
// 帧数不一致时以 frames[N] 指向多出的第一帧，缺失侧摘要为 "<no frame>"。
func CompareFrames(a, b []any) *Diff {
	if len(a) != len(b) {
		i := min(len(a), len(b))
		x, y := "<no frame>", "<no frame>"
		if i < len(a) {
			x = Summarize(a[i])
		}
		if i < len(b) {
			y = Summarize(b[i])
		}
		return &Diff{Path: fmt.Sprintf("frames[%d]", i), Baseline: x, Target: y}
	}
	for i := range a {
		if d := CompareValues(a[i], b[i], fmt.Sprintf("frames[%d]", i)); d != nil {
			return d
		}
	}
	return nil
}

// CompareValues 深比较两个归一化后的值：
// map 按排序后的键序列逐一比较（键序无关），数组按序；
// 返回首个差异，完全一致返回 nil。
func CompareValues(a, b any, path string) *Diff {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			return &Diff{Path: path, Baseline: Summarize(a), Target: Summarize(b)}
		}
		for _, k := range unionKeysSorted(av, bv) {
			child := path + "." + k
			x, inA := av[k]
			y, inB := bv[k]
			if !inA {
				return &Diff{Path: child, Baseline: "<missing>", Target: Summarize(y)}
			}
			if !inB {
				return &Diff{Path: child, Baseline: Summarize(x), Target: "<missing>"}
			}
			if d := CompareValues(x, y, child); d != nil {
				return d
			}
		}
		return nil
	case []any:
		bv, ok := b.([]any)
		if !ok {
			return &Diff{Path: path, Baseline: Summarize(a), Target: Summarize(b)}
		}
		if len(av) != len(bv) {
			i := min(len(av), len(bv))
			x, y := "<no element>", "<no element>"
			if i < len(av) {
				x = Summarize(av[i])
			}
			if i < len(bv) {
				y = Summarize(bv[i])
			}
			return &Diff{Path: fmt.Sprintf("%s[%d]", path, i), Baseline: x, Target: y}
		}
		for i := range av {
			if d := CompareValues(av[i], bv[i], fmt.Sprintf("%s[%d]", path, i)); d != nil {
				return d
			}
		}
		return nil
	default:
		if reflect.DeepEqual(a, b) {
			return nil
		}
		return &Diff{Path: path, Baseline: Summarize(a), Target: Summarize(b)}
	}
}

// unionKeysSorted 返回两个 map 键的并集，按字典序排序，保证差异定位确定。
func unionKeysSorted(a, b map[string]any) []string {
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}
