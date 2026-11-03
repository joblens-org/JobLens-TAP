package jobs

// overview_test.go cluster_overview 分组纯逻辑单测（方案 v4.1 Task 3）：
// RUNNING-only 分布口径、jobTypeOf 回退、空名桶跳过、count 降序 / 同数 name 升序、
// top 20 截断，以及 Overview 对 AllJobs 三范围语义的继承（走真实 restd 编排）。

import (
	"context"
	"fmt"
	"testing"
)

// overviewRow 构造分组输入行（hepType 为空串时键仍存在，对齐调度器 Raw 的真实形态）。
func overviewRow(jobID, status, hepType, jobType, nodeList, group string) map[string]any {
	return map[string]any{
		"jobId":            jobID,
		"jobStatus":        status,
		"HepJob_JobType":   hepType,
		"jobType":          jobType,
		"JobNodeList":      nodeList,
		"owner":            "alice",
		"HepJob_RealGroup": group,
	}
}

func assertNameCounts(t *testing.T, label string, got []NameCount, want []NameCount) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s[%d] = %v, want %v", label, i, got[i], want[i])
		}
	}
}

// ① 分布只统计 RUNNING；jobTypeOf：HepJob_JobType 优先回退 jobType；空名桶跳过；
// count 降序、同数 name 升序（by_group 的 cms/juno 同数按 name 升序）。
func TestBuildOverviewRunningOnlyAndOrdering(t *testing.T) {
	rows := []map[string]any{
		// HepJob_JobType 优先：jobType "ignored" 不参与。
		overviewRow("1.0", "RUNNING", "jupyter", "ignored", "slot1@node01.example.com", "juno"),
		// HepJob_JobType 空 → 回退 jobType。
		overviewRow("2.0", "RUNNING", "", "jupyter", "slot1@node01.example.com", "juno"),
		overviewRow("3.0", "RUNNING", "simulation", "", "slot1@node02.example.com", "cms"),
		// RUNNING 但无 host/type：空名桶必须跳过（不产生 "" 桶）。
		overviewRow("4.0", "RUNNING", "", "", "", "cms"),
		// 非 RUNNING 不进分布，但计入 Stats。
		overviewRow("5.0", "IDLE", "jupyter", "", "slot1@node01.example.com", "juno"),
		overviewRow("6.0", "HOLDING", "", "jupyter", "", ""),
	}
	got := BuildOverview(rows)
	if got.Total != 6 {
		t.Fatalf("Total=%d want 6", got.Total)
	}
	wantStats := Stats{Total: 6, Running: 4, Idle: 1, Holding: 1, Completed: 0, Other: 0}
	if got.Stats != wantStats {
		t.Fatalf("Stats=%+v want %+v", got.Stats, wantStats)
	}
	assertNameCounts(t, "by_job_type", got.ByJobType, []NameCount{{"jupyter", 2}, {"simulation", 1}})
	assertNameCounts(t, "by_host", got.ByHost, []NameCount{{"node01", 2}, {"node02", 1}})
	assertNameCounts(t, "by_group", got.ByGroup, []NameCount{{"cms", 2}, {"juno", 2}})
}

// ② top 20：21 个桶截断到 20；count 降序（alpha 在首）+ 同数 name 升序（t01..t19），
// t20 及之后被截断。
func TestOverviewTopLimitsToTwenty(t *testing.T) {
	counts := map[string]int{"alpha": 2}
	for i := 1; i <= 25; i++ {
		counts[fmt.Sprintf("t%02d", i)] = 1
	}
	top := overviewTop(counts, OverviewTopLimit)
	if len(top) != 20 {
		t.Fatalf("top 应截断到 20：got=%d", len(top))
	}
	if top[0] != (NameCount{"alpha", 2}) {
		t.Fatalf("count 降序首位应为 alpha：%v", top[0])
	}
	for i := 1; i < 20; i++ {
		want := fmt.Sprintf("t%02d", i)
		if top[i] != (NameCount{want, 1}) {
			t.Fatalf("同数应按 name 升序 top[%d]=%v want {%s 1}", i, top[i], want)
		}
	}
}

// ③ Overview 继承 AllJobs 的取数链（真实 restd 编排）：condorClassad 为 RUNNING
// （jobstatus 2）、type t、group g、无 remotehost（host 空桶跳过）。
func TestOverviewAggregatesAllJobsRange(t *testing.T) {
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorClassad(1, "alice", 1000)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	got, err := svc.Overview(context.Background(), AllJobsParams{
		ClusterName: "c", Username: "alice", Groups: []string{"g-a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 1 || got.Stats.Running != 1 {
		t.Fatalf("Total=%d Running=%d", got.Total, got.Stats.Running)
	}
	assertNameCounts(t, "by_job_type", got.ByJobType, []NameCount{{"t", 1}})
	assertNameCounts(t, "by_group", got.ByGroup, []NameCount{{"g", 1}})
	if len(got.ByHost) != 0 {
		t.Fatalf("无 remotehost 不应产生 host 桶：%v", got.ByHost)
	}
}
