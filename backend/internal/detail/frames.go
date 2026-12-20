package detail

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"sync"
)

// 帧与预算常量（对齐 detail_frames.py）。
const (
	FrameBytes    = 256 * 1024
	OutboundBytes = 128 * 1024 * 1024
	TerminalBytes = FrameBytes
)

// DetailLimits 状态预算上限（对齐 detail_frames.DetailLimits；管线实际取
// StreamSettings 的 64MiB 形态，裸默认 32MiB）。
type DetailLimits struct {
	Paths      int
	Cells      int
	StateBytes int64
}

// DefaultDetailLimits 对齐 detail_frames.DEFAULT_LIMITS。
func DefaultDetailLimits() DetailLimits {
	return DetailLimits{Paths: 200_000, Cells: 1_000_000, StateBytes: 32 * 1024 * 1024}
}

// StateBudget 共享可变计数器：在插入路径或真实单元格之前预约空间（超限 detail_state_budget）。
type StateBudget struct {
	mu     sync.Mutex
	limits DetailLimits
	paths  int
	cells  int
	bytes  int64
}

func NewStateBudget(limits DetailLimits) *StateBudget {
	return &StateBudget{limits: limits}
}

// Reserve 预约空间；超限返回 detail_state_budget（不改变计数）。
func (b *StateBudget) Reserve(paths, cells int, size int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paths+paths > b.limits.Paths || b.cells+cells > b.limits.Cells ||
		b.bytes+size > b.limits.StateBytes {
		return newProtocolError("detail_state_budget")
	}
	b.paths += paths
	b.cells += cells
	b.bytes += size
	return nil
}

// Used 当前占用（可观测性输出 retained_paths/retained_cells/retained_bytes）。
func (b *StateBudget) Used() (paths, cells int, bytes int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.paths, b.cells, b.bytes
}

// OutboundBudget 出站预算：单帧 > FrameBytes → detail_frame_budget；
// 累计超过 OutboundBytes-TerminalBytes（为终止帧留余量）→ detail_outbound_budget。
type OutboundBudget struct {
	mu    sync.Mutex
	bytes int64
}

func (b *OutboundBudget) Accept(frame []byte) ([]byte, error) {
	if len(frame) > FrameBytes {
		return nil, newProtocolError("detail_frame_budget")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bytes+int64(len(frame)) > OutboundBytes-TerminalBytes {
		return nil, newProtocolError("detail_outbound_budget")
	}
	b.bytes += int64(len(frame))
	return frame, nil
}

// Used 已接受的出站字节数。
func (b *OutboundBudget) Used() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes
}

// lineFrame 帧的线上形状：type 在前、data 在后（对齐 Python dict 构造序）。
type lineFrame struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

// line 编码一帧 NDJSON：紧凑分隔符、不转义 HTML、保留 UTF-8
// （对齐 json.dumps(..., ensure_ascii=False, separators=(",", ":")) + "\n"）。
// 数据均来自 JSON 解码或内部构造，编码不会失败。
func line(kind string, data map[string]any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(lineFrame{Type: kind, Data: data}); err != nil {
		return nil
	}
	return buf.Bytes()
}

// sectionFrames 把 section 数据编码为 1..N 帧：整帧 ≤FrameBytes 直发；
// 超限对 payload 递归切分，后续帧带 mode:"merge"（首帧保留原 mode）。
func sectionFrames(data map[string]any, emit func([]byte) error) error {
	first := true
	return sectionLeaves(data, func(leaf map[string]any, encoded []byte) error {
		if first {
			first = false
			return emit(encoded)
		}
		merged := make(map[string]any, len(leaf)+1)
		for k, v := range leaf {
			merged[k] = v
		}
		merged["mode"] = "merge"
		return emit(line("section", merged))
	})
}

func sectionLeaves(data map[string]any, yield func(map[string]any, []byte) error) error {
	encoded := line("section", data)
	if len(encoded) <= FrameBytes {
		return yield(data, encoded)
	}
	payload, ok := data["payload"].(map[string]any)
	if !ok {
		return newProtocolError("detail_indivisible_value")
	}
	parts, err := pieces(payload, nil)
	if err != nil {
		return err
	}
	for _, part := range parts {
		next := make(map[string]any, len(data))
		for k, v := range data {
			next[k] = v
		}
		next["payload"] = part
		if err := sectionLeaves(next, yield); err != nil {
			return err
		}
	}
	return nil
}

// pieces 按结构切分不可整发的 payload（对齐 _pieces）。
// Python 按 dict 插入序切分；Go 的 map 无序，这里按键名排序保证确定性
// （超帧切分边界可能与 Python 不同，归一化 deep-equal 对拍不受影响）。
func pieces(node map[string]any, inherited any) ([]map[string]any, error) {
	axis := inherited
	if axis == nil {
		axis = []any{}
	}
	stampValue, hasStamp := node["timestamp"]
	if hasStamp {
		axis = stampValue
	}

	keys := make([]string, 0, len(node))
	for k := range node {
		if k != "timestamp" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	if len(keys) > 1 {
		middle := len(keys) / 2
		left := make(map[string]any, middle+1)
		right := make(map[string]any, len(keys)-middle+1)
		if hasStamp {
			left["timestamp"] = stampValue
			right["timestamp"] = stampValue
		}
		for _, k := range keys[:middle] {
			left[k] = node[k]
		}
		for _, k := range keys[middle:] {
			right[k] = node[k]
		}
		return []map[string]any{left, right}, nil
	}
	if len(keys) == 1 {
		key := keys[0]
		switch value := node[key].(type) {
		case map[string]any:
			parts, err := pieces(value, axis)
			if err != nil {
				return nil, err
			}
			sharedAxis := key == "value" || key == "summary"
			if sharedAxis {
				if childAxis, ok := value["timestamp"]; ok {
					sharedAxis = reflect.DeepEqual(childAxis, axis)
				}
			}
			out := make([]map[string]any, 0, len(parts))
			for _, part := range parts {
				item := map[string]any{key: part}
				if hasStamp {
					parentAxis := axis
					if sharedAxis {
						if pa, ok := part["timestamp"]; ok {
							parentAxis = pa
						}
					}
					item = map[string]any{"timestamp": parentAxis, key: part}
				}
				out = append(out, item)
			}
			return out, nil
		case []any:
			if axisList, ok := axis.([]any); ok && len(value) == len(axisList) && len(axisList) > 1 && key != "paths" {
				middle := len(axisList) / 2
				return []map[string]any{
					{"timestamp": axisList[:middle], key: value[:middle]},
					{"timestamp": axisList[middle:], key: value[middle:]},
				}, nil
			}
			if key == "paths" && len(value) > 1 {
				middle := len(value) / 2
				return []map[string]any{
					{"timestamp": axis, key: value[:middle]},
					{"timestamp": axis, key: value[middle:]},
				}, nil
			}
		}
	}
	return nil, newProtocolError("detail_indivisible_value")
}
