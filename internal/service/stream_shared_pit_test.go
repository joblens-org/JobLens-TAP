package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
)

func TestPOCSharedPITTwoBranches(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		f.add("cpumem_collector_2026.09.17",
			fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i),
			fmt.Sprintf("c%d", i),
			map[string]any{
				"hostname": "h1",
				"job_info": map[string]any{"NativeJobID": "73992885.0"},
				"data":     map[string]any{"summary": map[string]any{"cpuPercent": float64(i)}},
			})
		f.add("new_io_usage_collector_2026.09.17",
			fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10),
			fmt.Sprintf("io%d", i),
			map[string]any{
				"hostname": "h1",
				"job_info": map[string]any{"NativeJobID": "73992885.0"},
				"data":     map[string]any{"job_total": map[string]any{"rchar": float64(i)}},
			})
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	qsvc.cfg.StreamPageSize = 2

	pager, err := qsvc.OpenSharedPIT(context.Background(), "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"}, From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2},
		{BranchID: "job_io", Collector: "new_io_usage", Job: "73992885.0", Fields: []string{"data.job_total.rchar"}, From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2},
	})
	if err != nil {
		t.Fatalf("OpenSharedPIT: %v", err)
	}

	got := map[string][]string{}
	collectors := map[string]string{}
	for {
		branch, recs, err := pager.Next(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		for _, r := range recs {
			got[branch] = append(got[branch], r.Time)
			collectors[branch] = r.Collector
		}
	}
	pager.Close()

	if len(got["job_cpu"]) != 3 || len(got["job_io"]) != 3 {
		t.Fatalf("branch counts: %+v", got)
	}
	for b, times := range got {
		for i := 1; i < len(times); i++ {
			if times[i-1] < times[i] {
				t.Fatalf("branch %s not desc: %v", b, times)
			}
		}
	}
	if collectors["job_cpu"] != "cpumem" || collectors["job_io"] != "new_io_usage" {
		t.Fatalf("collector attribution wrong: %+v", collectors)
	}

	opens, closes, _ := f.counts()
	if opens != 1 {
		t.Fatalf("pitOpens=%d, want 1", opens)
	}
	if closes != 1 {
		t.Fatalf("pitClose=%d, want 1", closes)
	}
}
