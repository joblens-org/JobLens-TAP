package difftest

import (
	"encoding/json"
	"sort"
	"strings"
)

// ApplySortPaths 对已归一化的帧应用路径级数组排序（用例 sort_arrays 字段）。
// paths 为点分对象路径（如 "data.collectors"），从帧根逐段下钻 map 键；
// 仅命中 []any 的声明路径按规范化 JSON 字符串排序（默认关闭、其余数组严格保序）。
// 路径不存在或目标非数组时原样保留，不报错。
func ApplySortPaths(frame any, paths []string) {
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			applySortPath(frame, strings.Split(p, "."))
		}
	}
}

// applySortPath 沿对象键下钻；末段命中数组则原地排序，中途遇到非 map 即放弃。
func applySortPath(v any, segs []string) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	child, ok := m[segs[0]]
	if !ok {
		return
	}
	if len(segs) == 1 {
		if arr, ok := child.([]any); ok {
			sortArrayCanonical(arr)
		}
		return
	}
	applySortPath(child, segs[1:])
}

// sortArrayCanonical 按规范化 JSON 字符串原地稳定排序。
// 键必须与值绑定成 pair 一起移动：若用按原索引预计算的静态 keys 数组，
// sort.SliceStable 交换 arr 元素后 less(i,j) 取到的是错位的键，
// 排序结果将依赖输入顺序（3+ 元素时出错）。
// 必须在白名单剔除之后调用，排序键才不受漂移字段（如 id）影响。
func sortArrayCanonical(arr []any) {
	pairs := make([]sortPair, len(arr))
	for i, e := range arr {
		pairs[i] = sortPair{key: canonicalJSON(e), val: e}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].key < pairs[j].key })
	for i := range pairs {
		arr[i] = pairs[i].val
	}
}

type sortPair struct {
	key string
	val any
}

// canonicalJSON 序列化为规范化字符串（map 按键排序），不截断——
// 排序键截断会引入碰撞，Summarize 才是截断版本。
func canonicalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
