package jobs

// query_test.go 移植 legacy/backend/tests/test_job_query_service.py 的纯逻辑断言。

import (
	"reflect"
	"strconv"
	"testing"
)

// job 构造与 Python _job 同构的作业映射。
func job(kw map[string]any) map[string]any {
	base := map[string]any{
		"jobId":            "1.0",
		"jobStatus":        "RUNNING",
		"jobSubmitTime":    "2026-08-23 10:00:00",
		"jobStartTime":     "",
		"JobNodeList":      "",
		"owner":            "alice",
		"HepJob_RealGroup": "juno",
		"HepJob_JobType":   "container",
	}
	for k, v := range kw {
		base[k] = v
	}
	return base
}

func strPtr(s string) *string { return &s }

func ids(jobs []map[string]any) []string {
	out := make([]string, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j["jobId"].(string))
	}
	return out
}

// ---- FilterJobs ----

func TestFilterByStatus(t *testing.T) {
	jobs := []map[string]any{job(map[string]any{"jobStatus": "RUNNING"}), job(map[string]any{"jobStatus": "IDLE"})}
	out := FilterJobs(jobs, Filters{Status: strPtr("RUNNING")})
	if len(out) != 1 || out[0]["jobStatus"] != "RUNNING" {
		t.Fatalf("out=%v", out)
	}
}

func TestFilterByUserGroup(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"HepJob_RealGroup": "juno"}),
		job(map[string]any{"HepJob_RealGroup": "lhaaso"}),
	}
	out := FilterJobs(jobs, Filters{UserGroup: strPtr("lhaaso")})
	if len(out) != 1 || out[0]["HepJob_RealGroup"] != "lhaaso" {
		t.Fatalf("out=%v", out)
	}
}

func TestFilterByServiceNodeShortHostname(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"JobNodeList": "slot1@node01.example.com"}),
		job(map[string]any{"JobNodeList": "slot2@node02.example.com"}),
		job(map[string]any{"JobNodeList": ""}),
	}
	out := FilterJobs(jobs, Filters{ServiceNode: strPtr("node01")})
	if len(out) != 1 || out[0]["JobNodeList"] != "slot1@node01.example.com" {
		t.Fatalf("out=%v", out)
	}
}

func TestFilterNoneReturnsAll(t *testing.T) {
	jobs := []map[string]any{job(nil), job(nil)}
	if out := FilterJobs(jobs, Filters{}); len(out) != 2 {
		t.Fatalf("len=%d", len(out))
	}
}

func TestFilterByJobIDSubstring(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "4.0"}),
		job(map[string]any{"jobId": "4.1"}),
		job(map[string]any{"jobId": "40.0"}),
		job(map[string]any{"jobId": "5.0"}),
	}
	out := FilterJobs(jobs, Filters{JobID: strPtr("4")})
	got := ids(out)
	if len(got) != 3 || got[0] != "4.0" || got[1] != "4.1" || got[2] != "40.0" {
		t.Fatalf("got=%v", got)
	}
}

func TestFilterByJobIDExactSubstring(t *testing.T) {
	jobs := []map[string]any{job(map[string]any{"jobId": "4.0"}), job(map[string]any{"jobId": "40.0"})}
	out := FilterJobs(jobs, Filters{JobID: strPtr("4.0")})
	if got := ids(out); len(got) != 1 || got[0] != "4.0" {
		t.Fatalf("got=%v", got)
	}
}

func TestFilterByWorkNodeSubstringCaseInsensitive(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"JobNodeList": "slot1@Node01.example.com"}),
		job(map[string]any{"JobNodeList": "slot2@node02.example.com"}),
		job(map[string]any{"JobNodeList": ""}),
	}
	out := FilterJobs(jobs, Filters{WorkNode: strPtr("node01")})
	if len(out) != 1 || out[0]["JobNodeList"] != "slot1@Node01.example.com" {
		t.Fatalf("out=%v", out)
	}
}

func TestFilterBySubmitTimeRange(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "1.0", "jobSubmitTime": "2026-08-23 09:00:00"}),
		job(map[string]any{"jobId": "2.0", "jobSubmitTime": "2026-08-23 12:00:00"}),
		job(map[string]any{"jobId": "3.0", "jobSubmitTime": "2026-08-23 15:00:00"}),
	}
	out := FilterJobs(jobs, Filters{
		SubmitTimeStart: strPtr("2026-08-23 10:00:00"),
		SubmitTimeEnd:   strPtr("2026-08-23 13:00:00"),
	})
	if got := ids(out); len(got) != 1 || got[0] != "2.0" {
		t.Fatalf("got=%v", got)
	}
}

// 不同偏移、跨日和夏令时回拨均按实际时间点比较，区间保留端点。
func TestFilterTimeRangeWithTimezone(t *testing.T) {
	for _, field := range []string{"jobSubmitTime", "jobStartTime"} {
		for _, tc := range []struct {
			name, start, end string
			times            []string
			want             []string
		}{
			{"paris_summer", "2026-08-23T04:00:00+02:00", "2026-08-23T07:00:00+02:00", []string{"2026-08-23 09:00:00", "2026-08-23 10:00:00", "2026-08-23 12:00:00", "2026-08-23 13:00:00", "2026-08-23 15:00:00", "", "invalid"}, []string{"1", "2", "3"}},
			{"paris_winter", "2026-01-15T03:00:00+01:00", "2026-01-15T06:00:00+01:00", []string{"2026-01-15 09:00:00", "2026-01-15 12:00:00", "2026-01-15 15:00:00"}, []string{"1"}},
			{"utc_midnight", "2026-08-22T23:30:00Z", "2026-08-23T00:30:00Z", []string{"2026-08-23 07:00:00", "2026-08-23 08:00:00", "2026-08-23 09:00:00"}, []string{"1"}},
			{"mixed_response_offsets", "2026-08-23T03:00:00Z", "2026-08-23T05:00:00Z", []string{"2026-08-23T12:00:00+08:00", "2026-08-23T06:00:00+02:00", "2026-08-23T04:00:00Z", "2026-08-23T06:00:00Z"}, []string{"0", "1", "2"}},
			{"dst_fallback", "2026-10-25T02:15:00+02:00", "2026-10-25T02:15:00+01:00", []string{"2026-10-25 08:00:00", "2026-10-25 08:30:00", "2026-10-25 09:00:00", "2026-10-25 09:30:00"}, []string{"1", "2"}},
			{"start_only", "2026-08-23T04:00:00+02:00", "", []string{"2026-08-23 09:00:00", "2026-08-23 12:00:00"}, []string{"1"}},
			{"end_only", "", "2026-08-23T07:00:00+02:00", []string{"2026-08-23 12:00:00", "2026-08-23 15:00:00"}, []string{"0"}},
		} {
			t.Run(field+"/"+tc.name, func(t *testing.T) {
				rows := make([]map[string]any, len(tc.times))
				for i, value := range tc.times {
					rows[i] = job(map[string]any{"jobId": strconv.Itoa(i), field: value})
				}
				if got := ids(filterTimeRange(rows, field, strPtr(tc.start), strPtr(tc.end))); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got=%v want=%v", got, tc.want)
				}
			})
		}
	}
}

func TestFilterBySubmitTimeStartOnly(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "1.0", "jobSubmitTime": "2026-08-23 09:00:00"}),
		job(map[string]any{"jobId": "2.0", "jobSubmitTime": "2026-08-23 12:00:00"}),
	}
	out := FilterJobs(jobs, Filters{SubmitTimeStart: strPtr("2026-08-23 10:00:00")})
	if got := ids(out); len(got) != 1 || got[0] != "2.0" {
		t.Fatalf("got=%v", got)
	}
}

func TestFilterByStartTimeExcludesEmpty(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "1.0", "jobStartTime": "2026-08-23 11:00:00"}),
		job(map[string]any{"jobId": "2.0", "jobStartTime": ""}),
	}
	out := FilterJobs(jobs, Filters{
		StartTimeStart: strPtr("2026-08-23 10:00:00"),
		StartTimeEnd:   strPtr("2026-08-23 12:00:00"),
	})
	if got := ids(out); len(got) != 1 || got[0] != "1.0" {
		t.Fatalf("got=%v", got)
	}
}

func TestFilterCombinedDimensions(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "4.0", "jobStatus": "RUNNING", "JobNodeList": "slot1@node01.x", "jobSubmitTime": "2026-08-23 10:00:00"}),
		job(map[string]any{"jobId": "4.1", "jobStatus": "IDLE", "JobNodeList": "", "jobSubmitTime": "2026-08-23 10:00:00"}),
		job(map[string]any{"jobId": "5.0", "jobStatus": "RUNNING", "JobNodeList": "slot1@node01.x", "jobSubmitTime": "2026-08-23 10:00:00"}),
	}
	out := FilterJobs(jobs, Filters{Status: strPtr("RUNNING"), JobID: strPtr("4"), WorkNode: strPtr("node01")})
	if got := ids(out); len(got) != 1 || got[0] != "4.0" {
		t.Fatalf("got=%v", got)
	}
}

// ---- SortJobs ----

func TestSortJobIDNumericNotLexical(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "2.0"}),
		job(map[string]any{"jobId": "10.0"}),
		job(map[string]any{"jobId": "1.0"}),
	}
	out := SortJobs(jobs, "jobId", "asc")
	if got := ids(out); got[0] != "1.0" || got[1] != "2.0" || got[2] != "10.0" {
		t.Fatalf("got=%v", got)
	}
}

func TestSortSubmitTimeDescDefault(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobSubmitTime": "2026-08-23 09:00:00"}),
		job(map[string]any{"jobSubmitTime": "2026-08-23 11:00:00"}),
	}
	out := SortJobs(jobs, "jobSubmitTime", "desc")
	if out[0]["jobSubmitTime"] != "2026-08-23 11:00:00" {
		t.Fatalf("out=%v", out)
	}
}

func TestSortInvalidFieldFallsBackToSubmitDesc(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobId": "1.0", "jobSubmitTime": "2026-08-23 09:00:00"}),
		job(map[string]any{"jobId": "2.0", "jobSubmitTime": "2026-08-23 11:00:00"}),
	}
	out := SortJobs(jobs, "not_a_field", "asc")
	if out[0]["jobSubmitTime"] != "2026-08-23 11:00:00" {
		t.Fatalf("out=%v", out)
	}
}

// ---- Paginate ----

func TestPaginateSlicesCorrectPage(t *testing.T) {
	jobs := make([]map[string]any, 0, 25)
	for i := 1; i <= 25; i++ {
		jobs = append(jobs, job(map[string]any{"jobId": strconv.Itoa(i) + ".0"}))
	}
	page := Paginate(jobs, 2, 10)
	if len(page) != 10 || page[0]["jobId"] != "11.0" {
		t.Fatalf("page=%v", page)
	}
}

func TestPaginateOutOfRangeReturnsEmpty(t *testing.T) {
	jobs := []map[string]any{job(nil)}
	if out := Paginate(jobs, 5, 10); len(out) != 0 {
		t.Fatalf("out=%v", out)
	}
	// 非 nil 空切片保证 JSON 为 []（而非 null）。
	if out := Paginate(jobs, 5, 10); out == nil {
		t.Fatal("expected non-nil empty slice")
	}
}

// ---- ComputeStats ----

func TestComputeStatsCountsByStatus(t *testing.T) {
	jobs := []map[string]any{
		job(map[string]any{"jobStatus": "RUNNING"}),
		job(map[string]any{"jobStatus": "RUNNING"}),
		job(map[string]any{"jobStatus": "IDLE"}),
		job(map[string]any{"jobStatus": "HOLDING"}),
		job(map[string]any{"jobStatus": "OTHER"}),
	}
	stats := ComputeStats(jobs)
	want := Stats{Total: 5, Running: 2, Idle: 1, Holding: 1, Completed: 0, Other: 1}
	if stats != want {
		t.Fatalf("stats=%+v want=%+v", stats, want)
	}
}

// ---- BuildCacheKey ----

func TestCacheKeyStableRegardlessOfGroupOrder(t *testing.T) {
	k1 := BuildCacheKey("ihep_condor", "alice", []string{"juno", "lhaaso"})
	k2 := BuildCacheKey("ihep_condor", "alice", []string{"lhaaso", "juno"})
	if k1 != k2 {
		t.Fatalf("k1=%q k2=%q", k1, k2)
	}
}

func TestCacheKeyDiffersByUser(t *testing.T) {
	if BuildCacheKey("c", "alice", nil) == BuildCacheKey("c", "bob", nil) {
		t.Fatal("expected different keys")
	}
}

// ---- FilterSortPage ----

func TestFilterSortPageCombinesSteps(t *testing.T) {
	jobs := make([]map[string]any, 0, 25)
	for i := 1; i <= 25; i++ {
		jobs = append(jobs, job(map[string]any{"jobId": strconv.Itoa(i) + ".0"}))
	}
	page, total, stats := FilterSortPage(jobs, PageQuery{
		SortBy: "jobId", SortOrder: "asc", Page: 2, Limit: 10,
	})
	if total != 25 || len(page) != 10 || stats.Total != 25 {
		t.Fatalf("total=%d len=%d stats=%+v", total, len(page), stats)
	}
}
