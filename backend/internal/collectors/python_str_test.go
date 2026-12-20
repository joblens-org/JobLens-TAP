package collectors

import "testing"

// TestPythonStrNumberForms 钉死 pythonStr 的 key 形式：JSON 整数在 Go 解码为
// float64，必须输出十进制整数而非科学计数法（真实数据对拍暴露：pid 1655140
// 曾被 fmt.Sprint 写成 "1.65514e+06"，与 Python str(int) 不一致）。
func TestPythonStrNumberForms(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"大整数浮点", float64(1655140), "1655140"},
		{"零", float64(0), "0"},
		{"负整数浮点", float64(-42), "-42"},
		{"百万级", float64(9999999), "9999999"},
		{"非整数浮点", 1655140.5, "1655140.5"},
		{"整型", 7, "7"},
		{"int64", int64(8), "8"},
		{"字符串", "abc", "abc"},
		{"空值", nil, ""},
		{"布尔真", true, "True"},
		{"布尔假", false, "False"},
	}
	for _, tc := range cases {
		if got := pythonStr(tc.in); got != tc.want {
			t.Errorf("%s: pythonStr(%v) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestNewIoPidKeyUsesIntegerForm fileIO 的 pid 键在真实数据（大 pid）下与 Python 一致。
func TestNewIoPidKeyUsesIntegerForm(t *testing.T) {
	tr := NewIoTransform{}
	acc := tr.Init()
	// ES/TAP 记录经 JSON 解码后 pid 为 float64（生产形态）
	tr.Accumulate(acc, "2026-09-17T10:00:00+0800", map[string]any{
		"job_total": map[string]any{"rchar": 1},
		"files": []any{
			map[string]any{
				"path": "/bes3fs/data/x.dst", "pos": float64(1655140),
				"total":     map[string]any{"rchar": 8776048616},
				"processes": []any{map[string]any{"pid": float64(1655140), "rchar": 8776048616}},
			},
		},
	}, nil)
	out := tr.Finalize(acc)
	value := anyMap(t, out["value"])
	fileIO := anyMap(t, value["fileIO"])
	entry := anyMap(t, fileIO["/bes3fs/data/x.dst"])
	if _, ok := entry["1655140"]; !ok {
		keys := make([]string, 0, len(entry))
		for k := range entry {
			keys = append(keys, k)
		}
		t.Fatalf("pid 键不是整数形式：keys=%v", keys)
	}
	if _, bad := entry["1.65514e+06"]; bad {
		t.Fatal("pid 键退化为科学计数法（对齐 Python str(int) 失败）")
	}
	// fileMeta 的 size（pos 透传）同样不应变形
	fileMeta := anyMap(t, value["fileMeta"])
	meta := anyMap(t, fileMeta["/bes3fs/data/x.dst"])
	if got := meta["size"]; got != float64(1655140) {
		t.Fatalf("fileMeta.size=%v, want 1655140", got)
	}
}
