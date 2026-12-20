package difftest

import (
	"os"
	"path/filepath"
	"testing"
)

// 写临时用例文件
func writeCases(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadCasesValid(t *testing.T) {
	p := writeCases(t, `[
		{"name":"health","face":"frontend","method":"GET","path":"/api/v2/joblens/health","expect":"json"},
		{"name":"raw","face":"thirdparty","path":"/data/raw","query":{"cluster":"sz01"},"expect":"json","extra_whitelist":["request_id"]},
		{"name":"stream","face":"thirdparty","path":"/data/raw/stream","expect":"ndjson"}
	]`)
	cases, err := LoadCases(p)
	if err != nil {
		t.Fatalf("LoadCases: %v", err)
	}
	if len(cases) != 3 {
		t.Fatalf("len = %d, want 3", len(cases))
	}
	if cases[0].Method != "GET" || cases[1].Method != "GET" {
		t.Fatalf("method 默认值未补全: %+v", cases[:2])
	}
	if cases[2].Expect != "ndjson" {
		t.Fatalf("expect = %q, want ndjson", cases[2].Expect)
	}
}

func TestLoadCasesDefaultsAndInvalid(t *testing.T) {
	validMinimal := `[{"name":"n","path":"/p"}]`
	cases, err := LoadCases(writeCases(t, validMinimal))
	if err != nil {
		t.Fatalf("最小用例应通过（method/expect 有默认值）: %v", err)
	}
	if cases[0].Expect != "json" || cases[0].Method != "GET" {
		t.Fatalf("defaults = %q/%q, want json/GET", cases[0].Expect, cases[0].Method)
	}

	for name, content := range map[string]string{
		"bad-json":     `[{`,
		"missing-name": `[{"path":"/p"}]`,
		"dup-name":     `[{"name":"a","path":"/p"},{"name":"a","path":"/q"}]`,
		"bad-path":     `[{"name":"a","path":"p"}]`,
		"bad-expect":   `[{"name":"a","path":"/p","expect":"xml"}]`,
		"bad-method":   `[{"name":"a","path":"/p","method":"DELETE"}]`,
	} {
		if _, err := LoadCases(writeCases(t, content)); err == nil {
			t.Errorf("%s: 期望报错，实际通过", name)
		}
	}

	if _, err := LoadCases(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Error("文件不存在应报错")
	}
}

func TestExpand(t *testing.T) {
	vars := map[string]string{"token": "tk-1", "job": "172.0"}
	c := Case{
		Name:  "e",
		Path:  "/api/v2/share/{token}",
		Query: map[string]string{"job": "{job}", "cluster": "{cluster}"},
		Body:  []byte(`{"job":"{job}"}`),
	}

	// cluster 缺失 → 不展开
	if _, ok, missing := c.Expand(vars); ok || missing != "{cluster}" {
		t.Fatalf("ok=%v missing=%q, want ok=false missing={cluster}", ok, missing)
	}

	// 原用例不应被修改（深拷贝保护）
	if c.Query["cluster"] != "{cluster}" || string(c.Body) != `{"job":"{job}"}` {
		t.Fatalf("原用例被污染: %+v", c)
	}

	vars["cluster"] = "sz01"
	e, ok, missing := c.Expand(vars)
	if !ok || missing != "" {
		t.Fatalf("ok=%v missing=%q, want ok=true", ok, missing)
	}
	if e.Path != "/api/v2/share/tk-1" || e.Query["cluster"] != "sz01" || string(e.Body) != `{"job":"172.0"}` {
		t.Fatalf("展开结果: %+v", e)
	}

	// 值为空串视同缺失
	_, ok, _ = c.Expand(map[string]string{"token": "", "job": "1", "cluster": "c"})
	if ok {
		t.Fatal("空 token 应视同缺失")
	}
}
