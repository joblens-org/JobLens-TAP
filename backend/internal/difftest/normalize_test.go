package difftest

import (
	"bufio"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeValueDropsWhitelistAtAllDepths(t *testing.T) {
	wl := BuildWhitelist([]string{"request_id"})
	frames, err := NormalizeJSON([]byte(
		`{"id":1,"cursor":"c","timestamp":"t","duration_ms":9,"request_id":"r","keep":{"id":2,"x":1},"arr":[{"id":3},{"y":2}]}`), wl)
	if err != nil {
		t.Fatal(err)
	}
	got := Summarize(frames[0])
	want := `{"arr":[{},{"y":2}],"keep":{"x":1}}`
	if got != want {
		t.Fatalf("normalized = %s, want %s", got, want)
	}
}

func TestNormalizeJSONRejectsInvalidBody(t *testing.T) {
	if _, err := NormalizeJSON([]byte(`{oops`), BuildWhitelist(nil)); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

func TestScanNDJSON(t *testing.T) {
	in := "{\"b\":2,\"a\":1,\"id\":\"x\"}\n\n  \n{\"type\":\"done\",\"id\":\"y\"}\n"
	frames, err := ScanNDJSON(strings.NewReader(in), BuildWhitelist(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2（空行跳过）", len(frames))
	}
	if Summarize(frames[0]) != `{"a":1,"b":2}` {
		t.Fatalf("frame0 = %s, want 键序归一 + id 剔除", Summarize(frames[0]))
	}

	if _, err := ScanNDJSON(strings.NewReader("{\"a\":1}\n{bad\n"), BuildWhitelist(nil)); err == nil {
		t.Fatal("帧内非法 JSON 应报错")
	}
}

func TestScanNDJSONTooLong(t *testing.T) {
	long := strings.Repeat("x", MaxLineBytes+1)
	_, err := ScanNDJSON(strings.NewReader(long), BuildWhitelist(nil))
	if err == nil {
		t.Fatal("超 8MiB 单行应报错")
	}
	if !errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("err = %v, want wrap bufio.ErrTooLong", err)
	}
}

func TestCompareValues(t *testing.T) {
	wl := BuildWhitelist(nil)
	a, _ := NormalizeJSON([]byte(`{"data":{"l":[1,2,{"k":"v"}]}}`), wl)
	b, _ := NormalizeJSON([]byte(`{"data":{"l":[1,2,{"k":"w"}]}}`), wl)
	d := CompareValues(a[0], b[0], "frames[0]")
	if d == nil || d.Path != "frames[0].data.l[2].k" {
		t.Fatalf("diff = %+v, want path frames[0].data.l[2].k", d)
	}

	// 数组长度不同 → 指向多出元素
	x, _ := NormalizeJSON([]byte(`{"l":[1,2,3]}`), wl)
	y, _ := NormalizeJSON([]byte(`{"l":[1,2]}`), wl)
	d = CompareValues(x[0], y[0], "f")
	if d == nil || d.Path != "f.l[2]" || d.Target != "<no element>" {
		t.Fatalf("diff = %+v, want f.l[2] with <no element>", d)
	}

	// 类型不同（对象 vs 数组）
	m, _ := NormalizeJSON([]byte(`{"v":{"a":1}}`), wl)
	n, _ := NormalizeJSON([]byte(`{"v":[1]}`), wl)
	if d := CompareValues(m[0], n[0], "f"); d == nil || d.Path != "f.v" {
		t.Fatalf("diff = %+v, want f.v", d)
	}

	// 数值相等（int64 与 float64 编码差异在 unmarshal 后统一为 float64）
	p, _ := NormalizeJSON([]byte(`{"n":1}`), wl)
	q, _ := NormalizeJSON([]byte(`{"n":1.0}`), wl)
	if d := CompareValues(p[0], q[0], "f"); d != nil {
		t.Fatalf("1 与 1.0 归一化后应相等: %+v", d)
	}
}

func TestSummarizeTruncates(t *testing.T) {
	long := map[string]any{"pad": strings.Repeat("x", 400)}
	s := Summarize(long)
	if len(s) > summarizeLimit+len("...(truncated)") {
		t.Fatalf("摘要未截断: len=%d", len(s))
	}
	if !strings.HasSuffix(s, "...(truncated)") {
		t.Fatalf("摘要应带截断标记: %s…", s[:40])
	}
}
