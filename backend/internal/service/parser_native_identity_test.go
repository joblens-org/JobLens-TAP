package service

import (
	"strings"
	"testing"
)

// A38：ES 读取按原生身份过滤。升级过渡期（2026-11-21）写入端键位由
// job_info.NativeJobID 改为 job_info.JobNativeID，读取侧对新旧两键取或，
// 不引入内部数值 JobID 的 OR 回退（同机内部 ID 相同会混入无关作业）。
func TestBuildJobFilterQueriesNativeJobIDOnly(t *testing.T) {
	parser := NewParserService()
	for _, jobID := range []string{"12.34", "123.4", "42.0", "67890"} {
		filters, err := parser.BuildJobFilter(jobID)
		if err != nil {
			t.Fatalf("BuildJobFilter(%q) failed: %v", jobID, err)
		}
		if len(filters) != 1 {
			t.Fatalf("BuildJobFilter(%q) produced %d filters, want a single identity clause", jobID, len(filters))
		}
		boolClause, ok := filters[0]["bool"].(map[string]any)
		if !ok {
			t.Fatalf("BuildJobFilter(%q) is not a bool filter: %+v", jobID, filters[0])
		}
		if got := boolClause["minimum_should_match"]; got != 1 {
			t.Fatalf("minimum_should_match = %v, want 1", got)
		}
		should, ok := boolClause["should"].([]any)
		if !ok || len(should) != 2 {
			t.Fatalf("should clauses = %+v, want exactly two terms", boolClause["should"])
		}
		fields := map[string]bool{}
		for _, clause := range should {
			term, ok := clause.(map[string]any)["term"].(map[string]any)
			if !ok {
				t.Fatalf("should clause is not a term filter: %+v", clause)
			}
			if len(term) != 1 {
				t.Fatalf("term clause has unexpected shape: %+v", term)
			}
			for field, value := range term {
				fields[field] = true
				if value != jobID {
					t.Fatalf("term %q = %v, want %q", field, value, jobID)
				}
			}
		}
		for _, want := range []string{"job_info.JobNativeID.keyword", "job_info.NativeJobID.keyword"} {
			if !fields[want] {
				t.Fatalf("should clauses missing %q: %+v", want, should)
			}
		}
		for field := range filterFields(filters) {
			if field != "job_info.JobNativeID.keyword" && field != "job_info.NativeJobID.keyword" {
				t.Fatalf("unexpected field %q in native identity filter", field)
			}
		}
	}
	if _, err := parser.BuildJobFilter(""); err == nil {
		t.Fatal("empty job id accepted")
	}
}

// TestIdentityTransitionClauses：过渡期双键 helper 必须同时覆盖新旧两种写入键位，
// 且 minimum_should_match=1（es_identity_transition.go 的输出契约）。
func TestIdentityTransitionClauses(t *testing.T) {
	clusterClause := ClusterNameFilterClause("c")
	clusterBool, ok := clusterClause["bool"].(map[string]any)
	if !ok {
		t.Fatalf("cluster clause is not a bool filter: %+v", clusterClause)
	}
	jobClause := NativeJobIDFilterClause("12.34")
	jobBool, ok := jobClause["bool"].(map[string]any)
	if !ok {
		t.Fatalf("job clause is not a bool filter: %+v", jobClause)
	}
	assertTransitionShould(t, "cluster", clusterBool, "c",
		"job_info.clusterName.keyword", "job_info.cluster_name.keyword")
	assertTransitionShould(t, "job", jobBool, "12.34",
		"job_info.JobNativeID.keyword", "job_info.NativeJobID.keyword")
}

// assertTransitionShould 断言单个 helper 子句：should 恰含新/旧两键 term 且值一致、minimum_should_match=1。
func assertTransitionShould(t *testing.T, name string, body map[string]any, wantValue, freshKey, legacyKey string) {
	t.Helper()
	if got := body["minimum_should_match"]; got != 1 {
		t.Fatalf("%s minimum_should_match = %v, want 1", name, got)
	}
	should, ok := body["should"].([]any)
	if !ok || len(should) != 2 {
		t.Fatalf("%s should = %+v, want exactly two terms", name, body["should"])
	}
	keys := map[string]any{}
	for _, clause := range should {
		term, ok := clause.(map[string]any)["term"].(map[string]any)
		if !ok || len(term) != 1 {
			t.Fatalf("%s should clause is not a single term: %+v", name, clause)
		}
		for field, value := range term {
			keys[field] = value
		}
	}
	if keys[freshKey] != wantValue {
		t.Fatalf("%s fresh key %q missing or wrong value: %+v", name, freshKey, keys)
	}
	if keys[legacyKey] != wantValue {
		t.Fatalf("%s legacy key %q missing or wrong value: %+v", name, legacyKey, keys)
	}
}

func filterFields(value any) map[string]bool {
	fields := map[string]bool{}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if strings.HasPrefix(key, "job_info.") {
				fields[key] = true
			}
			for nested := range filterFields(child) {
				fields[nested] = true
			}
		}
	case map[string]map[string]any:
		for key, child := range typed {
			if strings.HasPrefix(key, "job_info.") {
				fields[key] = true
			}
			for nested := range filterFields(child) {
				fields[nested] = true
			}
		}
	case []map[string]any:
		for _, child := range typed {
			for nested := range filterFields(child) {
				fields[nested] = true
			}
		}
	case []any:
		for _, child := range typed {
			for nested := range filterFields(child) {
				fields[nested] = true
			}
		}
	}
	return fields
}
