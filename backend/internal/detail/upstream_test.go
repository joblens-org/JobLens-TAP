package detail

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

type pagerStep struct {
	branchID string
	records  []model.Record
	err      error
}

type fakePager struct {
	steps  []pagerStep
	idx    int
	closes int
}

func (p *fakePager) Next(ctx context.Context) (string, []model.Record, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if p.idx >= len(p.steps) {
		return "", nil, io.EOF
	}
	s := p.steps[p.idx]
	p.idx++
	if s.err != nil {
		return "", nil, s.err
	}
	return s.branchID, s.records, nil
}

func (p *fakePager) Close() { p.closes++ }

type fakeOpener struct {
	pager      *fakePager
	err        error
	calls      int
	gotCluster string
	gotSpecs   []service.BranchSpec
	gotOpts    service.SharedPITOptions
}

func (o *fakeOpener) OpenPager(_ context.Context, clusterRef string, specs []service.BranchSpec, opts service.SharedPITOptions) (BranchPager, error) {
	o.calls++
	o.gotCluster = clusterRef
	o.gotSpecs = specs
	o.gotOpts = opts
	if o.err != nil {
		return nil, o.err
	}
	return o.pager, nil
}

func rec(ts string) model.Record { return model.Record{Time: ts, Collector: "cpumem"} }

func twoBranches() []BranchPlan {
	return []BranchPlan{
		{BranchID: "b1", Collector: "cpumem", Fields: []string{"data.a"}, FromTime: "f1", ToTime: "t1", ChartIDs: []string{"c1", "c2"}},
		{BranchID: "b2", Collector: "new_io_usage", Fields: []string{"data.b"}, FromTime: "f1", ToTime: "t1", ChartIDs: []string{"c3"}},
	}
}

func TestMessagesMultiBranchDeliversAndAggregatesDone(t *testing.T) {
	pager := &fakePager{steps: []pagerStep{
		{branchID: "b1", records: []model.Record{rec("t5"), rec("t4")}},
		{branchID: "b2", records: []model.Record{rec("t3")}},
		{branchID: "b1", records: []model.Record{rec("t2")}},
	}}
	opener := &fakeOpener{pager: pager}
	rs := NewRecordStreamWithOpener(opener, UpstreamConfig{ClusterRef: "c1", Job: "j1", Concurrency: 2})

	var plans []string
	records := 0
	var done *StreamDone
	for ev, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Done != nil {
			done = ev.Done
			continue
		}
		if ev.Plan == nil {
			t.Fatal("records event without plan")
		}
		plans = append(plans, ev.Plan.BranchID)
		records += len(ev.Records)
	}

	if records != 4 {
		t.Fatalf("records=%d, want 4", records)
	}
	if len(plans) != 3 || plans[0] != "b1" || plans[1] != "b2" || plans[2] != "b1" {
		t.Fatalf("plans=%v", plans)
	}
	if done == nil || done.Returned != 4 || !done.Complete || done.StopReason != "exhausted" {
		t.Fatalf("done=%+v", done)
	}
	if pager.closes != 1 {
		t.Fatalf("pager closes=%d, want 1", pager.closes)
	}
	if opener.gotCluster != "c1" || opener.gotOpts.Concurrency != 2 {
		t.Fatalf("opener got cluster=%q opts=%+v", opener.gotCluster, opener.gotOpts)
	}
	if len(opener.gotSpecs) != 2 {
		t.Fatalf("specs=%d, want 2", len(opener.gotSpecs))
	}
	spec := opener.gotSpecs[0]
	if spec.BranchID != "b1" || spec.Collector != "cpumem" || spec.Job != "j1" || spec.From != "f1" || spec.To != "t1" {
		t.Fatalf("spec conversion wrong: %+v", spec)
	}
}

func TestMessagesEarlyExitReleasesPager(t *testing.T) {
	pager := &fakePager{steps: []pagerStep{
		{branchID: "b1", records: []model.Record{rec("t1")}},
		{branchID: "b1", records: []model.Record{rec("t0")}},
	}}
	rs := NewRecordStreamWithOpener(&fakeOpener{pager: pager}, UpstreamConfig{ClusterRef: "c1", Job: "j1"})

	count := 0
	for ev, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Done != nil {
			t.Fatal("done must not be reached after early exit")
		}
		count++
		break
	}
	if count != 1 {
		t.Fatalf("events=%d, want 1", count)
	}
	if pager.closes != 1 {
		t.Fatalf("pager not released on early exit: closes=%d", pager.closes)
	}
}

func TestMessagesUpstreamErrorPropagatesAndReleases(t *testing.T) {
	upstreamErr := errors.New("es down")
	pager := &fakePager{steps: []pagerStep{
		{branchID: "b1", records: []model.Record{rec("t1")}},
		{err: upstreamErr},
	}}
	rs := NewRecordStreamWithOpener(&fakeOpener{pager: pager}, UpstreamConfig{ClusterRef: "c1", Job: "j1"})

	var gotErr error
	for _, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			gotErr = err
			break
		}
	}
	if !errors.Is(gotErr, upstreamErr) {
		t.Fatalf("err=%v, want upstream error", gotErr)
	}
	if pager.closes != 1 {
		t.Fatalf("pager not released after error: closes=%d", pager.closes)
	}
}

func TestMessagesSkipsTimeseriesBranches(t *testing.T) {
	pager := &fakePager{}
	opener := &fakeOpener{pager: pager}
	rs := NewRecordStreamWithOpener(opener, UpstreamConfig{ClusterRef: "c1", Job: "j1"})

	branches := []BranchPlan{
		{BranchID: "b1", Collector: "cpumem", FromTime: "f1", ToTime: "t1"},
		{BranchID: "agg1", Collector: "cpumem", Source: "timeseries", ChartIDs: []string{"c9"}},
	}
	for _, err := range rs.Messages(context.Background(), branches) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if len(opener.gotSpecs) != 1 || opener.gotSpecs[0].BranchID != "b1" {
		t.Fatalf("timeseries branch leaked into specs: %+v", opener.gotSpecs)
	}
	if pager.closes != 1 {
		t.Fatalf("pager closes=%d, want 1", pager.closes)
	}
}

func TestMessagesOpenerErrorPropagates(t *testing.T) {
	openErr := errors.New("no data branches")
	rs := NewRecordStreamWithOpener(&fakeOpener{err: openErr}, UpstreamConfig{ClusterRef: "c1", Job: "j1"})

	var gotErr error
	for _, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			gotErr = err
			break
		}
	}
	if !errors.Is(gotErr, openErr) {
		t.Fatalf("err=%v, want opener error", gotErr)
	}
}

func TestMessagesAdmissionRejectedSkipsPager(t *testing.T) {
	limited := NewAdmission(AdmissionLimits{Total: 1, Agent: 8, Subject: 8, Cluster: 8})
	id := QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneDetail}
	if err := limited.Enter(id); err != nil {
		t.Fatalf("pre-enter: %v", err)
	}
	defer limited.Leave(id)

	opener := &fakeOpener{pager: &fakePager{}}
	rs := NewRecordStreamWithOpener(opener, UpstreamConfig{ClusterRef: "c1", Job: "j1", Admission: limited, Identity: id})

	var gotErr error
	for _, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			gotErr = err
			break
		}
	}
	var qe *service.QueryError
	if !errors.As(gotErr, &qe) || qe.Status != service.StatusTooManyRequests || qe.Kind != "AdmissionError" {
		t.Fatalf("err=%v, want 429 AdmissionError", gotErr)
	}
	if opener.calls != 0 {
		t.Fatalf("pager opened despite admission rejection: calls=%d", opener.calls)
	}
}

func TestMessagesAdmissionReleasedOnEarlyExit(t *testing.T) {
	a := NewAdmission(AdmissionLimits{Total: 1, Agent: 8, Subject: 8, Cluster: 8})
	pager := &fakePager{steps: []pagerStep{{branchID: "b1", records: []model.Record{rec("t1")}}}}
	rs := NewRecordStreamWithOpener(&fakeOpener{pager: pager}, UpstreamConfig{
		ClusterRef: "c1", Job: "j1", Admission: a, Identity: QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneDetail},
	})

	for ev, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Done != nil {
			t.Fatal("done must not be reached after early exit")
		}
		break
	}
	probe := QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneDetail}
	if err := a.Enter(probe); err != nil {
		t.Fatalf("admission slot not released: %v", err)
	}
	a.Leave(probe)
}

func TestMessagesPassesBudgetToOpener(t *testing.T) {
	opener := &fakeOpener{pager: &fakePager{}}
	rs := NewRecordStreamWithOpener(opener, UpstreamConfig{
		ClusterRef: "c1", Job: "j1",
		Budget: service.StreamBudget{MaxRecords: 7, MaxBytes: 99},
	})
	for _, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if opener.gotOpts.Budget.MaxRecords != 7 || opener.gotOpts.Budget.MaxBytes != 99 {
		t.Fatalf("budget not propagated: %+v", opener.gotOpts.Budget)
	}
}

func TestMessagesBudgetErrorPropagates(t *testing.T) {
	budgetErr := service.NewQueryError(service.StatusBadGateway, "logical_request_budget", "over")
	pager := &fakePager{steps: []pagerStep{
		{branchID: "b1", records: []model.Record{rec("t1")}},
		{err: budgetErr},
	}}
	rs := NewRecordStreamWithOpener(&fakeOpener{pager: pager}, UpstreamConfig{ClusterRef: "c1", Job: "j1"})

	var gotErr error
	for _, err := range rs.Messages(context.Background(), twoBranches()) {
		if err != nil {
			gotErr = err
			break
		}
	}
	var qe *service.QueryError
	if !errors.As(gotErr, &qe) || qe.Kind != "logical_request_budget" {
		t.Fatalf("err=%v, want logical_request_budget", gotErr)
	}
	if pager.closes != 1 {
		t.Fatalf("pager not released after budget error: closes=%d", pager.closes)
	}
}

func TestMessagesProjectsBranchFieldsUnderDataRoot(t *testing.T) {
	// 分支字段是相对 data 的路径；ES 投影必须带 data. 根，否则记录失去 data 包裹。
	plan := BranchPlan{BranchID: "cpumem@t1/t2", Collector: "cpumem", Fields: []string{"summary.cpuPercent"}, ChartIDs: []string{"c1"}}
	pager := &fakePager{steps: []pagerStep{{
		branchID: plan.BranchID,
		records: []model.Record{{
			Collector: "cpumem", Time: "2026-09-16T10:00:00+0800",
			Data: map[string]any{"summary": map[string]any{"cpuPercent": 1.0}},
		}},
	}}}
	opener := &fakeOpener{pager: pager}
	rs := NewRecordStreamWithOpener(opener, UpstreamConfig{ClusterRef: "c1", Job: "j1"})
	for range rs.Messages(context.Background(), []BranchPlan{plan}) {
	}
	if len(opener.gotSpecs) != 1 {
		t.Fatalf("specs=%d, want 1", len(opener.gotSpecs))
	}
	got := opener.gotSpecs[0].Fields
	if len(got) != 1 || got[0] != "data.summary.cpuPercent" {
		t.Fatalf("fields=%v, want [data.summary.cpuPercent]", got)
	}
}
