package detail

import (
	"strings"
	"testing"
)

func TestMergePatchDeepMergeAndScalarOverride(t *testing.T) {
	target := map[string]any{"a": map[string]any{"x": 1.0}, "b": 1.0}
	source := map[string]any{"a": map[string]any{"y": 2.0}, "b": 3.0, "c": nil}
	mergePatch(target, source)
	inner := target["a"].(map[string]any)
	if inner["x"] != 1.0 || inner["y"] != 2.0 {
		t.Fatalf("deep merge lost keys: %+v", inner)
	}
	if target["b"] != 3.0 {
		t.Fatalf("scalar not overridden: %v", target["b"])
	}
	if v, ok := target["c"]; !ok || v != nil {
		t.Fatalf("null must be assigned directly: %v", target["c"])
	}
}

func TestCompatibleSharedKeys(t *testing.T) {
	if !compatible(map[string]any{"a": 1.0}, map[string]any{"a": 1.0, "b": 2.0}) {
		t.Fatal("equal shared key must be compatible")
	}
	if compatible(map[string]any{"a": 1.0}, map[string]any{"a": 2.0}) {
		t.Fatal("differing scalar must be incompatible")
	}
	if compatible(
		map[string]any{"a": map[string]any{"x": 1.0}},
		map[string]any{"a": map[string]any{"x": 2.0}},
	) {
		t.Fatal("nested difference must be incompatible")
	}
	if !compatible(
		map[string]any{"a": map[string]any{"x": 1.0}},
		map[string]any{"a": map[string]any{"x": 1.0, "y": 2.0}},
	) {
		t.Fatal("nested compatible superset must pass")
	}
}

func TestPackedSectionsMergesCompatiblePatches(t *testing.T) {
	header := map[string]any{"output": "job_io", "section": "io"}
	patches := []map[string]any{
		{"timestamp": []any{"t1"}, "fileIO": map[string]any{"a": 1.0}},
		{"timestamp": []any{"t2"}, "fileIO": map[string]any{"b": 2.0}},
	}
	var frames [][]byte
	if err := packedSections(header, patches, func(f []byte) error { frames = append(frames, f); return nil }); err != nil {
		t.Fatalf("packedSections: %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("frames=%d, want merged 1", len(frames))
	}
	if !strings.Contains(string(frames[0]), `"timestamp":["t1","t2"]`) {
		t.Fatalf("axis not union-sorted: %s", frames[0])
	}
}

func TestPackedSectionsFlushesOnIncompatible(t *testing.T) {
	header := map[string]any{"output": "job_io", "section": "io"}
	patches := []map[string]any{
		{"timestamp": []any{"t1"}, "x": 1.0},
		{"timestamp": []any{"t2"}, "x": 2.0},
	}
	var frames [][]byte
	if err := packedSections(header, patches, func(f []byte) error { frames = append(frames, f); return nil }); err != nil {
		t.Fatalf("packedSections: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("frames=%d, want flush into 2", len(frames))
	}
}

func TestPackedSectionsSizeBudgetFlush(t *testing.T) {
	header := map[string]any{"output": "job_io", "section": "io"}
	bulk := strings.Repeat("y", 100*1024)
	patches := []map[string]any{
		{"timestamp": []any{"t1"}, "blob": bulk},
		{"timestamp": []any{"t2"}, "blob": bulk},
		{"timestamp": []any{"t3"}, "blob": bulk},
	}
	var frames [][]byte
	if err := packedSections(header, patches, func(f []byte) error { frames = append(frames, f); return nil }); err != nil {
		t.Fatalf("packedSections: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("frames=%d, want size-budget flush into 2", len(frames))
	}
	for i, f := range frames {
		if len(f) > FrameBytes {
			t.Fatalf("frame %d size=%d > FRAME_BYTES", i, len(f))
		}
	}
}
