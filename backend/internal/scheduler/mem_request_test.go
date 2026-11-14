// mem_request_test.go 申请内存（Condor RequestMemory → mem_request_mb）与
// ParseShanghaiTime 的契约测试：>0 才落键（缺失/0/负数不伪装成实测 0）、
// 数值形态容忍（restd float64 / CLI json.Number / 字符串数字）、admin 路径同构。
package scheduler

import (
	"encoding/json"
	"testing"
)

func mustJSONNumber(t *testing.T, value string) json.Number {
	t.Helper()
	return json.Number(value)
}

func TestCondorRequestMemoryMB(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  float64
	}{
		{"restd 数值", float64(2048), 2048},
		{"json.Number", mustJSONNumber(t, "4096"), 4096},
		{"字符串数字", "1024", 1024},
		{"小数", float64(512.5), 512.5},
		{"缺失", nil, 0},
		{"零", float64(0), 0},
		{"负数", float64(-1), 0},
		{"非数字字符串", "2GB", 0},
		{"布尔", true, 0},
	}
	for _, tc := range cases {
		if got := condorRequestMemoryMB(tc.value); got != tc.want {
			t.Errorf("%s: condorRequestMemoryMB(%v) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
}

func TestMapCondorClassadMemRequest(t *testing.T) {
	base := map[string]any{"clusterid": float64(1), "procid": float64(0), "owner": "alice"}

	// 有申请内存：Raw 落键 mem_request_mb（MiB）。
	withMem := map[string]any{}
	for k, v := range base {
		withMem[k] = v
	}
	withMem["requestmemory"] = float64(2048)
	job := mapCondorClassad(withMem, "schedd")
	if got, ok := job.Raw["mem_request_mb"].(float64); !ok || got != 2048 {
		t.Fatalf("Raw[mem_request_mb] 应为 2048：%#v", job.Raw["mem_request_mb"])
	}

	// 缺失/0：不落键（缺失 ≠ 实测 0）。
	for _, value := range []any{nil, float64(0)} {
		row := map[string]any{}
		for k, v := range base {
			row[k] = v
		}
		if value != nil {
			row["requestmemory"] = value
		}
		job := mapCondorClassad(row, "schedd")
		if _, exists := job.Raw["mem_request_mb"]; exists {
			t.Fatalf("申请内存 %v 不应落键", value)
		}
	}
}

func TestAdminCondorJobMemRequest(t *testing.T) {
	raw := map[string]any{
		"clusterid": float64(7), "procid": float64(0), "owner": "alice",
		"qdate": float64(1700000000), "jobstatus": 2,
		"requestmemory": float64(8192),
	}
	job, err := adminCondorJob(raw)
	if err != nil {
		t.Fatalf("adminCondorJob: %v", err)
	}
	if job.MemRequestMB != 8192 {
		t.Fatalf("MemRequestMB = %v, want 8192", job.MemRequestMB)
	}

	noMem := map[string]any{
		"clusterid": float64(7), "procid": float64(0), "owner": "alice",
		"qdate": float64(1700000000), "jobstatus": 2,
	}
	job, err = adminCondorJob(noMem)
	if err != nil {
		t.Fatalf("adminCondorJob: %v", err)
	}
	if job.MemRequestMB != 0 {
		t.Fatalf("无申请内存应为 0：%v", job.MemRequestMB)
	}
}

func TestParseShanghaiTime(t *testing.T) {
	parsed, ok := ParseShanghaiTime("2026-11-01 08:00:00")
	if !ok {
		t.Fatal("合法上海裸格式应解析成功")
	}
	// 上海 +8：08:00 对应 UTC 00:00（ES 下界换算的关键语义）。
	if got := parsed.UTC().Format("2006-01-02T15:04:05Z"); got != "2026-11-01T00:00:00Z" {
		t.Fatalf("UTC 换算错误：%s", got)
	}
	if _, ok := ParseShanghaiTime(""); ok {
		t.Fatal("空串应解析失败")
	}
	if _, ok := ParseShanghaiTime("2026-11-01T08:00:00Z"); ok {
		t.Fatal("RFC3339 形态不走本函数（调用方先试 RFC3339）")
	}
}
