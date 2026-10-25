package service

import (
	"strings"
	"testing"
)

// A38：ES 读取只按原生身份过滤，保留 job_info.NativeJobID.keyword 契约，
// 不引入内部数值 JobID 的 OR 回退（同机内部 ID 相同会混入无关作业）。
func TestBuildJobFilterQueriesNativeJobIDOnly(t *testing.T) {
	parser := NewParserService()
	for _, jobID := range []string{"12.34", "123.4", "42.0", "67890"} {
		filters, err := parser.BuildJobFilter(jobID)
		if err != nil {
			t.Fatalf("BuildJobFilter(%q) failed: %v", jobID, err)
		}
		if len(filters) != 1 {
			t.Fatalf("BuildJobFilter(%q) produced %d filters, want a single native term", jobID, len(filters))
		}
		term, ok := filters[0]["term"].(map[string]any)
		if !ok {
			t.Fatalf("BuildJobFilter(%q) is not a term filter: %+v", jobID, filters[0])
		}
		if got := term["job_info.NativeJobID.keyword"]; got != jobID {
			t.Fatalf("native term = %v, want %q", got, jobID)
		}
		for field := range filterFields(filters) {
			if !strings.HasPrefix(field, "job_info.NativeJobID") {
				t.Fatalf("unexpected field %q in native identity filter", field)
			}
		}
	}
	if _, err := parser.BuildJobFilter(""); err == nil {
		t.Fatal("empty job id accepted")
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
	}
	return fields
}
