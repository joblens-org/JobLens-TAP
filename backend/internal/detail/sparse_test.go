package detail

import (
	"reflect"
	"strconv"
	"testing"
)

// objects 遍历嵌套对象（对齐 Python 测试的 objects：只对 dict 递归）。
func objects(value any) []map[string]any {
	var out []map[string]any
	var walk func(any)
	walk = func(v any) {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
			for _, child := range m {
				walk(child)
			}
		}
	}
	walk(value)
	return out
}

func procNode(fields map[string]any) map[string]any {
	inner := map[string]any{}
	for k, v := range fields {
		inner[k] = v
	}
	return map[string]any{"value": map[string]any{"processes": map[string]any{"1": inner}}}
}

func collectField(patches []map[string]any, field string) []any {
	var out []any
	for _, patch := range patches {
		for _, node := range objects(patch) {
			if v, ok := node[field]; ok {
				out = append(out, v)
			}
		}
	}
	return out
}

func mustAdd(t *testing.T, tree *SparseDetailTree, epoch float64, node map[string]any) {
	t.Helper()
	if err := tree.Add(epoch, node); err != nil {
		t.Fatalf("Add(%v): %v", epoch, err)
	}
}

func TestLeafOlderAddsOtherFieldPreservesLatestEpoch(t *testing.T) {
	tree := NewSparseDetailTree(0, 300, 1, NewStateBudget(DefaultDetailLimits()))
	mustAdd(t, tree, 200, procNode(map[string]any{"rchar": []any{20}, "alive": []any{true}, "source": []any{"proc"}}))
	mustAdd(t, tree, 100, procNode(map[string]any{"wchar": []any{10}}))
	mustAdd(t, tree, 150, procNode(map[string]any{"rchar": []any{15}, "wchar": []any{15}}))

	var proc map[string]any
	for _, node := range objects(tree.Build()) {
		if _, ok := node["rchar"]; ok {
			proc = node
			break
		}
	}
	if proc == nil {
		t.Fatal("rchar node missing from build")
	}
	if !reflect.DeepEqual(proc["rchar"], []any{20}) {
		t.Fatalf("rchar=%v, want [20] (older sample must not overwrite)", proc["rchar"])
	}
	if !reflect.DeepEqual(proc["wchar"], []any{15}) {
		t.Fatalf("wchar=%v, want [15]", proc["wchar"])
	}
	if !reflect.DeepEqual(proc["alive"], []any{true}) {
		t.Fatalf("alive=%v, want [true]", proc["alive"])
	}
	if !reflect.DeepEqual(proc["source"], []any{"proc"}) {
		t.Fatalf("source=%v, want [proc]", proc["source"])
	}
}

func TestStateBudgetFirstCellRejectsBeforeInsert(t *testing.T) {
	budget := NewStateBudget(DetailLimits{Paths: 200_000, Cells: 0, StateBytes: 32 << 20})
	tree := NewSparseDetailTree(0, 300, 150, budget)
	err := tree.Add(200, map[string]any{"value": map[string]any{"rchar": []any{1}}})
	if err == nil || err.Error() != "detail_state_budget" {
		t.Fatalf("err=%v, want detail_state_budget", err)
	}
	if _, cells, _ := budget.Used(); cells != 0 {
		t.Fatalf("failed reserve mutated cells=%d", cells)
	}
}

func TestStreamingWatermarkReleasesPublishedNestedCells(t *testing.T) {
	budget := NewStateBudget(DetailLimits{Paths: 200_000, Cells: 1_000_000, StateBytes: 100_000})
	tree := NewSparseDetailTree(0, 100, 100, budget)
	tree.Streaming = true
	for index := 99; index >= 0; index-- {
		procs := map[string]any{}
		for pid := 0; pid < 100; pid++ {
			procs[strconv.Itoa(pid)] = map[string]any{"rchar": []any{float64(index)}}
		}
		mustAdd(t, tree, float64(index), map[string]any{"value": map[string]any{"processes": procs}})
		if patches := tree.Patches(false, false); len(patches) == 0 {
			t.Fatalf("no patches at index %d", index)
		}
	}
	if _, cells, _ := budget.Used(); cells != 100 {
		t.Fatalf("cells=%d, want 100 (published history released)", cells)
	}
}

func TestRootHistogramBudgetLinearInObservedRows(t *testing.T) {
	budget := NewStateBudget(DetailLimits{Paths: 200_000, Cells: 1_000_000, StateBytes: 1_000_000})
	tree := NewSparseDetailTree(0, 100, 949, budget)
	for index := 0; index < 100; index++ {
		row := make([]any, 48)
		for i := range row {
			row[i] = float64(index)
		}
		mustAdd(t, tree, float64(index), map[string]any{"value": map[string]any{"read_hist": []any{row}}})
	}
	_, cells, bytes := budget.Used()
	if cells != 100 {
		t.Fatalf("cells=%d, want 100", cells)
	}
	if bytes >= 1_000_000 {
		t.Fatalf("bytes=%d, want < 1_000_000 (no per-row bucket multiplication)", bytes)
	}
}

func TestHistogramLeadingSlotsAreNullNotZero(t *testing.T) {
	tree := NewSparseDetailTree(0, 100, 10, NewStateBudget(DefaultDetailLimits()))
	mustAdd(t, tree, 50, map[string]any{"value": map[string]any{"read_hist": []any{[]any{7.0, 9.0}}}})
	rows := tree.Build()["value"].(map[string]any)["read_hist"].([]any)
	want := []any{nil, nil, nil, nil, nil, []any{7.0, 9.0}, []any{7.0, 9.0}, []any{7.0, 9.0}, []any{7.0, 9.0}, []any{7.0, 9.0}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows=%v, want leading nulls then forward fill %v", rows, want)
	}
}

func TestWatermarkKeepsSameBucketLatestAndAcceptsDiscoveredFields(t *testing.T) {
	tree := NewSparseDetailTree(0, 100, 2, NewStateBudget(DefaultDetailLimits()))
	tree.Streaming = true
	mustAdd(t, tree, 90, procNode(map[string]any{"rchar": []any{9}}))
	tree.Patches(false, false)

	mustAdd(t, tree, 80, procNode(map[string]any{"rchar": []any{8}, "wchar": []any{8}}))
	patches := tree.Patches(false, false)
	wchars := collectField(patches, "wchar")
	if len(wchars) != 1 || !reflect.DeepEqual(wchars[0], []any{8}) {
		t.Fatalf("wchar patches=%v, want [[8]]", wchars)
	}
	if rchars := collectField(patches, "rchar"); len(rchars) != 0 {
		t.Fatalf("rchar must not re-emit for same bucket: %v", rchars)
	}

	mustAdd(t, tree, 20, procNode(map[string]any{"rchar": []any{2}}))
	patches = tree.Patches(false, false)
	rchars := collectField(patches, "rchar")
	if len(rchars) != 1 || !reflect.DeepEqual(rchars[0], []any{2}) {
		t.Fatalf("rchar after older bucket=%v, want [[2]]", rchars)
	}
}

func TestSparsePathsDedupeAndPatch(t *testing.T) {
	tree := NewSparseDetailTree(0, 100, 2, NewStateBudget(DefaultDetailLimits()))
	mustAdd(t, tree, 50, map[string]any{"files": map[string]any{"paths": []any{"/a", "/b"}}})
	patches := tree.Patches(false, false)
	var paths []any
	for _, patch := range patches {
		for _, node := range objects(patch) {
			if v, ok := node["paths"]; ok {
				paths = v.([]any)
			}
		}
	}
	if !reflect.DeepEqual(paths, []any{"/a", "/b"}) {
		t.Fatalf("paths=%v", paths)
	}
	// 重复观察同一路径不再发补丁
	mustAdd(t, tree, 40, map[string]any{"files": map[string]any{"paths": []any{"/a"}}})
	if patches := tree.Patches(false, false); len(collectField(patches, "paths")) != 0 {
		t.Fatalf("duplicate path re-emitted: %v", patches)
	}
}
