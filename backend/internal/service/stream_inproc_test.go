package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/joblens/tap/internal/model"
)

func TestPOCStreamRawInProcMatchesStreamRaw(t *testing.T) {
	f := newPocFakeES()
	for i := 1; i <= 4; i++ {
		f.add("cpumem_collector_2026.09.17",
			fmt.Sprintf("2026-09-17T10:00:0%d+08:00", i),
			fmt.Sprintf("a%d", i),
			map[string]any{
				"hostname": "h1",
				"job_info": map[string]any{"NativeJobID": "73992885.0"},
				"data":     map[string]any{"summary": map[string]any{"cpuPercent": float64(i)}},
			})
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
	if _, err := ssvc.StreamRawInProc(context.Background(), req, []string{"c1"}, sink); err != nil {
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
}
