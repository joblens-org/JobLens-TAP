package detail

import (
	"testing"
)

func rawChart(id string) *ChartRequest {
	c := baseChart()
	c.ChartID = id
	c.Mode = "raw"
	return c
}

func TestPlanBranchesMergesIdenticalCharts(t *testing.T) {
	first, second := rawChart("a"), rawChart("b")
	plans, err := PlanBranches([]ChartRequest{*first, *second}, "", "raw", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("plans=%d, want 1", len(plans))
	}
	p := plans[0]
	if p.Collector != "cpumem" {
		t.Fatalf("collector=%q", p.Collector)
	}
	assertEqual(t, p.Fields, []string{"summary.cpuPercent"})
	assertEqual(t, p.ChartIDs, []string{"a", "b"})
	if p.ToTime != "2026-01-01T00:01:00Z" || p.FromTime == "" {
		t.Fatalf("window=%q..%q", p.FromTime, p.ToTime)
	}
}

func TestPlanBranchesSplitsByRangeAndMergesSameCollector(t *testing.T) {
	first := rawChart("a")
	otherRange := rawChart("b")
	otherRange.To = "2026-01-01T00:02:00Z"
	plans, err := PlanBranches([]ChartRequest{*first, *otherRange}, "", "raw", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("plans=%d, want 2 (distinct ranges)", len(plans))
	}
	otherOutputs := rawChart("b")
	otherOutputs.Outputs = map[string]string{"job_mem": "resources"}
	plans, err = PlanBranches([]ChartRequest{*first, *otherOutputs}, "", "raw", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("plans=%d, want merged 1", len(plans))
	}
	assertEqual(t, plans[0].Fields, []string{"summary.cpuPercent", "summary.mem_rss_kb"})
	assertEqual(t, plans[0].ChartIDs, []string{"a", "b"})
}

func TestPlanBranchesAppliesSinceLookback(t *testing.T) {
	chart := rawChart("a")
	// since-60s 早于窗口起点 → from 保持窗口起点（Python 用例的实际行为）
	plans, err := PlanBranches([]ChartRequest{*chart}, "2026-01-01T00:00:30Z", "raw", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	if plans[0].FromTime != "2026-01-01T00:00:00+00:00" {
		t.Fatalf("from=%q, want window start", plans[0].FromTime)
	}
	// since 足够晚 → from = since - lookback
	plans, err = PlanBranches([]ChartRequest{*chart}, "2026-01-01T00:01:30Z", "raw", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	got, _ := Instant(plans[0].FromTime)
	want, _ := Instant("2026-01-01T00:00:30Z")
	if got != want {
		t.Fatalf("from=%q (%v), want %v", plans[0].FromTime, got, want)
	}
	if plans[0].ToTime != "2026-01-01T00:01:00Z" {
		t.Fatalf("to=%q", plans[0].ToTime)
	}
}

func TestPlanBranchesSplitsOneChartAcrossCollectors(t *testing.T) {
	chart := rawChart("a")
	chart.Outputs = map[string]string{"job_cpu": "resources", "job_net": "network"}
	plans, err := PlanBranches([]ChartRequest{*chart}, "", "raw", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	collectorSet := map[string]bool{}
	for _, p := range plans {
		collectorSet[p.Collector] = true
	}
	if len(collectorSet) != 2 || !collectorSet["cpumem"] || !collectorSet["net"] {
		t.Fatalf("collectors=%v, want cpumem+net", collectorSet)
	}
	for _, p := range plans {
		assertEqual(t, p.ChartIDs, []string{"a"})
	}
}

func TestPlanBranchesAggregatedBranchWhenTimeseriesSource(t *testing.T) {
	chart := baseChart() // auto + bucket_width 1000 + target_points 100
	plans, err := PlanBranches([]ChartRequest{*chart}, "", "timeseries", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("plans=%d, want single aggregated branch", len(plans))
	}
	p := plans[0]
	if p.Source != "timeseries" || p.Collector != "cpumem" || p.IntervalMS != 1000 {
		t.Fatalf("plan=%+v", p)
	}
	assertEqual(t, p.AggregatedOutputs, []string{"job_cpu"})
	assertEqual(t, p.ChartIDs, []string{"a"})
}

func TestPlanBranchesRawModeNeverAggregates(t *testing.T) {
	chart := baseChart()
	chart.Mode = "raw"
	plans, err := PlanBranches([]ChartRequest{*chart}, "", "timeseries", 60)
	if err != nil {
		t.Fatalf("PlanBranches: %v", err)
	}
	if len(plans) != 1 || plans[0].Source == "timeseries" {
		t.Fatalf("raw mode must stay raw: %+v", plans)
	}
}

func TestSynthesizeAggregatedZeroPolicyAndNetShape(t *testing.T) {
	spec, _ := Aggregatable("job_cpu")
	cpu := SynthesizeAggregated(spec, "c1", []map[string]any{
		{"metric": "cpu", "label": "h1", "timestamp": "t1", "value": 5.0},
		{"metric": "cpu", "label": "h1", "timestamp": "t2", "value": 0.0},
	})
	if len(cpu) != 1 {
		t.Fatalf("points=%d, want 1 (all-zero bucket dropped)", len(cpu))
	}
	if cpu[0].Host != "h1" || cpu[0].Cluster != "c1" || cpu[0].Time != "t1" {
		t.Fatalf("point=%+v", cpu[0])
	}
	assertEqual(t, cpu[0].Data["summary"], map[string]any{"cpuPercent": 5.0})

	netSpec, _ := Aggregatable("job_net")
	net := SynthesizeAggregated(netSpec, "c1", []map[string]any{
		{"metric": "net_send_rate", "label": "h1", "timestamp": "t1", "value": 9.0},
		{"metric": "net_recv_rate", "label": "h1", "timestamp": "t1", "value": 1.0},
	})
	if len(net) != 1 {
		t.Fatalf("net points=%d", len(net))
	}
	summary := net[0].Data["summary"].(map[string]any)
	connections := summary["connections"].([]any)
	assertEqual(t, connections[0], map[string]any{"send_rate": 9.0, "recv_rate": 1.0})
}

func TestSynthesizeAggregatedSkipsInvalidRecords(t *testing.T) {
	spec, _ := Aggregatable("job_cpu")
	points := SynthesizeAggregated(spec, "c1", []map[string]any{
		{"metric": "cpu", "label": "h1", "timestamp": "", "value": 5.0},
		{"metric": "cpu", "label": "h1", "timestamp": "t1", "value": "not-a-number"},
	})
	if len(points) != 0 {
		t.Fatalf("points=%v, want none", points)
	}
	if points != nil {
		t.Fatalf("points must be nil")
	}
}
