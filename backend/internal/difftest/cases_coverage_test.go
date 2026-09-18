package difftest

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const detailStreamPath = "/api/v2/joblens/job_monitor_data/stream"

// casesPath 指向仓库内真实用例清单（Task 12.2 的声明式交付物）。
func casesPath() string {
	return filepath.Join("..", "..", "tools", "difftest", "cases.json")
}

type detailBody struct {
	JobID     string        `json:"jobId"`
	Cluster   string        `json:"cluster_name"`
	StartTime string        `json:"start_time"`
	EndTime   string        `json:"end_time"`
	Since     string        `json:"since"`
	Outputs   []string      `json:"outputs"`
	Sections  []string      `json:"sections"`
	MaxPoints *int          `json:"max_points"`
	Charts    []detailChart `json:"charts"`
}

type detailChart struct {
	ChartID       string            `json:"chart_id"`
	Outputs       map[string]string `json:"outputs"`
	From          string            `json:"from"`
	To            string            `json:"to"`
	Mode          string            `json:"mode"`
	BucketWidthMS *int              `json:"bucket_width_ms"`
	TargetPoints  *int              `json:"target_points"`
}

// parseCaseTime 解析用例中的 ISO 时间（与详情流请求体同口径：RFC3339/本地无时区）。
func parseCaseTime(t *testing.T, value string) (float64, error) {
	t.Helper()
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	} {
		var (
			parsed time.Time
			err    error
		)
		if strings.Contains(layout, "Z07:00") {
			parsed, err = time.Parse(layout, value)
		} else {
			parsed, err = time.ParseInLocation(layout, value, time.Local)
		}
		if err == nil {
			return float64(parsed.Unix()) + float64(parsed.Nanosecond())/1e9, nil
		}
	}
	return 0, fmt.Errorf("invalid timestamp: %q", value)
}

// TestStreamingDetailCaseCoverage 钉死 Task 12.2 的流式用例交付：
// ≥15 条详情流 NDJSON 用例，且占位符可展开（缺变量时安全 skip）。
func TestStreamingDetailCaseCoverage(t *testing.T) {
	cases, err := LoadCases(casesPath())
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}
	vars := map[string]string{"job": "j1", "cluster": "c1", "cluster_tags": "c1,c2", "token": "tk"}
	detail := 0
	for _, c := range cases {
		if c.Path != detailStreamPath {
			continue
		}
		if c.Expect != "ndjson" {
			t.Errorf("case %q: detail stream must expect ndjson, got %q", c.Name, c.Expect)
		}
		if c.Method != "POST" {
			t.Errorf("case %q: detail stream must POST, got %q", c.Name, c.Method)
		}
		if _, ok, missing := c.Expand(vars); !ok {
			t.Errorf("case %q: placeholder %s not expandable", c.Name, missing)
		}
		detail++
	}
	if detail < 15 {
		t.Fatalf("detail streaming cases=%d, want >=15 (Task 12.2)", detail)
	}
}

// TestStreamingDetailCaseShapes 校验每条详情用例的请求体形状：
// 占位符与 ISO 窗口存在、charts 窗口落在请求窗口内、mode 组合矩阵合法，
// 并覆盖「20+ 图」「长窗口（≥6h）」「多 tag」场景。
func TestStreamingDetailCaseShapes(t *testing.T) {
	cases, err := LoadCases(casesPath())
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}
	hasTwentyCharts := false
	hasLongWindow := false
	hasMultiTag := false
	for _, c := range cases {
		if c.Path != detailStreamPath {
			continue
		}
		var b detailBody
		if err := json.Unmarshal(c.Body, &b); err != nil {
			t.Errorf("case %q: parse body: %v", c.Name, err)
			continue
		}
		if b.JobID == "" || b.Cluster == "" || b.StartTime == "" || b.EndTime == "" {
			t.Errorf("case %q: missing required fields", c.Name)
		}
		if b.MaxPoints == nil {
			t.Errorf("case %q: max_points should be set for streaming cases", c.Name)
		}
		if len(b.Charts) == 0 && len(b.Outputs) == 0 && len(b.Sections) == 0 {
			t.Errorf("case %q: neither charts nor outputs/sections provided", c.Name)
		}
		if len(b.Charts) >= 20 {
			hasTwentyCharts = true
		}
		if b.Cluster == "{cluster_tags}" {
			hasMultiTag = true
		}
		windowStart, err := parseCaseTime(t, b.StartTime)
		if err != nil {
			t.Errorf("case %q: bad start_time: %v", c.Name, err)
			continue
		}
		windowEnd, err := parseCaseTime(t, b.EndTime)
		if err != nil {
			t.Errorf("case %q: bad end_time: %v", c.Name, err)
			continue
		}
		if windowEnd-windowStart >= 6*3600 {
			hasLongWindow = true
		}
		for _, chart := range b.Charts {
			if chart.ChartID == "" {
				t.Errorf("case %q: chart_id required", c.Name)
			}
			if len(chart.Outputs) == 0 {
				t.Errorf("case %q chart %q: outputs required", c.Name, chart.ChartID)
			}
			from, err := parseCaseTime(t, chart.From)
			if err != nil {
				t.Errorf("case %q chart %q: bad from: %v", c.Name, chart.ChartID, err)
				continue
			}
			to, err := parseCaseTime(t, chart.To)
			if err != nil {
				t.Errorf("case %q chart %q: bad to: %v", c.Name, chart.ChartID, err)
				continue
			}
			if from < windowStart || to > windowEnd {
				t.Errorf("case %q chart %q: window outside request window", c.Name, chart.ChartID)
			}
			switch chart.Mode {
			case "auto":
				if chart.BucketWidthMS == nil || *chart.BucketWidthMS <= 0 || chart.TargetPoints == nil {
					t.Errorf("case %q chart %q: auto requires positive bucket_width_ms and target_points", c.Name, chart.ChartID)
				}
			case "bucket":
				if chart.BucketWidthMS == nil || *chart.BucketWidthMS <= 0 {
					t.Errorf("case %q chart %q: bucket requires positive bucket_width_ms", c.Name, chart.ChartID)
				}
			case "raw":
			default:
				t.Errorf("case %q chart %q: unknown mode %q", c.Name, chart.ChartID, chart.Mode)
			}
		}
	}
	if !hasTwentyCharts {
		t.Error("no case covers the 20+ charts scenario (Task 12.2)")
	}
	if !hasLongWindow {
		t.Error("no case covers a >=6h long window scenario (Task 12.2)")
	}
	if !hasMultiTag {
		t.Error("no case covers the multi-tag scenario (Task 12.2)")
	}
}
