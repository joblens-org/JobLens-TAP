package difftest

import (
	"strings"
	"testing"
)

// TestThreeFaceCaseCoverage 钉死 Phase 3 T12.1 的用例集交付：
// 总数 ≥44；前端面 ≥20、Agent 面 ≥6、第三方面 = 6（T10.1 冻结集）；
// 非流式用例不得出现重复 method+path；T2–T9 新实现的端点各有一条用例。
//
// 说明：availability 的 omitted-total / 多 tag / duration_sec 语义由 T8 单元测试
// 锁定——该端点不暴露 include_total/duration_sec 查询参数（tags 由会话与集群条目
// 解析得出），无法以用例参数表达，故此处仅钉死其存在性与响应形状。
func TestThreeFaceCaseCoverage(t *testing.T) {
	cases, err := LoadCases(casesPath())
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}

	face := map[string]int{}
	routes := map[string]string{}
	for _, c := range cases {
		face[c.Face]++
		key := c.Method + " " + c.Path
		// 流式同路径为刻意的参数矩阵（窗口/图数/tag 组合），不算重复。
		if prev, dup := routes[key]; dup && !strings.HasSuffix(c.Path, "/stream") {
			t.Errorf("duplicate route case %s: %s vs %s", key, prev, c.Name)
		}
		routes[key] = c.Name
	}

	if len(cases) < 44 {
		t.Fatalf("total cases=%d, want >=44 (Task 12.1)", len(cases))
	}
	if face["frontend"] < 20 {
		t.Errorf("frontend cases=%d, want >=20", face["frontend"])
	}
	if face["agent"] < 6 {
		t.Errorf("agent cases=%d, want >=6", face["agent"])
	}
	if face["thirdparty"] != 6 {
		t.Errorf("thirdparty cases=%d, want 6 (frozen set from T10.1)", face["thirdparty"])
	}

	required := []string{
		// T2 基础查询
		"GET /api/v2/joblens/query_clusters",
		"GET /api/v2/joblens/user_groups",
		"GET /api/v2/joblens/query_services",
		"GET /api/v2/joblens/es_health",
		"GET /api/v2/joblens/ready",
		// T3 记录与可见性
		"GET /api/v2/joblens/is_recorded",
		"GET /api/v2/joblens/user_records",
		"POST /api/v2/joblens/job_is_exist",
		// T4/T5 合并路径
		"POST /api/v2/joblens/job_monitor_data",
		"POST /api/v2/joblens/job_is_monitoring",
		// T6 详情流
		"POST /api/v2/joblens/job_monitor_data/stream",
		// T7 dashboards / collectors
		"GET /api/v2/joblens/dashboards",
		"GET /api/v2/joblens/dashboards/difftest-probe",
		"GET /api/v2/joblens/collectors",
		// T8 Agent 面
		"GET /api/v2/share/{token}",
		"GET /api/v2/share/{token}/availability",
		"GET /api/v2/agent/{token}/guide",
		"GET /api/v2/docs/data-intro",
		"GET /api/v2/docs/data-intro/version",
		// T9 认证
		"GET /auth/mode",
		// 第三方冻结面
		"GET /data/raw",
		"GET /data/timeseries",
		"GET /schema",
	}
	for _, key := range required {
		if _, ok := routes[key]; !ok {
			t.Errorf("required case missing: %s", key)
		}
	}
}

// TestThirdPartyCasesStayUnchanged 保证第三方冻结面未被新用例覆盖或改写：
// 除 T10.1 的 6 条只读用例（含 2 条 ndjson 流）外，不得新增 thirdparty 用例。
func TestThirdPartyCasesStayUnchanged(t *testing.T) {
	cases, err := LoadCases(casesPath())
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}
	frozen := map[string]string{
		"GET /health":                 "json",
		"GET /schema":                 "json",
		"GET /data/raw":               "json",
		"GET /data/timeseries":        "json",
		"GET /data/raw/stream":        "ndjson",
		"GET /data/timeseries/stream": "ndjson",
	}
	for _, c := range cases {
		if c.Face != "thirdparty" {
			continue
		}
		key := c.Method + " " + c.Path
		want, ok := frozen[key]
		if !ok {
			t.Errorf("unexpected thirdparty case %q (%s)", c.Name, key)
			continue
		}
		if c.Expect != want {
			t.Errorf("thirdparty case %q: expect=%q, want %q", c.Name, c.Expect, want)
		}
		delete(frozen, key)
	}
	for key := range frozen {
		t.Errorf("frozen thirdparty case missing: %s", key)
	}
}
