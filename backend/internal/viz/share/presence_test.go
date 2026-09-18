// presence_test.go 移植 legacy/backend/tests/test_presence_omitted_total.py 的
// count_for / omitted-total 断言。
package share

import (
	"encoding/json"
	"testing"
)

// TestZeroWhenEmptyPageHasValidPagination 对齐 test_zero_when_empty_page_has_valid_pagination：
// 空页可显式为零，也可用 Go 的省略零格式。
func TestZeroWhenEmptyPageHasValidPagination(t *testing.T) {
	payloads := []string{
		`{"code":0,"data":{"records":[],"pagination":{"has_more":false,"returned":0}}}`,
		`{"code":0,"data":{"records":[],"pagination":{"total":0}}}`,
		`{"code":0,"data":{"records":[],"pagination":{"total":0,"has_more":false,"returned":0}}}`,
	}
	for _, payload := range payloads {
		count, err := parsePresence(t, payload).CountFor("cpumem")
		if err != nil {
			t.Fatalf("payload=%s err=%v", payload, err)
		}
		if count != 0 {
			t.Fatalf("payload=%s count=%d want=0", payload, count)
		}
	}
}

// malformedPresence 对齐 Python MALFORMED_DATA 表（缺失计数不得掩盖矛盾）。
var malformedPresence = []string{
	`{"records":[],"pagination":{}}`,
	`{"records":[],"pagination":{"returned":0}}`,
	`{"records":[],"pagination":{"has_more":false}}`,
	`{"records":[{"collector":"cpumem"}],"pagination":{"returned":1,"has_more":true}}`,
	`{"records":[],"pagination":{"returned":1,"has_more":false}}`,
	`{"records":[],"pagination":{"returned":0,"has_more":true}}`,
	`{"records":[],"pagination":{"total":null}}`,
	`{"records":[],"pagination":{"total":true}}`,
	`{"records":[],"pagination":{"total":-1}}`,
	`{"records":[],"pagination":{"total":"0"}}`,
	`{"records":[],"pagination":{"total":2}}`,
	`{"records":[],"pagination":{"total":0,"returned":true}}`,
	`{"records":[],"pagination":{"total":0,"has_more":"false"}}`,
	`{"records":[],"pagination":{"total":0,"returned":null}}`,
	`{"records":[{"collector":"io"}],"pagination":{"total":1}}`,
	`{"records":[{}],"pagination":{"total":1}}`,
	`{"records":[{"collector":"cpumem"}],"pagination":{"total":1,"returned":0}}`,
	`{"records":[{"collector":"cpumem"},{"collector":"cpumem"}],"pagination":{"total":2}}`,
	`{"records":null,"pagination":{"returned":0,"has_more":false}}`,
	`{"records":[]}`,
}

// TestRejectionWhenPresenceIsMalformed 对齐 test_rejection_when_presence_is_malformed。
func TestRejectionWhenPresenceIsMalformed(t *testing.T) {
	for _, data := range malformedPresence {
		payload := `{"code":0,"data":` + data + `}`
		if _, err := parsePresence(t, payload).CountFor("cpumem"); err == nil {
			t.Fatalf("payload=%s 未被拒绝", payload)
		}
	}
}

// TestCountForValidNonEmpty：非空页正确返回 total。
func TestCountForValidNonEmpty(t *testing.T) {
	count, err := parsePresence(t, `{"code":0,"data":{"records":[{"collector":"cpumem"}],"pagination":{"total":7}}}`).CountFor("cpumem")
	if err != nil || count != 7 {
		t.Fatalf("count=%d err=%v want=7", count, err)
	}
}

// TestSumCollectorCountsOmittedTotal：缺失采集器按 0 计（omitted-total）。
func TestSumCollectorCountsOmittedTotal(t *testing.T) {
	counts := map[string]int{"cpumem": 7}
	if got := SumCollectorCounts(counts, []string{"cpumem", "net", "new_io_usage"}); got != 7 {
		t.Fatalf("sum=%d want=7", got)
	}
}

// parsePresence 解析 JSON 信封；解析失败直接 fail。
func parsePresence(t *testing.T, payload string) PresenceEnvelope {
	t.Helper()
	var envelope PresenceEnvelope
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		t.Fatalf("unmarshal presence: %v payload=%s", err, payload)
	}
	return envelope
}
