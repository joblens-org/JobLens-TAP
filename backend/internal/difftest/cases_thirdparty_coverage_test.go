package difftest

import (
	"testing"
)

// 第三方（TAP 数据面）冻结接口在 difftest 用例集中必须覆盖的「路径 → 方法/期望」。
//
// 权威：docs/contracts/tap-data-plane.md §1（13 端点冻结清单）与
// docs/superpowers/plans/2026-09-18-joblens-go-merge.md §3.1（第三方接入面：
// /data/timeseries、/data/timeseries/stream、/data/raw、/schema、/health、/ready
// 只增不删、不改语义）。字段承诺集（可聚合别名 = 声明 summary_agg 的 alias）
// 由 registry 承载，其形状经 /schema 用例回归。
var thirdPartyFrozenSurface = map[string]struct {
	Method string
	Expect string
}{
	"/health":                 {Method: "GET", Expect: "json"},
	"/schema":                 {Method: "GET", Expect: "json"},
	"/data/raw":               {Method: "GET", Expect: "json"},
	"/data/timeseries":        {Method: "GET", Expect: "json"},
	"/data/raw/stream":        {Method: "GET", Expect: "ndjson"},
	"/data/timeseries/stream": {Method: "GET", Expect: "ndjson"},
}

// streamPaths 第三方面中期望 NDJSON 逐帧比对的流式路径。
// 注意：/data/raw/stream 另有 POST 续传（body={"cursor"}），当前用例集仅覆盖 GET。
var thirdPartyStreamPaths = map[string]bool{
	"/data/raw/stream":        true,
	"/data/timeseries/stream": true,
}

// TestThirdPartyCaseCoverage 钉死第三方 TAP 数据面的 difftest 回归覆盖（Task 10.1）：
// 加载真实 cases.json，断言冻结接口逐条已覆盖、face=thirdparty、方法/期望正确，
// 且流式用例一律 expect=ndjson。用例集只增不删，本测试不弱化既有断言。
func TestThirdPartyCaseCoverage(t *testing.T) {
	cases, err := LoadCases(casesPath())
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}

	type coverage struct {
		method string
		expect string
	}
	covered := make(map[string]coverage)
	thirdPartyCount := 0

	for _, c := range cases {
		if c.Face != "thirdparty" {
			continue
		}
		thirdPartyCount++
		// 第三方用例必须落在冻结清单内（防止路径漂移）。
		want, known := thirdPartyFrozenSurface[c.Path]
		if !known {
			t.Errorf("case %q: unexpected thirdparty path %q", c.Name, c.Path)
			continue
		}
		// 同路径多条用例时逐条核对，避免"以多充数"绕过校验。
		if c.Method != want.Method {
			t.Errorf("case %q: %s method=%q, want %q", c.Name, c.Path, c.Method, want.Method)
		}
		if c.Expect != want.Expect {
			t.Errorf("case %q: %s expect=%q, want %q", c.Name, c.Path, c.Expect, want.Expect)
		}
		if thirdPartyStreamPaths[c.Path] && c.Expect != "ndjson" {
			t.Errorf("case %q: stream %s must expect ndjson, got %q", c.Name, c.Path, c.Expect)
		}
		covered[c.Path] = coverage{method: c.Method, expect: c.Expect}
	}

	// 冻结清单每一项都必须有用例覆盖。
	for path, want := range thirdPartyFrozenSurface {
		got, ok := covered[path]
		if !ok {
			t.Errorf("thirdparty case set missing frozen endpoint %s (want %s %s)", path, want.Method, want.Expect)
			continue
		}
		if got.method != want.Method || got.expect != want.Expect {
			t.Errorf("endpoint %s covered as %s/%s, want %s/%s", path, got.method, got.expect, want.Method, want.Expect)
		}
	}

	if thirdPartyCount < len(thirdPartyFrozenSurface) {
		t.Fatalf("thirdparty cases=%d, want >=%d (frozen surface)", thirdPartyCount, len(thirdPartyFrozenSurface))
	}
}
