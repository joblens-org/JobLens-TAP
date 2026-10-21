package detail

import (
	"context"
	"iter"
	"testing"

	"github.com/joblens/tap/internal/model"
)

type scriptedStream struct {
	events []BranchEvent
	err    error
	// gotBranches 记录调用方传入的分支（断言 PlanBranches → Messages 的传递）。
	gotBranches []BranchPlan
}

func (s *scriptedStream) Messages(_ context.Context, branches []BranchPlan) iter.Seq2[BranchEvent, error] {
	s.gotBranches = branches
	return func(yield func(BranchEvent, error) bool) {
		if s.err != nil {
			yield(BranchEvent{}, s.err)
			return
		}
		for _, ev := range s.events {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func cpuRecord(ts string, cpu float64) model.Record {
	return model.Record{
		Collector: "cpumem",
		Time:      ts,
		Host:      "h1",
		Cluster:   "c1",
		Data:      map[string]any{"summary": map[string]any{"cpuPercent": cpu}},
	}
}

func bucketPlan(chartID string) *BranchPlan {
	return &BranchPlan{
		BranchID: "cpumem@x/y", Collector: "cpumem",
		FromTime: "2026-01-01T00:00:00Z", ToTime: "2026-01-01T00:01:00Z",
		ChartIDs: []string{chartID},
	}
}

func detailInput() DetailStreamInput {
	chart := *baseChart()
	chart.ChartID = "c1"
	chart.Mode = "raw"
	chart.From = "2026-01-01T00:00:00Z"
	chart.To = "2026-01-01T00:01:00Z"
	chart.BucketWidthMS, chart.TargetPoints = nil, nil
	return DetailStreamInput{
		Charts:   []ChartRequest{chart},
		From:     chart.From,
		To:       chart.To,
		Pipeline: DefaultPipelineConfig(),
	}
}

func TestDetailStreamEmitsMetaRecordsAndDone(t *testing.T) {
	plan := bucketPlan("c1")
	up := &scriptedStream{events: []BranchEvent{
		{Plan: plan, Records: []model.Record{cpuRecord("2026-01-01T00:00:50Z", 1), cpuRecord("2026-01-01T00:00:40Z", 2)}},
		{Done: &StreamDone{Returned: 2, Complete: true, StopReason: "exhausted"}},
	}}
	in := detailInput()
	var frames []byte
	if err := DetailStream(context.Background(), up, in, func(chunk []byte) error {
		frames = append(frames, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("DetailStream: %v", err)
	}
	parsed := parseFrames(t, frames)
	if len(parsed) < 3 {
		t.Fatalf("frames=%d, want meta+section+done", len(parsed))
	}
	if parsed[0]["type"] != "meta" {
		t.Fatalf("first frame must be meta: %v", parsed[0]["type"])
	}
	last := parsed[len(parsed)-1]
	if last["type"] != "done" {
		t.Fatalf("last frame must be done: %v", last["type"])
	}
	data := last["data"].(map[string]any)
	if data["returned"] != float64(2) || data["complete"] != true {
		t.Fatalf("done=%v", data)
	}
	resolution := data["resolution"].(map[string]any)
	if resolution["representation"] != "raw" {
		t.Fatalf("resolution=%v", resolution)
	}
	if data["covered_until"] != in.To {
		t.Fatalf("covered_until=%v, want to", data["covered_until"])
	}
}

func TestDetailStreamLegacySingleChart(t *testing.T) {
	plan := bucketPlan("default")
	up := &scriptedStream{events: []BranchEvent{
		{Plan: plan, Records: []model.Record{cpuRecord("2026-01-01T00:00:50Z", 1)}},
		{Done: &StreamDone{Returned: 1, Complete: true, StopReason: "exhausted"}},
	}}
	in := DetailStreamInput{
		Outputs:  map[string]string{"job_cpu": "resources"},
		From:     "2026-01-01T00:00:00Z",
		To:       "2026-01-01T00:01:00Z",
		Pipeline: DefaultPipelineConfig(),
	}
	var frames []byte
	if err := DetailStream(context.Background(), up, in, func(chunk []byte) error {
		frames = append(frames, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("DetailStream: %v", err)
	}
	if !framesContain(frames, `"chart_id":"default"`) {
		t.Fatalf("legacy chart_id missing: %s", frames)
	}
}

func TestDetailStreamUpstreamErrorPropagates(t *testing.T) {
	up := &scriptedStream{err: &ProtocolError{Kind: "logical_request_budget"}}
	in := detailInput()
	err := DetailStream(context.Background(), up, in, func(chunk []byte) error { return nil })
	if err == nil || err.Error() != "logical_request_budget" {
		t.Fatalf("err=%v", err)
	}
}

func TestDetailStreamSkipsRecordsWithoutProjectedData(t *testing.T) {
	// 字段投影未命中（如 GPU 空闲文档只有 data.process_data=[]）时 ES 不返回
	// data 包裹；该记录应被跳过，而不是让整条流以 invalid_raw_record 中断。
	plan := bucketPlan("c1")
	empty := cpuRecord("2026-01-01T00:00:49Z", 0)
	empty.Data = nil
	up := &scriptedStream{events: []BranchEvent{
		{Plan: plan, Records: []model.Record{
			cpuRecord("2026-01-01T00:00:50Z", 1),
			empty,
		}},
		{Done: &StreamDone{Returned: 2, Complete: true, StopReason: "exhausted"}},
	}}
	var frames []byte
	err := DetailStream(context.Background(), up, detailInput(), func(chunk []byte) error {
		frames = append(frames, chunk...)
		return nil
	})
	if err != nil {
		t.Fatalf("DetailStream: %v", err)
	}
	parsed := parseFrames(t, frames)
	last := parsed[len(parsed)-1]
	data := last["data"].(map[string]any)
	if data["returned"] != float64(2) || data["complete"] != true {
		t.Fatalf("done=%v", data)
	}

	// 全部记录都无投影字段（GPU 空闲作业的实际形态）：流应正常收尾为空数据，
	// 而不是以 error 帧中断。
	emptyOnly := cpuRecord("2026-01-01T00:00:50Z", 0)
	emptyOnly.Data = nil
	up = &scriptedStream{events: []BranchEvent{
		{Plan: plan, Records: []model.Record{emptyOnly}},
		{Done: &StreamDone{Returned: 1, Complete: true, StopReason: "exhausted"}},
	}}
	frames = nil
	if err := DetailStream(context.Background(), up, detailInput(), func(chunk []byte) error {
		frames = append(frames, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("DetailStream (empty only): %v", err)
	}
	parsed = parseFrames(t, frames)
	last = parsed[len(parsed)-1]
	data = last["data"].(map[string]any)
	if data["returned"] != float64(1) || data["complete"] != true {
		t.Fatalf("empty done=%v", data)
	}
	if sections := countFrameType(parsed, "section"); sections != 0 {
		t.Fatalf("section frames=%d, want 0", sections)
	}

	// 缺少 collector/time 仍是协议错误，不能被静默跳过。
	broken := cpuRecord("2026-01-01T00:00:50Z", 1)
	broken.Collector = ""
	up = &scriptedStream{events: []BranchEvent{
		{Plan: plan, Records: []model.Record{broken}},
		{Done: &StreamDone{Returned: 1, Complete: true, StopReason: "exhausted"}},
	}}
	err = DetailStream(context.Background(), up, detailInput(), func(chunk []byte) error { return nil })
	if err == nil || err.Error() != "invalid_raw_record" {
		t.Fatalf("err=%v, want invalid_raw_record", err)
	}
}

func countFrameType(frames []map[string]any, kind string) int {
	count := 0
	for _, frame := range frames {
		if frame["type"] == kind {
			count++
		}
	}
	return count
}

type fakeAggregatedFetcher struct {
	points  []*RawPoint
	err     error
	calls   int
	gotPlan BranchPlan
	gotJob  string
}

func (f *fakeAggregatedFetcher) FetchAggregated(_ context.Context, plan BranchPlan, cluster, job string) ([]*RawPoint, error) {
	f.calls++
	f.gotPlan = plan
	f.gotJob = job
	if f.err != nil {
		return nil, f.err
	}
	return f.points, nil
}

func TestMessagesAggregatedBranchFetchesPoints(t *testing.T) {
	aggregatedPlan := BranchPlan{
		BranchID: "cpumem@x/y", Collector: "cpumem",
		Source: "timeseries", ChartIDs: []string{"c1"},
		AggregatedOutputs: []string{"job_cpu"}, IntervalMS: 1000,
	}
	fetcher := &fakeAggregatedFetcher{points: []*RawPoint{
		{Collector: "cpumem", Time: "t1", Host: "h1", Cluster: "c1", Data: map[string]any{"summary": map[string]any{"cpuPercent": 5.0}}},
		{Collector: "cpumem", Time: "t2", Host: "h1", Cluster: "c1", Data: map[string]any{"summary": map[string]any{"cpuPercent": 1.0}}},
	}}
	opener := &fakeOpener{pager: &fakePager{}}
	rs := NewRecordStreamWithDeps(opener, fetcher, UpstreamConfig{ClusterRef: "c1", Job: "j1"})

	var plans []string
	records := 0
	var done *StreamDone
	for ev, err := range rs.Messages(context.Background(), []BranchPlan{aggregatedPlan}) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Done != nil {
			done = ev.Done
			continue
		}
		plans = append(plans, ev.Plan.Source)
		records += len(ev.Records)
	}
	if fetcher.calls != 1 {
		t.Fatalf("fetcher calls=%d, want 1", fetcher.calls)
	}
	if len(plans) != 1 || plans[0] != "timeseries" {
		t.Fatalf("plans=%v", plans)
	}
	if records != 2 {
		t.Fatalf("records=%d, want 2", records)
	}
	if done == nil || done.Returned != 2 || !done.Complete {
		t.Fatalf("done=%+v", done)
	}
	if opener.calls != 0 {
		t.Fatalf("pager must not open for aggregated-only branches: calls=%d", opener.calls)
	}
	if fetcher.gotJob != "j1" {
		t.Fatalf("job=%q", fetcher.gotJob)
	}
}

func TestSelectedDetailStreamAggregatesDoneAcrossClusters(t *testing.T) {
	// 两个 cluster：section 帧透传、done 重汇总、内层 meta 被过滤
	newUpstream := func(cluster string) RecordStream {
		plan := bucketPlan("c1")
		return &scriptedStream{events: []BranchEvent{
			{Plan: plan, Records: []model.Record{cpuRecord("2026-01-01T00:00:50Z", 1)}},
			{Done: &StreamDone{Returned: 1, Complete: true, StopReason: "exhausted"}},
		}}
	}
	chart := *baseChart()
	chart.ChartID = "c1"
	chart.Mode = "raw"
	chart.From = "2026-01-01T00:00:00Z"
	chart.To = "2026-01-01T00:01:00Z"
	chart.BucketWidthMS, chart.TargetPoints = nil, nil
	in := SelectedDetailStreamInput{
		Clusters:    []string{"c1", "c2"},
		Selection:   DetailSelection{Charts: []ChartRequest{chart}, Outputs: chart.Outputs},
		Params:      map[string]string{"from": chart.From, "to": chart.To},
		Pipeline:    DefaultPipelineConfig(),
		NewUpstream: newUpstream,
	}
	var frames []byte
	if err := SelectedDetailStream(context.Background(), in, func(chunk []byte) error {
		frames = append(frames, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("SelectedDetailStream: %v", err)
	}
	parsed := parseFrames(t, frames)
	metaCount := 0
	var doneData map[string]any
	for _, frame := range parsed {
		if frame["type"] == "meta" {
			metaCount++
		}
		if frame["type"] == "done" {
			doneData = frame["data"].(map[string]any)
		}
	}
	if metaCount != 1 {
		t.Fatalf("meta frames=%d, want exactly 1 (inner meta filtered)", metaCount)
	}
	if doneData == nil {
		t.Fatal("done frame missing")
	}
	if doneData["returned"] != float64(2) {
		t.Fatalf("returned=%v, want 2", doneData["returned"])
	}
	if doneData["complete"] != true || doneData["snapshot_atomic"] != false || doneData["snapshot_scope"] != "per_branch_query_only" {
		t.Fatalf("done=%v", doneData)
	}
	if _, ok := doneData["covered_until"]; !ok {
		t.Fatalf("covered_until missing: %v", doneData)
	}
}

func TestSelectedDetailStreamCoveredUntilPrefersBranchOnTie(t *testing.T) {
	// 非尾桶 bucket 图：分支值 = chart.to 原文（+08:00），回退值 = params.to（UTC），
	// 两者同刻时取分支——对齐 legacy min(..., key=instant) 不改写窗口原文。
	newUpstream := func(cluster string) RecordStream {
		plan := bucketPlan("c1")
		records := []model.Record{
			cpuRecord("2026-09-17T10:00:50+08:00", 1),
			cpuRecord("2026-09-17T10:00:49+08:00", 1),
			cpuRecord("2026-09-17T10:00:48+08:00", 1),
			cpuRecord("2026-09-17T10:00:47+08:00", 1),
			cpuRecord("2026-09-17T10:00:46+08:00", 1),
			cpuRecord("2026-09-17T10:00:45+08:00", 1),
		}
		return &scriptedStream{events: []BranchEvent{
			{Plan: plan, Records: records},
			{Done: &StreamDone{Returned: 6, Complete: true, StopReason: "exhausted"}},
		}}
	}
	chart := *baseChart()
	chart.ChartID = "c1"
	chart.Mode = "auto"
	chart.From = "2026-09-17T10:00:00+08:00"
	chart.To = "2026-09-17T10:01:00+08:00"
	chart.BucketWidthMS = intp2(60000)
	chart.TargetPoints = intp2(1)
	in := SelectedDetailStreamInput{
		Clusters:    []string{"c1"},
		Selection:   DetailSelection{Charts: []ChartRequest{chart}, Outputs: chart.Outputs},
		Params:      map[string]string{"from": "2026-09-17T02:00:00+00:00", "to": "2026-09-17T02:01:00+00:00"},
		Pipeline:    DefaultPipelineConfig(),
		NewUpstream: newUpstream,
	}
	var frames []byte
	if err := SelectedDetailStream(context.Background(), in, func(chunk []byte) error {
		frames = append(frames, chunk...)
		return nil
	}); err != nil {
		t.Fatalf("SelectedDetailStream: %v", err)
	}
	var doneData map[string]any
	for _, frame := range parseFrames(t, frames) {
		if frame["type"] == "done" {
			doneData = frame["data"].(map[string]any)
		}
	}
	if doneData == nil {
		t.Fatal("done frame missing")
	}
	if got := doneData["covered_until"]; got != chart.To {
		t.Fatalf("covered_until=%v, want 分支原文 %q", got, chart.To)
	}
}
