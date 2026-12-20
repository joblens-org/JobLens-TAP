package detail

import (
	"strings"
	"testing"
)

// 帧编码与 Python 同形：紧凑分隔符、不转义 HTML、UTF-8 原样。
// 键序为 Go map 的字典序（Python 为插入序），解析后等价，归一化对拍不受影响。
func TestLineEncodesPythonCompatibleJSON(t *testing.T) {
	got := string(line("section", map[string]any{"a": "<b>&c", "cn": "中文"}))
	want := `{"type":"section","data":{"a":"<b>&c","cn":"中文"}}` + "\n"
	if got != want {
		t.Fatalf("line=\n%q\nwant\n%q", got, want)
	}
}

func TestStateBudgetReserveLimits(t *testing.T) {
	b := NewStateBudget(DetailLimits{Paths: 2, Cells: 3, StateBytes: 100})
	if err := b.Reserve(1, 1, 50); err != nil {
		t.Fatalf("reserve 1: %v", err)
	}
	if err := b.Reserve(1, 1, 50); err != nil {
		t.Fatalf("reserve 2 (exact limit): %v", err)
	}
	if err := b.Reserve(1, 0, 0); err == nil || err.Error() != "detail_state_budget" {
		t.Fatalf("paths over: %v", err)
	}
	if err := b.Reserve(0, 2, 0); err == nil || err.Error() != "detail_state_budget" {
		t.Fatalf("cells over: %v", err)
	}
	if err := b.Reserve(0, 0, 1); err == nil || err.Error() != "detail_state_budget" {
		t.Fatalf("bytes over: %v", err)
	}
	paths, cells, bytes := b.Used()
	if paths != 2 || cells != 2 || bytes != 100 {
		t.Fatalf("failed reserve mutated counters: %d/%d/%d", paths, cells, bytes)
	}
}

func TestOutboundBudgetLimits(t *testing.T) {
	b := &OutboundBudget{}
	if _, err := b.Accept(make([]byte, FrameBytes+1)); err == nil || err.Error() != "detail_frame_budget" {
		t.Fatalf("oversized frame: %v", err)
	}
	big := make([]byte, FrameBytes)
	total := 0
	for total+FrameBytes <= OutboundBytes-TerminalBytes {
		if _, err := b.Accept(big); err != nil {
			t.Fatalf("accept at %d: %v", total, err)
		}
		total += FrameBytes
	}
	if _, err := b.Accept(big); err == nil || err.Error() != "detail_outbound_budget" {
		t.Fatalf("outbound over: %v", err)
	}
	if b.Used() != int64(total) {
		t.Fatalf("used=%d, want %d", b.Used(), total)
	}
}

func TestSectionFramesSplitsOversizedPayload(t *testing.T) {
	const n = 40000
	ts := make([]any, n)
	vals := make([]any, n)
	for i := 0; i < n; i++ {
		ts[i] = "2026-01-01T00:00:00Z"
		vals[i] = float64(i)
	}
	data := map[string]any{
		"output":  "job_cpu",
		"payload": map[string]any{"timestamp": ts, "value": vals},
	}
	var frames [][]byte
	if err := sectionFrames(data, func(f []byte) error { frames = append(frames, f); return nil }); err != nil {
		t.Fatalf("sectionFrames: %v", err)
	}
	if len(frames) < 2 {
		t.Fatalf("frames=%d, want split", len(frames))
	}
	for i, f := range frames {
		if len(f) > FrameBytes {
			t.Fatalf("frame %d size=%d > FRAME_BYTES", i, len(f))
		}
		if i > 0 && !strings.Contains(string(f), `"mode":"merge"`) {
			t.Fatalf("frame %d missing merge mode", i)
		}
	}
	if strings.Contains(string(frames[0]), `"mode":"merge"`) {
		t.Fatal("first frame must keep original mode")
	}
}

func TestSectionFramesIndivisibleValue(t *testing.T) {
	data := map[string]any{
		"output":  "job_cpu",
		"payload": map[string]any{"huge": strings.Repeat("x", FrameBytes+1024)},
	}
	err := sectionFrames(data, func(f []byte) error { return nil })
	if err == nil || err.Error() != "detail_indivisible_value" {
		t.Fatalf("err=%v, want detail_indivisible_value", err)
	}
}

func TestEmitFramesSplitsBlobPerFrame(t *testing.T) {
	// 出站预算按单帧计量：多帧 blob 必须逐帧发出（整块会被误判为超限帧）。
	blob := append(line("meta", map[string]any{"x": 1}), line("done", map[string]any{"y": 2})...)
	var got [][]byte
	if err := emitFrames(blob, func(frame []byte) error {
		got = append(got, append([]byte(nil), frame...))
		return nil
	}); err != nil {
		t.Fatalf("emitFrames: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("frames=%d, want 2", len(got))
	}
	for i, frame := range got {
		if len(frame) == 0 || frame[len(frame)-1] != '\n' {
			t.Fatalf("frame %d 未以换行结束: %q", i, frame)
		}
	}
	if string(got[0]) != string(line("meta", map[string]any{"x": 1})) {
		t.Fatalf("frame0=%q", got[0])
	}
}
