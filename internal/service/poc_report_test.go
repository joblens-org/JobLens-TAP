package service

import (
	"bytes"
	"context"
	"testing"
)

func TestPOCReportTwoCharts(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		f.add("cpumem_collector_2026.09.17", "2026-09-17T10:00:0"+string(rune('0'+i))+"+08:00", "c"+string(rune('0'+i)),
			map[string]any{"hostname": "h1", "job_info": map[string]any{"NativeJobID": "73992885.0"},
				"data": map[string]any{"summary": map[string]any{"cpuPercent": float64(i)}}})
		f.add("new_io_usage_collector_2026.09.17", "2026-09-17T10:00:1"+string(rune('0'+i))+"+08:00", "io"+string(rune('0'+i)),
			map[string]any{"hostname": "h1", "job_info": map[string]any{"NativeJobID": "73992885.0"},
				"data": map[string]any{"job_total": map[string]any{"rchar": float64(i)}}})
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)

	c := POCCase{
		Name: "two-charts",
		Charts: []POCChart{
			{ChartID: "job_cpu", BranchID: "job_cpu", Collector: "cpumem", Fields: []string{"data.summary.cpuPercent"}, From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00"},
			{ChartID: "job_io", BranchID: "job_io", Collector: "new_io_usage", Fields: []string{"data.job_total.rchar"}, From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00"},
		},
	}

	var buf bytes.Buffer
	rep, err := RunPOCCase(context.Background(), qsvc, "c1", "73992885.0", c, &buf)
	if err != nil {
		t.Fatalf("RunPOCCase: %v", err)
	}
	if rep.Records != 6 {
		t.Fatalf("records=%d, want 6", rep.Records)
	}
	if rep.PITOpens != 1 {
		t.Fatalf("pit_opens=%d, want 1", rep.PITOpens)
	}
	if rep.SearchCalls < 2 {
		t.Fatalf("search_calls=%d, want >=2 (one page per branch)", rep.SearchCalls)
	}
	if rep.MarshalBytes != 0 || rep.ProtocolParse != 0 {
		t.Fatalf("marshal/parse should be 0: %+v", rep)
	}
	lines := bytes.Count(bytes.TrimSpace(buf.Bytes()), []byte("\n")) + 1
	if lines != 6 {
		t.Fatalf("dump lines=%d, want 6", lines)
	}
}
