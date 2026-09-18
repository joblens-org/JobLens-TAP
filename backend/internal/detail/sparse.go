package detail

import (
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// sparsePath 判断路径是否属于稀疏（按自身观测轴输出）的分组。
func sparsePath(path []string) bool {
	for _, part := range path {
		if part == "processes" || part == "fileIO" {
			return true
		}
	}
	return false
}

// EstimateLeafBytes 叶值字节的近似计量（对齐 estimate_leaf_bytes，仅用于状态预算）。
func EstimateLeafBytes(value any) int {
	switch v := value.(type) {
	case string:
		return len(v) + 3
	case nil:
		return 4
	case bool:
		return 5
	case int:
		return len(pythonIntRepr(int64(v)))
	case int64:
		return len(pythonIntRepr(v))
	case float64:
		return len(pythonFloatRepr(v))
	case []any:
		total := 2
		for _, item := range v {
			switch t := item.(type) {
			case float64:
				total += len(pythonFloatRepr(t)) + 1
			case int:
				total += len(pythonIntRepr(int64(t))) + 1
			case int64:
				total += len(pythonIntRepr(t)) + 1
			case nil:
				total += 5
			default:
				total += EstimateLeafBytes(item) + 1
			}
		}
		return total
	case map[string]any:
		total := 2
		for key, item := range v {
			total += len(key) + 3 + EstimateLeafBytes(item) + 1
		}
		return total
	}
	return 96
}

func pythonIntRepr(v int64) string { return strconv.FormatInt(v, 10) }

// Cell 稀疏叶的一个观测。
type Cell struct {
	Epoch float64
	Value any
	Size  int
	Index int
}

// Leaf 累加器叶子：cells 按 index 降序（二分查找/插入）。
type Leaf struct {
	Histogram    bool
	Cells        []Cell
	Dirty        []int
	DenseReserve int
}

// Get 按 index 查找（降序数组二分）。
func (l *Leaf) Get(index int) *Cell {
	lo, hi := 0, len(l.Cells)
	for lo < hi {
		mid := (lo + hi) / 2
		if l.Cells[mid].Index > index {
			lo = mid + 1
		} else if l.Cells[mid].Index < index {
			hi = mid
		} else {
			return &l.Cells[mid]
		}
	}
	return nil
}

// Put 原地更新或按序插入。
func (l *Leaf) Put(cell Cell) {
	lo, hi := 0, len(l.Cells)
	for lo < hi {
		mid := (lo + hi) / 2
		if l.Cells[mid].Index > cell.Index {
			lo = mid + 1
		} else if l.Cells[mid].Index < cell.Index {
			hi = mid
		} else {
			l.Cells[mid] = cell
			return
		}
	}
	l.Cells = append(l.Cells, Cell{})
	copy(l.Cells[lo+1:], l.Cells[lo:])
	l.Cells[lo] = cell
}

// Assign 按路径写入嵌套对象（缺失中间层自动创建）。
func Assign(root map[string]any, path []string, value any) {
	node := root
	for _, name := range path[:len(path)-1] {
		child, ok := node[name].(map[string]any)
		if !ok {
			child = map[string]any{}
			node[name] = child
		}
		node = child
	}
	node[path[len(path)-1]] = value
}

type sparseLeafEntry struct {
	Path []string
	Leaf *Leaf
}

type sparseStaticEntry struct {
	Path []string
	Cell Cell
}

// SparseDetailTree 详情专用稀疏桶：仅根汇总补齐网格，动态对象只存真实叶子桶。
type SparseDetailTree struct {
	Start, End float64
	Count      int
	Timestamps []string
	Budget     *StateBudget

	leaves       map[string]*sparseLeafEntry
	statics      map[string]*sparseStaticEntry
	dirtyStatics map[string]bool
	paths        map[string]bool
	dirtyPaths   map[string]bool

	Streaming bool
	watermark int
}

func NewSparseDetailTree(start, end float64, count int, budget *StateBudget) *SparseDetailTree {
	return &SparseDetailTree{
		Start: start, End: end, Count: count,
		Timestamps:   BucketTimestamps(start, end, count),
		Budget:       budget,
		leaves:       map[string]*sparseLeafEntry{},
		statics:      map[string]*sparseStaticEntry{},
		dirtyStatics: map[string]bool{},
		paths:        map[string]bool{},
		dirtyPaths:   map[string]bool{},
		watermark:    count,
	}
}

func joinPath(path []string) string { return strings.Join(path, "\x1f") }

func splitPath(key string) []string { return strings.Split(key, "\x1f") }

// Advance 推进水位并释放已发布（非脏且早于水位）的稀疏嵌套 cell。
func (t *SparseDetailTree) Advance(index int) error {
	if !t.Streaming || index >= t.watermark {
		return nil
	}
	t.watermark = index
	var expired []string
	for key, entry := range t.leaves {
		if !sparsePath(entry.Path) {
			continue
		}
		dirty := map[int]bool{}
		for _, d := range entry.Leaf.Dirty {
			dirty[d] = true
		}
		var retained, removed []Cell
		for _, cell := range entry.Leaf.Cells {
			if cell.Index <= index || dirty[cell.Index] {
				retained = append(retained, cell)
			} else {
				removed = append(removed, cell)
			}
		}
		if len(removed) == 0 {
			continue
		}
		removedBytes := 0
		for _, cell := range removed {
			removedBytes += cell.Size
		}
		if err := t.Budget.Reserve(0, -len(removed), int64(-removedBytes)); err != nil {
			return err
		}
		entry.Leaf.Cells = retained
		if len(retained) == 0 {
			expired = append(expired, key)
		}
	}
	for _, key := range expired {
		entry := t.leaves[key]
		delete(t.leaves, key)
		pathBytes := 0
		for _, part := range entry.Path {
			pathBytes += len(part)
		}
		if err := t.Budget.Reserve(-1, 0, int64(-(pathBytes + 192))); err != nil {
			return err
		}
	}
	return nil
}

type leafKV struct {
	path  []string
	value any
}

func (t *SparseDetailTree) walk(node map[string]any, path []string) []leafKV {
	var out []leafKV
	for _, name := range sortedKeys(node) {
		if name == "timestamp" {
			continue
		}
		value := node[name]
		next := append(append([]string{}, path...), name)
		if child, ok := value.(map[string]any); ok {
			out = append(out, t.walk(child, next)...)
		} else {
			out = append(out, leafKV{path: next, value: value})
		}
	}
	return out
}

// Add 记录一个时间点的嵌套对象：稀疏叶存真实桶，静态/标量走 statics。
func (t *SparseDetailTree) Add(epoch float64, node map[string]any) error {
	index := BucketIndex(epoch, t.Start, t.End, t.Count)
	if err := t.Advance(index); err != nil {
		return err
	}
	for _, kv := range t.walk(node, nil) {
		path, value := kv.path, kv.value
		name := path[len(path)-1]
		size := EstimateLeafBytes(value) + 96
		if list, ok := value.([]any); ok && name == "paths" {
			for _, item := range list {
				if s, ok := item.(string); ok && !t.paths[s] {
					if err := t.Budget.Reserve(1, 0, int64(len(s)+96)); err != nil {
						return err
					}
					t.paths[s] = true
					t.dirtyPaths[s] = true
				}
			}
			continue
		}
		list, isList := value.([]any)
		kind := ""
		if isList {
			kind = LeafKind(name, value)
		}
		if isList && kind != "static" {
			key := joinPath(path)
			entry := t.leaves[key]
			if entry == nil {
				pathBytes := 0
				for _, part := range path {
					pathBytes += len(part)
				}
				denseBytes := 0
				if !sparsePath(path) {
					denseBytes = t.Count * 16
				}
				if err := t.Budget.Reserve(1, 0, int64(pathBytes+192+denseBytes)); err != nil {
					return err
				}
				entry = &sparseLeafEntry{Path: path, Leaf: &Leaf{Histogram: kind == "histogram"}}
				t.leaves[key] = entry
			}
			var (
				hasPrev   bool
				prevEpoch float64
				prevSize  int
				prevValue any
			)
			if p := entry.Leaf.Get(index); p != nil {
				hasPrev, prevEpoch, prevSize, prevValue = true, p.Epoch, p.Size, p.Value
			}
			if hasPrev && epoch < prevEpoch {
				continue
			}
			if !sparsePath(path) && entry.Leaf.Histogram {
				expanded := size * t.Count
				if expanded > entry.Leaf.DenseReserve {
					if err := t.Budget.Reserve(0, 0, int64(expanded-entry.Leaf.DenseReserve)); err != nil {
						return err
					}
					entry.Leaf.DenseReserve = expanded
				}
			}
			var actual any = value
			if len(list) == 1 {
				actual = list[0]
			}
			newCells := 0
			if !hasPrev {
				newCells = 1
			}
			if err := t.Budget.Reserve(0, newCells, int64(size-prevSize)); err != nil {
				return err
			}
			entry.Leaf.Put(Cell{Epoch: epoch, Value: actual, Size: size, Index: index})
			if !hasPrev || !reflect.DeepEqual(prevValue, actual) {
				if !containsInt(entry.Leaf.Dirty, index) {
					entry.Leaf.Dirty = append(entry.Leaf.Dirty, index)
				}
			}
			continue
		}
		key := joinPath(path)
		var (
			hasPrev   bool
			prevEpoch float64
			prevSize  int
			prevValue any
		)
		if prev := t.statics[key]; prev != nil {
			hasPrev, prevEpoch, prevSize, prevValue = true, prev.Cell.Epoch, prev.Cell.Size, prev.Cell.Value
		}
		if hasPrev && epoch < prevEpoch {
			continue
		}
		newCells := 0
		if !hasPrev {
			newCells = 1
		}
		if err := t.Budget.Reserve(newCells, 0, int64(size-prevSize)); err != nil {
			return err
		}
		t.statics[key] = &sparseStaticEntry{Path: path, Cell: Cell{Epoch: epoch, Value: value, Size: size}}
		if !hasPrev || !reflect.DeepEqual(prevValue, value) {
			t.dirtyStatics[key] = true
		}
	}
	return nil
}

func (t *SparseDetailTree) rows(leaf *Leaf, indices []int) []any {
	if !leaf.Histogram {
		rows := make([]any, 0, len(indices))
		for _, index := range indices {
			if cell := leaf.Get(index); cell != nil {
				rows = append(rows, cell.Value)
			} else {
				rows = append(rows, nil)
			}
		}
		return rows
	}
	first := leaf.Cells[0].Value
	var last any
	if firstList, ok := first.([]any); ok {
		zero := make([]any, len(firstList))
		for i := range zero {
			zero[i] = 0.0
		}
		last = zero
	} else {
		last = []any{}
	}
	rows := make([]any, 0, len(indices))
	for _, index := range indices {
		if cell := leaf.Get(index); cell != nil {
			last = cell.Value
		}
		rows = append(rows, last)
	}
	return rows
}

// Patches 输出补丁序列：快照（全网格）/增量（脏索引）。snapshot 不清脏状态。
func (t *SparseDetailTree) Patches(snapshot, final bool) []map[string]any {
	root := map[string]any{"timestamp": stringsToAny(t.Timestamps)}
	groupKeys := []string{}
	groups := map[string][]*sparseLeafEntry{}
	for _, key := range sortedLeafKeys(t.leaves) {
		entry := t.leaves[key]
		if !sparsePath(entry.Path) {
			if entry.Leaf.Histogram && !(snapshot || final) {
				continue
			}
			if snapshot || len(entry.Leaf.Dirty) > 0 || (final && entry.Leaf.Histogram) {
				Assign(root, entry.Path, t.rows(entry.Leaf, intRange(t.Count)))
				Assign(root, append(copyPath(entry.Path[:len(entry.Path)-1]), "timestamp"), stringsToAny(t.Timestamps))
			}
			if !snapshot {
				entry.Leaf.Dirty = nil
			}
			continue
		}
		if snapshot || len(entry.Leaf.Dirty) > 0 {
			parentKey := joinPath(entry.Path[:len(entry.Path)-1])
			if _, ok := groups[parentKey]; !ok {
				groupKeys = append(groupKeys, parentKey)
			}
			groups[parentKey] = append(groups[parentKey], entry)
		}
	}
	var out []map[string]any
	if len(root) > 1 {
		out = append(out, root)
	}
	for _, parentKey := range groupKeys {
		axes := map[string][]*sparseLeafEntry{}
		axisOrder := []string{}
		axisIndices := map[string][]int{}
		for _, entry := range groups[parentKey] {
			var indices []int
			if snapshot {
				for _, cell := range entry.Leaf.Cells {
					indices = append(indices, cell.Index)
				}
				sort.Ints(indices)
			} else {
				indices = append(indices, entry.Leaf.Dirty...)
			}
			key := joinInts(indices)
			if _, ok := axes[key]; !ok {
				axisOrder = append(axisOrder, key)
				axisIndices[key] = indices
			}
			axes[key] = append(axes[key], entry)
		}
		for _, key := range axisOrder {
			indices := axisIndices[key]
			axis := make([]any, len(indices))
			for i, idx := range indices {
				axis[i] = t.Timestamps[idx]
			}
			patch := map[string]any{"timestamp": []any{}}
			Assign(patch, append(splitPath(parentKey), "timestamp"), axis)
			for _, entry := range axes[key] {
				values := []any{}
				for _, idx := range indices {
					if cell := entry.Leaf.Get(idx); cell != nil {
						values = append(values, cell.Value)
					}
				}
				Assign(patch, entry.Path, values)
				if !snapshot {
					entry.Leaf.Dirty = nil
				}
			}
			out = append(out, patch)
		}
	}
	staticKeysList := []string{}
	if snapshot {
		for key := range t.statics {
			staticKeysList = append(staticKeysList, key)
		}
	} else {
		for key := range t.dirtyStatics {
			staticKeysList = append(staticKeysList, key)
		}
	}
	sort.Slice(staticKeysList, func(i, j int) bool {
		return lessPath(splitPath(staticKeysList[i]), splitPath(staticKeysList[j]))
	})
	for _, key := range staticKeysList {
		entry := t.statics[key]
		var metadataAxis []any
		if sparsePath(entry.Path) || containsStr(entry.Path, "fileMeta") {
			metadataAxis = []any{isoFormatUTC(entry.Cell.Epoch)}
		} else {
			metadataAxis = stringsToAny(t.Timestamps)
		}
		patch := map[string]any{"timestamp": []any{}}
		Assign(patch, append(copyPath(entry.Path[:len(entry.Path)-1]), "timestamp"), metadataAxis)
		Assign(patch, entry.Path, entry.Cell.Value)
		out = append(out, patch)
	}
	pathsSet := t.dirtyPaths
	if snapshot {
		pathsSet = t.paths
	}
	if len(pathsSet) > 0 {
		out = append(out, map[string]any{
			"timestamp": []any{},
			"value":     map[string]any{"paths": stringsToAny(sortedKeysBool(pathsSet))},
		})
	}
	if !snapshot {
		t.dirtyStatics = map[string]bool{}
		t.dirtyPaths = map[string]bool{}
	}
	return out
}

// Build 合并快照补丁为完整网格（不消耗脏状态）。
func (t *SparseDetailTree) Build() map[string]any {
	root := map[string]any{"timestamp": stringsToAny(t.Timestamps)}
	for _, patch := range t.Patches(true, false) {
		mergePatch(root, withoutKey(patch, "timestamp"))
	}
	return root
}

func intRange(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, ",")
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func copyPath(path []string) []string { return append([]string{}, path...) }

func lessPath(a, b []string) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

func stringsToAny(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeysBool(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedLeafKeys(m map[string]*sparseLeafEntry) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
