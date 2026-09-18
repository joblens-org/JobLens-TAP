package detail

import (
	"strings"
	"testing"
	"time"
)

func intp(v int) *int { return &v }

// baseChart 对齐 test_chart_request_model.py 的 _chart_body("a")。
func baseChart() *ChartRequest {
	return &ChartRequest{
		ChartID:       "a",
		Outputs:       map[string]string{"job_cpu": "resources"},
		From:          "2026-01-01T00:00:00Z",
		To:            "2026-01-01T00:01:00Z",
		BucketWidthMS: intp(1000),
		TargetPoints:  intp(100),
		Mode:          "auto",
	}
}

func TestChartRequestAcceptsValidAutoRawBucketVariants(t *testing.T) {
	auto := baseChart()
	if err := auto.Validate(); err != nil {
		t.Fatalf("auto: %v", err)
	}
	raw := baseChart()
	raw.Mode, raw.BucketWidthMS, raw.TargetPoints = "raw", nil, nil
	if err := raw.Validate(); err != nil {
		t.Fatalf("raw without width/points: %v", err)
	}
	rawWithWidth := baseChart()
	rawWithWidth.Mode, rawWithWidth.TargetPoints = "raw", nil
	if err := rawWithWidth.Validate(); err != nil {
		t.Fatalf("raw with width: %v", err)
	}
	bucket := baseChart()
	bucket.Mode, bucket.TargetPoints = "bucket", nil
	if err := bucket.Validate(); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	withMetrics := baseChart()
	withMetrics.Metrics = []string{"job_cpu"}
	if err := withMetrics.Validate(); err != nil {
		t.Fatalf("metrics retained: %v", err)
	}
	if len(withMetrics.Metrics) != 1 || withMetrics.Metrics[0] != "job_cpu" {
		t.Fatalf("metrics=%v", withMetrics.Metrics)
	}
}

func TestChartRequestOutputsMustShareCompatibleCollectorGroup(t *testing.T) {
	sameCollector := baseChart()
	sameCollector.Outputs = map[string]string{"job_cpu": "resources", "job_mem": "resources"}
	if err := sameCollector.Validate(); err != nil {
		t.Fatalf("same collector: %v", err)
	}
	crossCollector := baseChart()
	crossCollector.Outputs = map[string]string{"job_cpu": "resources", "job_net": "network"}
	if err := crossCollector.Validate(); err != nil {
		t.Fatalf("cross collector allowed: %v", err)
	}
	ioGroup := baseChart()
	ioGroup.Outputs = map[string]string{"job_io": "fileio", "job_io_latency": "fileio"}
	if err := ioGroup.Validate(); err != nil {
		t.Fatalf("io group: %v", err)
	}
}

func TestChartRequestRejectsMalformedInput(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ChartRequest)
		want   string
	}{
		{"raw 桶宽 0", func(c *ChartRequest) { c.Mode, c.BucketWidthMS = "raw", intp(0) }, "bucket_width_ms"},
		{"raw 桶宽负数", func(c *ChartRequest) { c.Mode, c.BucketWidthMS = "raw", intp(-1000) }, "bucket_width_ms"},
		{"bucket 桶宽 0", func(c *ChartRequest) { c.Mode, c.BucketWidthMS = "bucket", intp(0) }, "bucket_width_ms"},
		{"target_points 1", func(c *ChartRequest) { c.TargetPoints = intp(1) }, "target_points"},
		{"target_points 0", func(c *ChartRequest) { c.TargetPoints = intp(0) }, "target_points"},
		{"target_points 10001", func(c *ChartRequest) { c.TargetPoints = intp(10001) }, "target_points"},
		{"bucket 无桶宽", func(c *ChartRequest) { c.Mode, c.BucketWidthMS, c.TargetPoints = "bucket", nil, nil }, "bucket_mode_requires_positive_width"},
		{"auto 无桶宽", func(c *ChartRequest) { c.BucketWidthMS = nil }, "auto_mode_requires_width_and_points"},
		{"auto 无点数", func(c *ChartRequest) { c.TargetPoints = nil }, "auto_mode_requires_width_and_points"},
		{"未知 output", func(c *ChartRequest) { c.Outputs = map[string]string{"invented": "resources"} }, "unknown_output:invented"},
		{"section 不符", func(c *ChartRequest) { c.Outputs = map[string]string{"job_cpu": "not-a-section"} }, "unknown_section:job_cpu->not-a-section"},
		{"空 outputs", func(c *ChartRequest) { c.Outputs = map[string]string{} }, "empty_outputs"},
		{"时间倒挂", func(c *ChartRequest) { c.From, c.To = "2026-01-01T00:01:00Z", "2026-01-01T00:00:00Z" }, "invalid_time_window"},
		{"时间相同", func(c *ChartRequest) { c.To = c.From }, "invalid_time_window"},
		{"不可解析", func(c *ChartRequest) { c.From = "not-a-timestamp" }, "invalid_time_window"},
		{"空 chart_id", func(c *ChartRequest) { c.ChartID = "" }, "chart_id"},
		{"非法 mode", func(c *ChartRequest) { c.Mode = "turbo" }, "mode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseChart()
			tc.mutate(c)
			err := c.Validate()
			if err == nil {
				t.Fatalf("expected validation error %q", tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("kind=%q, want %q", err.Error(), tc.want)
			}
		})
	}
}

func TestDecodeChartRequestStrict(t *testing.T) {
	valid := `{"chart_id":"a","outputs":{"job_cpu":"resources"},"from":"2026-01-01T00:00:00Z","to":"2026-01-01T00:01:00Z","mode":"raw"}`
	c, err := DecodeChartRequest([]byte(valid))
	if err != nil {
		t.Fatalf("decode valid: %v", err)
	}
	if c.ChartID != "a" || c.From != "2026-01-01T00:00:00Z" || c.Mode != "raw" {
		t.Fatalf("decoded=%+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("validate decoded: %v", err)
	}

	if _, err := DecodeChartRequest([]byte(`{"chart_id":"a","extra":1,"outputs":{"job_cpu":"resources"},"from":"x","to":"y"}`)); err == nil {
		t.Fatal("unknown field must be rejected (extra=forbid)")
	}
	if _, err := DecodeChartRequest([]byte(`{"chart_id":"a","outputs":{"job_cpu":"resources"},"to":"y"}`)); err == nil {
		t.Fatal("missing from must be rejected")
	}
	defaulted, err := DecodeChartRequest([]byte(`{"chart_id":"a","outputs":{"job_cpu":"resources"},"from":"2026-01-01T00:00:00Z","to":"2026-01-01T00:01:00Z"}`))
	if err != nil {
		t.Fatalf("decode default mode: %v", err)
	}
	if defaulted.Mode != "auto" {
		t.Fatalf("default mode=%q, want auto", defaulted.Mode)
	}
}

func TestInstantParsesISOForms(t *testing.T) {
	want := float64(1767225600) // 2026-01-01T00:00:00Z
	for _, in := range []string{
		"2026-01-01T00:00:00Z",
		"2026-01-01T08:00:00+08:00",
	} {
		got, err := Instant(in)
		if err != nil {
			t.Fatalf("Instant(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("Instant(%q)=%v, want %v", in, got, want)
		}
	}
	// 无时区输入按本地时区解释（对齐 naive datetime .timestamp()）
	local := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	got, err := Instant("2026-01-01T00:00:00.000000")
	if err != nil {
		t.Fatalf("naive Instant: %v", err)
	}
	if got != float64(local.Unix()) {
		t.Fatalf("naive Instant=%v, want %v (local)", got, float64(local.Unix()))
	}
	// 生产 TAP/ES 数据的实际形态：时区无冒号（+0800）——真机对拍暴露的回归。
	// 断言等价性：无冒号/空格分隔形态必须与 RFC3339 形态解析为同一时刻。
	colon, err := Instant("2026-09-17T10:59:59+08:00")
	if err != nil {
		t.Fatalf("colon offset Instant: %v", err)
	}
	noColon, err := Instant("2026-09-17T10:59:59+0800")
	if err != nil {
		t.Fatalf("no-colon offset Instant: %v", err)
	}
	if noColon != colon {
		t.Fatalf("+0800 form %v != +08:00 form %v", noColon, colon)
	}
	spaceNoColon, err := Instant("2026-09-17 10:59:59+0800")
	if err != nil {
		t.Fatalf("space + no-colon Instant: %v", err)
	}
	if spaceNoColon != colon {
		t.Fatalf("space form %v != %v", spaceNoColon, colon)
	}
	if _, err := Instant("not-a-timestamp"); err == nil {
		t.Fatal("invalid timestamp accepted")
	}
}

func TestSelectionErrorKind(t *testing.T) {
	err := &SelectionError{Outputs: []string{"invented"}}
	if !strings.Contains(err.Error(), "unsupported_or_empty_selection") {
		t.Fatalf("kind=%q", err.Error())
	}
}
