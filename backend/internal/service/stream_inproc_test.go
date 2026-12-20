package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/joblens/tap/internal/model"
)

// 进程内路径与 HTTP StreamRaw 记录一致（单 collector 对拍）。
func TestStreamRawInProcMatchesStreamRaw(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 4; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:0%d+08:00", i), fmt.Sprintf("a%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	_, ssvc := newQueryServiceForTest(t, srv.URL)
	req := &model.RawStreamRequest{
		Cluster: "c1", Job: "73992885.0", From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00",
		Collector: "cpumem", PageSize: "2", Flatten: true,
	}

	var viaStreamRaw []model.Record
	emit := func(msg model.StreamMessage) error {
		if msg.Type == model.StreamTypeRecords {
			sr := msg.Data.(model.StreamRecords)
			viaStreamRaw = append(viaStreamRaw, sr.Records.([]model.Record)...)
		}
		return nil
	}
	if _, err := ssvc.StreamRaw(context.Background(), req, []string{"c1"}, emit); err != nil {
		t.Fatalf("StreamRaw: %v", err)
	}

	var inProc []model.Record
	sink := func(branchID string, recs []model.Record) error {
		if branchID != "cpumem" {
			t.Fatalf("unexpected branch %q", branchID)
		}
		inProc = append(inProc, recs...)
		return nil
	}
	done, err := ssvc.StreamRawInProc(context.Background(), "c1", []BranchSpec{{
		BranchID: "cpumem", Collector: "cpumem", Job: "73992885.0",
		Fields: []string{"data.summary.cpuPercent"},
		From:   "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2,
	}}, sink)
	if err != nil {
		t.Fatalf("StreamRawInProc: %v", err)
	}

	if len(viaStreamRaw) != 4 || len(inProc) != 4 {
		t.Fatalf("len viaStreamRaw=%d inProc=%d, want 4", len(viaStreamRaw), len(inProc))
	}
	for i := range viaStreamRaw {
		if viaStreamRaw[i].Time != inProc[i].Time || viaStreamRaw[i].Collector != inProc[i].Collector {
			t.Fatalf("record[%d] mismatch: %+v vs %+v", i, viaStreamRaw[i], inProc[i])
		}
	}
	if done.Returned != 4 || !done.Complete {
		t.Fatalf("done=%+v, want returned=4 complete=true", done)
	}
}

// 多 collector 分支共享 PIT：按分支交付、Done 汇总、PIT 恰好一次。
func TestStreamRawInProcMultiBranch(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("c%d", i), "t1", float64(i))
		pocIoHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10), fmt.Sprintf("io%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	_, ssvc := newQueryServiceForTest(t, srv.URL)
	got := map[string]int{}
	done, err := ssvc.StreamRawInProc(context.Background(), "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00"},
		{BranchID: "job_io", Collector: "new_io_usage", Job: "73992885.0", Fields: []string{"data.job_total.rchar"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00"},
	}, func(branchID string, recs []model.Record) error {
		got[branchID] += len(recs)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamRawInProc: %v", err)
	}
	if got["job_cpu"] != 3 || got["job_io"] != 3 {
		t.Fatalf("branch counts=%v, want 3/3", got)
	}
	if done.Returned != 6 {
		t.Fatalf("returned=%d, want 6", done.Returned)
	}
	opens, closes, _ := f.counts()
	if opens != 1 || closes != 1 {
		t.Fatalf("pit lifecycle opens=%d closes=%d, want 1/1", opens, closes)
	}
}

// 10 条记录分为 5 页；sink 中途返回错误 → 流终止且 PIT 释放。
func TestStreamRawInProcStopsOnSinkError(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 10; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("a%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	_, ssvc := newQueryServiceForTest(t, srv.URL)
	stopErr := errors.New("sink stop")
	batches, records := 0, 0
	_, err := ssvc.StreamRawInProc(context.Background(), "c1", []BranchSpec{{
		BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0",
		Fields: []string{"data.summary.cpuPercent"},
		From:   "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2,
	}}, func(branchID string, recs []model.Record) error {
		batches++
		records += len(recs)
		if batches == 2 {
			return stopErr
		}
		return nil
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("err=%v, want sink error", err)
	}
	if records != 4 {
		t.Fatalf("delivered records=%d, want 4 before stop", records)
	}
	opens, closes, _ := f.counts()
	if opens != 1 || closes != 1 {
		t.Fatalf("pit lifecycle opens=%d closes=%d, want 1/1", opens, closes)
	}
}
