package detail

import (
	"reflect"
	"sort"
)

// mergePatch 深度合并：冲突标量覆盖，null 直接赋值（无 RFC 7396 删除语义）。
func mergePatch(target, source map[string]any) {
	for key, value := range source {
		previous := target[key]
		if dict, isDict := value.(map[string]any); isDict {
			if prevDict, prevIsDict := previous.(map[string]any); prevIsDict {
				mergePatch(prevDict, dict)
				continue
			}
		}
		target[key] = value
	}
}

// compatible 公共键的值必须相等（dict 递归比较），否则补丁不得合并。
func compatible(left, right map[string]any) bool {
	for key, old := range left {
		newValue, ok := right[key]
		if !ok {
			continue
		}
		if oldDict, isDict := old.(map[string]any); isDict {
			if newDict, ok := newValue.(map[string]any); ok {
				if !compatible(oldDict, newDict) {
					return false
				}
				continue
			}
		}
		if !reflect.DeepEqual(old, newValue) {
			return false
		}
	}
	return true
}

// packedSections 把小补丁合并成有界帧（合并预算 FrameBytes-1024）；
// 同对象不同轴/值不兼容时先交付旧帧；时间轴取并集排序。
func packedSections(header map[string]any, patches []map[string]any, emit func([]byte) error) error {
	pending := map[string]any{}
	size := len(line("section", header))
	for _, patch := range patches {
		incoming := withoutKey(patch, "timestamp")
		existing := withoutKey(pending, "timestamp")
		patchSize := len(line("section", patch))
		if len(pending) > 0 && (size+patchSize > FrameBytes-1024 || !compatible(existing, incoming)) {
			if err := sectionFrames(withPayload(header, pending), emit); err != nil {
				return err
			}
			pending = map[string]any{}
			size = len(line("section", header))
		}
		previousAxis := any([]any{})
		if ts, ok := pending["timestamp"]; ok {
			previousAxis = ts
		}
		newAxis := any([]any{})
		if ts, ok := patch["timestamp"]; ok {
			newAxis = ts
		}
		mergePatch(pending, incoming)
		if prevList, ok := previousAxis.([]any); ok {
			if newList, ok := newAxis.([]any); ok {
				seen := map[string]bool{}
				for _, stamp := range prevList {
					if s, ok := stamp.(string); ok {
						seen[s] = true
					}
				}
				for _, stamp := range newList {
					if s, ok := stamp.(string); ok {
						seen[s] = true
					}
				}
				axis := make([]any, 0, len(seen))
				for s := range seen {
					axis = append(axis, s)
				}
				sort.Slice(axis, func(i, j int) bool { return axis[i].(string) < axis[j].(string) })
				pending["timestamp"] = axis
			}
		}
		size += patchSize
	}
	if len(pending) > 0 {
		return sectionFrames(withPayload(header, pending), emit)
	}
	return nil
}

func withoutKey(m map[string]any, key string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != key {
			out[k] = v
		}
	}
	return out
}

func withPayload(header, payload map[string]any) map[string]any {
	out := make(map[string]any, len(header)+1)
	for k, v := range header {
		out[k] = v
	}
	out["payload"] = payload
	return out
}
