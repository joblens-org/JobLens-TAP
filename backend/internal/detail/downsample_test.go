package detail

import "testing"

// 窗口 [0, 100)，4 桶（每桶 25s）。
const (
	dsStart = 0.0
	dsEnd   = 100.0
	dsCount = 4
)

func TestBucketIndex(t *testing.T) {
	if got := BucketIndex(0.0, 0.0, 100.0, 4); got != 0 {
		t.Fatalf("0.0 -> %d", got)
	}
	if got := BucketIndex(24.9, 0.0, 100.0, 4); got != 0 {
		t.Fatalf("24.9 -> %d", got)
	}
	if got := BucketIndex(25.0, 0.0, 100.0, 4); got != 1 {
		t.Fatalf("25.0 -> %d", got)
	}
	if got := BucketIndex(99.0, 0.0, 100.0, 4); got != 3 {
		t.Fatalf("99.0 -> %d", got)
	}
	if got := BucketIndex(999.0, 0.0, 100.0, 4); got != 3 {
		t.Fatalf("999.0 clamp -> %d", got)
	}
}

func TestBucketTimestampsAreWindowRelativeGrid(t *testing.T) {
	got := BucketTimestamps(dsStart, dsEnd, dsCount)
	want := []string{
		"1970-01-01T00:00:00+00:00",
		"1970-01-01T00:00:25+00:00",
		"1970-01-01T00:00:50+00:00",
		"1970-01-01T00:01:15+00:00",
	}
	if len(got) != len(want) {
		t.Fatalf("len=%d", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ts[%d]=%q, want %q", i, got[i], want[i])
		}
	}
}

func TestGaugeMinMaxPerBucket(t *testing.T) {
	g := NewGaugeSeries(0.0, 100.0, 4)
	g.Add(1.0, floatp(10.0))
	g.Add(2.0, floatp(30.0))
	g.Add(30.0, floatp(5.0))
	payload := g.Payload()
	minValues := payload["min"].([]any)
	maxValues := payload["max"].([]any)
	wantMin := []any{10.0, 5.0, nil, nil}
	wantMax := []any{30.0, 5.0, nil, nil}
	for i := range wantMin {
		if minValues[i] != wantMin[i] || maxValues[i] != wantMax[i] {
			t.Fatalf("bucket %d: min=%v max=%v", i, minValues[i], maxValues[i])
		}
	}
}

func floatp(v float64) *float64 { return &v }

func TestLeafKindResolution(t *testing.T) {
	cases := []struct {
		key   string
		value any
		want  string
	}{
		{"rchar_speed", []any{1.0}, "gauge"},
		{"read_bytes_total", []any{1.0}, "counter"},
		{"ops_total", []any{1.0}, "counter"},
		{"calls", []any{1.0}, "counter"},
		{"read_hist", []any{[]any{1.0}}, "histogram"},
		{"paths", []any{"/a", "/b"}, "static"},
		{"source", []any{"ephemeral"}, "last"},
		{"alive", []any{true}, "last"},
	}
	for _, tc := range cases {
		if got := LeafKind(tc.key, tc.value); got != tc.want {
			t.Fatalf("LeafKind(%q)=%q, want %q", tc.key, got, tc.want)
		}
	}
}
