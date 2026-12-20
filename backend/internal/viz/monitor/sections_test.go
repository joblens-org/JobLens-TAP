package monitor

// sections_test.go 覆盖 tap/transforms.py 的 section 派生断言（移植基线）。

import (
	"reflect"
	"testing"
)

func TestSectionMetrics(t *testing.T) {
	if got := sectionMetrics([]string{"resources", "fileio", "unknown"}); got != "cpu,mem,io_read_speed,io_write_speed" {
		t.Fatalf("sectionMetrics=%q", got)
	}
	if got := sectionMetrics([]string{"network"}); got != "net" {
		t.Fatalf("sectionMetrics=%q", got)
	}
}

func TestBuildSectionedFromRawKeepsTopLevel(t *testing.T) {
	raw := map[string]any{
		"job_cpu": map[string]any{"timestamp": []any{"t1"}, "value": []any{1}},
		"job_mem": map[string]any{"timestamp": []any{"t1"}, "value": []any{2}},
	}
	result := buildSectionedFromRaw(raw, []string{"resources", "unknown"})
	if _, ok := result["job_cpu"]; !ok {
		t.Fatalf("应保留旧顶层字段：%#v", result)
	}
	sections, ok := result["sections"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 sections：%#v", result)
	}
	resources, ok := sections["resources"].(map[string]any)
	if !ok || len(resources) != 2 {
		t.Fatalf("resources=%#v", sections)
	}
	if _, ok := sections["unknown"]; ok {
		t.Fatalf("未知 section 不应出现：%#v", sections)
	}
}

func TestAdaptTimeseriesToSectionedData(t *testing.T) {
	records := []map[string]any{
		{"metric": "cpu", "label": "h1", "timestamp": "t1", "value": 10.0},
		{"metric": "cpu", "label": "h1", "timestamp": "t2", "value": 20.0},
		{"metric": "mem", "label": "h1", "timestamp": "t1", "value": 100.0},
	}
	result := adaptTimeseriesToSectionedData(records, []string{"resources"}, "1m")
	if len(result) == 0 {
		t.Fatal("timeseries resources 应有数据")
	}
	jobCPU, ok := result["job_cpu"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 job_cpu：%#v", result)
	}
	if got := jobCPU["timestamp"].([]any); !reflect.DeepEqual(got, []any{"t1", "t2"}) {
		t.Fatalf("job_cpu.timestamp=%v", got)
	}
	if got := jobCPU["value"].([]any); !reflect.DeepEqual(got, []any{10.0, 20.0}) {
		t.Fatalf("job_cpu.value=%v", got)
	}
	// mem values 从 KiB 换算为 bytes（×1024）。
	jobMem := result["job_mem"].(map[string]any)
	if got := jobMem["value"].([]any); !reflect.DeepEqual(got, []any{102400.0}) {
		t.Fatalf("job_mem.value=%v", got)
	}
}

func TestAdaptTimeseriesNoDataReturnsEmptyMap(t *testing.T) {
	if got := adaptTimeseriesToSectionedData(nil, []string{"resources"}, "1m"); len(got) != 0 {
		t.Fatalf("无数据应返回空 map：%#v", got)
	}
}
