package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"
)

const (
	pocCpuIndex = "cpumem_collector_2026.09.17"
	pocIoIndex  = "new_io_usage_collector_2026.09.17"
)

func pocCpuHit(f *pocFakeES, ts, id, tag string, cpu float64) {
	f.add(pocCpuIndex, ts, id, map[string]any{
		"hostname": "h1",
		"job_info": map[string]any{"NativeJobID": "73992885.0", "clusterTag": tag},
		"data":     map[string]any{"summary": map[string]any{"cpuPercent": cpu}},
	})
}

func pocIoHit(f *pocFakeES, ts, id, tag string, rchar float64) {
	f.add(pocIoIndex, ts, id, map[string]any{
		"hostname": "h1",
		"job_info": map[string]any{"NativeJobID": "73992885.0", "clusterTag": tag},
		"data":     map[string]any{"job_total": map[string]any{"rchar": rchar}},
	})
}

func drainPager(t *testing.T, pager *SharedPITPager, ctx context.Context) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	for {
		branch, recs, err := pager.Next(ctx)
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		for _, r := range recs {
			got[branch] = append(got[branch], r.Time)
		}
	}
}

func TestPOCSharedPITTwoBranches(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("c%d", i), "t1", float64(i))
		pocIoHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10), fmt.Sprintf("io%d", i), "t1", float64(i))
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

func TestSharedPITPrefetchOverlap(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 5; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("a%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	ctx := context.Background()
	pager, err := qsvc.OpenSharedPIT(ctx, "c1", []BranchSpec{{
		BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0",
		Fields: []string{"data.summary.cpuPercent"},
		From:   "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2,
	}})
	if err != nil {
		t.Fatalf("OpenSharedPIT: %v", err)
	}
	defer pager.Close()

	_, recs, err := pager.Next(ctx)
	if err != nil || len(recs) == 0 {
		t.Fatalf("first page: recs=%d err=%v", len(recs), err)
	}
	// 消费端阻塞：预取（第二页 search）不应受影响
	time.Sleep(80 * time.Millisecond)
	times := f.searchTimes()
	if len(times) < 2 {
		t.Fatalf("prefetch missing: searches=%d, want next page in flight", len(times))
	}
	if d := times[1].Sub(times[0]); d > 50*time.Millisecond {
		t.Fatalf("second page requested %v after first, want prefetch overlap (<50ms)", d)
	}

	got := drainPager(t, pager, ctx)
	if total := len(got["job_cpu"]); total != 3 {
		t.Fatalf("remaining records=%d, want 3", total)
	}
}

// 取消释放：ctx 取消 → 所有分支退出、PIT 恰好关闭一次（不依赖显式 Close）。
func TestSharedPITCancelReleasesAllBranches(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("c%d", i), "t1", float64(i))
		pocIoHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10), fmt.Sprintf("io%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	pager, err := qsvc.OpenSharedPIT(context.Background(), "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2},
		{BranchID: "job_io", Collector: "new_io_usage", Job: "73992885.0", Fields: []string{"data.job_total.rchar"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2},
	})
	if err != nil {
		t.Fatalf("OpenSharedPIT: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	if _, _, err := pager.Next(ctx); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	cancel()
	for i := 0; i < 4; i++ {
		if _, _, err := pager.Next(ctx); err != nil {
			break
		}
	}
	opens, closes, _ := f.counts()
	if opens != 1 || closes != 1 {
		t.Fatalf("pit lifecycle opens=%d closes=%d, want 1/1", opens, closes)
	}
}

// 多 tag 单快照（方案 A）：同 name 下 ≥2 个有数据的 tag，单 PIT 且数据完整。
func TestSharedPITMultiTagSingleSnapshot(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("t1-%d", i), "t1", float64(i))
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:01:%02d+08:00", i), fmt.Sprintf("t2-%d", i), "t2", float64(10+i))
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTestTags(t, srv.URL, []string{"t1", "t2"})
	ctx := context.Background()
	pager, err := qsvc.OpenSharedPIT(ctx, "c1", []BranchSpec{{
		BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0",
		Fields: []string{"data.summary.cpuPercent"},
		From:   "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 4,
	}})
	if err != nil {
		t.Fatalf("OpenSharedPIT: %v", err)
	}
	got := drainPager(t, pager, ctx)
	pager.Close()

	times := got["job_cpu"]
	if len(times) != 6 {
		t.Fatalf("records=%d, want 6 (两 tag 数据完整)", len(times))
	}
	for i := 1; i < len(times); i++ {
		if times[i-1] < times[i] {
			t.Fatalf("not desc: %v", times)
		}
	}
	opens, closes, searches := f.counts()
	if opens != 1 {
		t.Fatalf("PIT opens=%d, want 1 (方案 A 单快照)", opens)
	}
	if closes != 1 {
		t.Fatalf("PIT closes=%d, want 1", closes)
	}
	if searches != 2 {
		t.Fatalf("searches=%d, want 2 (6 条/页大小 4)", searches)
	}
}

func TestSharedPITPerBranchPageSize(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 5; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("c%d", i), "t1", float64(i))
	}
	for i := 1; i <= 3; i++ {
		pocIoHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10), fmt.Sprintf("io%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	ctx := context.Background()
	pager, err := qsvc.OpenSharedPIT(ctx, "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 2},
		{BranchID: "job_io", Collector: "new_io_usage", Job: "73992885.0", Fields: []string{"data.job_total.rchar"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 5},
	})
	if err != nil {
		t.Fatalf("OpenSharedPIT: %v", err)
	}
	got := drainPager(t, pager, ctx)
	pager.Close()

	if len(got["job_cpu"]) != 5 || len(got["job_io"]) != 3 {
		t.Fatalf("branch counts: cpu=%d io=%d, want 5/3", len(got["job_cpu"]), len(got["job_io"]))
	}
	// cpu: 2+2+1 = 3 页；io: 3 条 < 页大小 5 → 1 页
	opens, closes, searches := f.counts()
	if searches != 4 || opens != 1 || closes != 1 {
		t.Fatalf("counts searches=%d opens=%d closes=%d, want 4/1/1", searches, opens, closes)
	}
}

func drainPagerWithErr(pager *SharedPITPager, ctx context.Context) (int, error) {
	total := 0
	for {
		_, recs, err := pager.Next(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
		total += len(recs)
	}
}

// 记录预算跨分支共享：两分支合计超限即终止（kind=logical_request_budget），PIT 释放。
func TestSharedPITRecordBudgetSharedAcrossBranches(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("c%d", i), "t1", float64(i))
		pocIoHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10), fmt.Sprintf("io%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	ctx := context.Background()
	pager, err := qsvc.OpenSharedPITWithOptions(ctx, "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 3},
		{BranchID: "job_io", Collector: "new_io_usage", Job: "73992885.0", Fields: []string{"data.job_total.rchar"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 3},
	}, SharedPITOptions{Budget: StreamBudget{MaxRecords: 4}})
	if err != nil {
		t.Fatalf("OpenSharedPITWithOptions: %v", err)
	}

	got, gotErr := drainPagerWithErr(pager, ctx)
	if got != 3 {
		t.Fatalf("delivered=%d, want 3 (页级记账，超限页不交付)", got)
	}
	var qe *QueryError
	if !errors.As(gotErr, &qe) || qe.Kind != "logical_request_budget" {
		t.Fatalf("err=%v, want logical_request_budget", gotErr)
	}
	opens, closes, _ := f.counts()
	if opens != 1 || closes != 1 {
		t.Fatalf("pit lifecycle opens=%d closes=%d, want 1/1", opens, closes)
	}
}

// 字节预算：首响应即超限 → 不交付任何记录，错误终止。
func TestSharedPITByteBudget(t *testing.T) {
	f := newPocFakeES()
	pocCpuHit(f, "2026-09-17T10:00:01+08:00", "c1", "t1", 1)
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	ctx := context.Background()
	pager, err := qsvc.OpenSharedPITWithOptions(ctx, "c1", []BranchSpec{{
		BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"},
		From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 3,
	}}, SharedPITOptions{Budget: StreamBudget{MaxBytes: 1}})
	if err != nil {
		t.Fatalf("OpenSharedPITWithOptions: %v", err)
	}

	got, gotErr := drainPagerWithErr(pager, ctx)
	if got != 0 {
		t.Fatalf("delivered=%d, want 0", got)
	}
	var qe *QueryError
	if !errors.As(gotErr, &qe) || qe.Kind != "logical_request_budget" {
		t.Fatalf("err=%v, want logical_request_budget", gotErr)
	}
}

// 预算内正常交付（边界 == 上限不触发）。
func TestSharedPITBudgetWithinLimit(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 3; i++ {
		pocCpuHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i), fmt.Sprintf("c%d", i), "t1", float64(i))
		pocIoHit(f, fmt.Sprintf("2026-09-17T10:00:%02d+08:00", i+10), fmt.Sprintf("io%d", i), "t1", float64(i))
	}
	srv := f.server(t)
	defer srv.Close()

	qsvc, _ := newQueryServiceForTest(t, srv.URL)
	ctx := context.Background()
	pager, err := qsvc.OpenSharedPITWithOptions(ctx, "c1", []BranchSpec{
		{BranchID: "job_cpu", Collector: "cpumem", Job: "73992885.0", Fields: []string{"data.summary.cpuPercent"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 3},
		{BranchID: "job_io", Collector: "new_io_usage", Job: "73992885.0", Fields: []string{"data.job_total.rchar"},
			From: "2026-09-17T10:00:00+08:00", To: "2026-09-17T11:00:00+08:00", PageSize: 3},
	}, SharedPITOptions{Budget: StreamBudget{MaxRecords: 6}})
	if err != nil {
		t.Fatalf("OpenSharedPITWithOptions: %v", err)
	}

	got, gotErr := drainPagerWithErr(pager, ctx)
	if gotErr != nil {
		t.Fatalf("unexpected error: %v", gotErr)
	}
	if got != 6 {
		t.Fatalf("delivered=%d, want 6", got)
	}
}
