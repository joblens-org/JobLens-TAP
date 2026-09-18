package detail

import (
	"math"
	"reflect"
	"testing"
)

const bucketW = 10_000

func newAcc(t *testing.T, metrics ...MetricSpec) *ChartBucketAccumulator {
	t.Helper()
	axis, err := NewBucketAxis(bucketW)
	if err != nil {
		t.Fatalf("axis: %v", err)
	}
	acc, err := NewChartBucketAccumulator(axis, metrics)
	if err != nil {
		t.Fatalf("accumulator: %v", err)
	}
	return acc
}

func metricsOf(t *testing.T, summary map[string]any) map[string]any {
	t.Helper()
	m, ok := summary["metrics"].(map[string]any)
	if !ok {
		t.Fatalf("metrics missing in %v", summary)
	}
	return m
}

func assertEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\ngot:  %#v\nwant: %#v", got, want)
	}
}

func mustValue(t *testing.T, acc *ChartBucketAccumulator, ts int, metric string, v float64) []map[string]any {
	t.Helper()
	out, err := acc.AddValue(ts, metric, v)
	if err != nil {
		t.Fatalf("AddValue(%d,%s): %v", ts, metric, err)
	}
	return out
}

func mustHist(t *testing.T, acc *ChartBucketAccumulator, ts int, metric string, row []float64, series string) []map[string]any {
	t.Helper()
	out, err := acc.AddHistogram(ts, metric, row, series)
	if err != nil {
		t.Fatalf("AddHistogram(%d,%s): %v", ts, metric, err)
	}
	return out
}

func TestEpochAlignmentAcrossQueryWindows(t *testing.T) {
	first, _ := NewBucketAxis(bucketW)
	second, _ := NewBucketAxis(bucketW)
	ts := 123_456
	if first.BucketID(ts) != 12 || second.BucketID(ts) != 12 {
		t.Fatalf("bucket_id=%d/%d, want 12", first.BucketID(ts), second.BucketID(ts))
	}
	if first.BucketStart(12) != 120_000 || second.BucketStart(12) != 120_000 {
		t.Fatalf("bucket_start=%d/%d", first.BucketStart(12), second.BucketStart(12))
	}
	if first.BucketID(119_999) != 11 {
		t.Fatalf("119_999 -> %d", first.BucketID(119_999))
	}
	if first.BucketID(120_000) != 12 {
		t.Fatalf("120_000 -> %d", first.BucketID(120_000))
	}
	// floor 对负 ts 向下取整（非向零截断）
	if first.BucketID(-1) != -1 {
		t.Fatalf("-1 -> %d, want -1 (floor)", first.BucketID(-1))
	}
	if first.BucketStart(-1) != -bucketW {
		t.Fatalf("bucket_start(-1)=%d", first.BucketStart(-1))
	}
}

func TestAxisRejectsNonPositiveWidth(t *testing.T) {
	for _, width := range []int{0, -1, -10_000} {
		if _, err := NewBucketAxis(width); err == nil || err.Error() != "bucket_width_ms_must_be_positive" {
			t.Fatalf("width=%d err=%v", width, err)
		}
	}
}

func TestAccumulatorOutputIdenticalAcrossQueryWindows(t *testing.T) {
	run := func() []map[string]any {
		acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"})
		out := mustValue(t, acc, 1_000, "cpu", 3.0)
		out = append(out, mustValue(t, acc, 21_000, "cpu", 5.0)...)
		return append(out, acc.Flush()...)
	}
	first, second := run(), run()
	assertEqual(t, first, second)
	ids := []int{first[0]["bucket_id"].(int), first[1]["bucket_id"].(int)}
	assertEqual(t, ids, []int{0, 2}) // 桶 1 无样本不物化
}

func TestScalarMinMaxAndNullGap(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"}, MetricSpec{Name: "mem", Kind: "scalar"})
	closed := mustValue(t, acc, 1_000, "cpu", 5.0)
	closed = append(closed, mustValue(t, acc, 9_999, "cpu", 9.0)...)
	closed = append(closed, mustValue(t, acc, 30_000, "cpu", 7.0)...)
	if len(closed) != 1 {
		t.Fatalf("closed=%d, want 1", len(closed))
	}
	b0 := closed[0]
	if b0["bucket_id"] != 0 || b0["bucket_start"] != 0 || b0["incomplete"] != false {
		t.Fatalf("b0=%v", b0)
	}
	assertEqual(t, metricsOf(t, b0)["cpu"], map[string]any{"min": 5.0, "max": 9.0})
	assertEqual(t, metricsOf(t, b0)["mem"], nil)
	final := acc.Flush()
	if len(final) != 1 || final[0]["bucket_id"] != 3 {
		t.Fatalf("flush=%v", final)
	}
	assertEqual(t, metricsOf(t, final[0])["cpu"], map[string]any{"min": 7.0, "max": 7.0})
	assertEqual(t, metricsOf(t, final[0])["mem"], nil)
}

func TestCounterMinMaxFirstLastMonotone(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "rchar", Kind: "counter"})
	mustValue(t, acc, 1_000, "rchar", 100.0)
	mustValue(t, acc, 8_000, "rchar", 200.0)
	summaries := append(mustValue(t, acc, 11_000, "rchar", 300.0), acc.Flush()...)
	assertEqual(t, metricsOf(t, summaries[0])["rchar"], map[string]any{"min": 100.0, "max": 200.0})
	assertEqual(t, metricsOf(t, summaries[1])["rchar"], map[string]any{"min": 300.0, "max": 300.0})
}

func TestCloseOutputStableAndAddAfterCloseRaises(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"})
	mustValue(t, acc, 1_000, "cpu", 1.0)
	summary, err := acc.Close(0)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertEqual(t, summary, map[string]any{
		"bucket_id": 0, "bucket_start": 0, "incomplete": false,
		"metrics": map[string]any{"cpu": map[string]any{"min": 1.0, "max": 1.0}},
	})
	if acc.OpenBucketID() != nil {
		t.Fatal("open bucket must be nil after close")
	}
	_, err = acc.AddValue(5_000, "cpu", 2.0)
	var closed *ClosedBucketError
	if !asClosedBucket(err, &closed) || closed.BucketID != 0 {
		t.Fatalf("late sample err=%v", err)
	}
	if _, err := acc.Close(0); err == nil {
		t.Fatal("double close must fail")
	}
	if out := acc.Flush(); len(out) != 0 {
		t.Fatalf("flush after close=%v", out)
	}
}

func asClosedBucket(err error, target **ClosedBucketError) bool {
	if err == nil {
		return false
	}
	if e, ok := err.(*ClosedBucketError); ok {
		*target = e
		return true
	}
	return false
}

func TestOlderBucketAfterLargerObservedRaises(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"})
	mustValue(t, acc, 25_000, "cpu", 1.0)
	if _, err := acc.AddValue(15_000, "cpu", 1.0); err == nil {
		t.Fatal("sealed empty bucket must reject")
	}
}

func TestTailIncompleteWithoutClosingAndCloseSupersedes(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"})
	mustValue(t, acc, 21_000, "cpu", 4.0)
	t1, err := acc.Tail(2)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if t1["incomplete"] != true || t1["bucket_id"] != 2 {
		t.Fatalf("t1=%v", t1)
	}
	assertEqual(t, metricsOf(t, t1)["cpu"], map[string]any{"min": 4.0, "max": 4.0})
	if id := acc.OpenBucketID(); id == nil || *id != 2 {
		t.Fatalf("open=%v", id)
	}
	mustValue(t, acc, 22_000, "cpu", 8.0)
	t2, _ := acc.Tail(2)
	assertEqual(t, metricsOf(t, t2)["cpu"], map[string]any{"min": 4.0, "max": 8.0})
	final, err := acc.Close(2)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if final["incomplete"] != false {
		t.Fatalf("final=%v", final)
	}
	assertEqual(t, metricsOf(t, final)["cpu"], metricsOf(t, t2)["cpu"])
	if _, err := acc.Tail(2); err == nil {
		t.Fatal("tail after close must fail")
	}
}

func TestCloseTailMisuseDeterministicErrors(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"})
	if _, err := acc.Close(7); err == nil || err.Error() != "bucket_not_materialized:7" {
		t.Fatalf("close future bucket err=%v", err)
	}
	mustValue(t, acc, 1_000, "cpu", 1.0)
	mustValue(t, acc, 31_000, "cpu", 2.0)
	if _, err := acc.Close(0); err == nil {
		t.Fatal("close sealed must fail")
	}
	if _, err := acc.Tail(9); err == nil || err.Error() != "bucket_not_materialized:9" {
		t.Fatalf("tail unmaterialized err=%v", err)
	}
}

func TestDetailLastWinsAndIdentityDuplicateKeepsFirst(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "fileIO", Kind: "detail"})
	mustDetail(t, acc, 1_000, "fileIO", "/a", map[string]any{"rchar": 1}, 0)
	mustDetail(t, acc, 9_000, "fileIO", "/a", map[string]any{"rchar": 2}, 0)
	mustDetail(t, acc, 9_000, "fileIO", "/a", map[string]any{"rchar": 999}, 0)
	summaries := append(mustDetail(t, acc, 21_000, "fileIO", "/b", map[string]any{"rchar": 7}, 0), acc.Flush()...)
	assertEqual(t, metricsOf(t, summaries[0])["fileIO"], map[string]any{"/a": map[string]any{"rchar": 2}})
	assertEqual(t, metricsOf(t, summaries[1])["fileIO"], map[string]any{"/b": map[string]any{"rchar": 7}})
}

func mustDetail(t *testing.T, acc *ChartBucketAccumulator, ts int, metric, identity string, value any, size int) []map[string]any {
	t.Helper()
	out, err := acc.AddDetail(ts, metric, identity, value, size)
	if err != nil {
		t.Fatalf("AddDetail: %v", err)
	}
	return out
}

func TestHistogramDiffThenSumTelescopingAndResetClamp(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "read_hist", Kind: "histogram"})
	if out := mustHist(t, acc, 1_000, "read_hist", []float64{10.0, 20.0}, ""); len(out) != 0 {
		t.Fatalf("first=%v", out)
	}
	if out := mustHist(t, acc, 5_000, "read_hist", []float64{13.0, 22.0}, ""); len(out) != 0 {
		t.Fatalf("second=%v", out)
	}
	out := mustHist(t, acc, 21_000, "read_hist", []float64{15.0, 30.0}, "")
	if len(out) != 1 {
		t.Fatalf("cross-bucket out=%v", out)
	}
	assertEqual(t, metricsOf(t, out[0])["read_hist"], map[string]any{
		"value": []any{3.0, 2.0}, "series": map[string]any{"": []any{3.0, 2.0}},
	})
	out = mustHist(t, acc, 35_000, "read_hist", []float64{7.0, 45.0}, "")
	assertEqual(t, metricsOf(t, out[0])["read_hist"], map[string]any{
		"value": []any{2.0, 8.0}, "series": map[string]any{"": []any{2.0, 8.0}},
	})
	final := acc.Flush()
	assertEqual(t, metricsOf(t, final[0])["read_hist"], map[string]any{
		"value": []any{0.0, 15.0}, "series": map[string]any{"": []any{0.0, 15.0}},
	})
}

func TestHistogramFirstBucketWithoutPredecessorThreeBranches(t *testing.T) {
	// c：单样本无前驱 → null
	acc := newAcc(t, MetricSpec{Name: "h", Kind: "histogram"})
	mustHist(t, acc, 1_000, "h", []float64{7.0, 9.0}, "")
	summary := acc.Flush()
	assertEqual(t, metricsOf(t, summary[0])["h"], map[string]any{"value": nil, "series": map[string]any{"": nil}})

	// b：≥2 样本 → last − first
	acc = newAcc(t, MetricSpec{Name: "h", Kind: "histogram"})
	mustHist(t, acc, 1_000, "h", []float64{7.0, 9.0}, "")
	mustHist(t, acc, 5_000, "h", []float64{11.0, 9.5}, "")
	summary = acc.Flush()
	assertEqual(t, metricsOf(t, summary[0])["h"], map[string]any{
		"value": []any{4.0, 0.5}, "series": map[string]any{"": []any{4.0, 0.5}},
	})

	// a：前驱注入 → 单样本亦可差分
	acc = newAcc(t, MetricSpec{Name: "h", Kind: "histogram"})
	if err := acc.SetHistogramPredecessor("h", []float64{5.0, 5.0}, 500, ""); err != nil {
		t.Fatalf("predecessor: %v", err)
	}
	mustHist(t, acc, 1_000, "h", []float64{7.0, 9.0}, "")
	summary = acc.Flush()
	assertEqual(t, metricsOf(t, summary[0])["h"], map[string]any{
		"value": []any{2.0, 4.0}, "series": map[string]any{"": []any{2.0, 4.0}},
	})
}

func TestHistogramPredecessorMustPrecedeOpenBucket(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "h", Kind: "histogram"})
	mustHist(t, acc, 21_000, "h", []float64{1.0}, "")
	err := acc.SetHistogramPredecessor("h", []float64{0.0}, 25_000, "")
	if err == nil || err.Error() != "predecessor_must_precede_open_bucket" {
		t.Fatalf("err=%v", err)
	}
}

func TestHistogramMultiStreamElementwiseSumSkipsNullStreams(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "ops_hist", Kind: "histogram"})
	mustHist(t, acc, 1_000, "ops_hist", []float64{10.0, 0.0}, "h1")
	mustHist(t, acc, 5_000, "ops_hist", []float64{12.0, 2.0}, "h1")
	mustHist(t, acc, 2_000, "ops_hist", []float64{0.0, 1.0}, "h2")
	out := mustHist(t, acc, 21_000, "ops_hist", []float64{15.0, 3.0}, "h1")
	assertEqual(t, metricsOf(t, out[0])["ops_hist"], map[string]any{
		"value":  []any{2.0, 2.0},
		"series": map[string]any{"h1": []any{2.0, 2.0}, "h2": nil},
	})
	mustHist(t, acc, 22_000, "ops_hist", []float64{1.0, 1.0}, "h2")
	final := acc.Flush()
	assertEqual(t, metricsOf(t, final[0])["ops_hist"], map[string]any{
		"value":  []any{4.0, 1.0},
		"series": map[string]any{"h1": []any{3.0, 1.0}, "h2": []any{1.0, 0.0}},
	})
}

func TestFsMetadataPairsByOpIDNotArrayPosition(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "ops", Kind: "histogram"})
	mustHist(t, acc, 1_000, "ops", []float64{100.0}, "op0")
	mustHist(t, acc, 1_000, "ops", []float64{0.0}, "op1")
	mustHist(t, acc, 5_000, "ops", []float64{110.0}, "op0")
	mustHist(t, acc, 5_000, "ops", []float64{50.0}, "op1")
	out := mustHist(t, acc, 21_000, "ops", []float64{60.0}, "op1")
	out = append(out, mustHist(t, acc, 21_500, "ops", []float64{130.0}, "op0")...)
	assertEqual(t, metricsOf(t, out[0])["ops"], map[string]any{
		"value":  []any{60.0},
		"series": map[string]any{"op0": []any{10.0}, "op1": []any{50.0}},
	})
	final := acc.Flush()
	assertEqual(t, metricsOf(t, final[0])["ops"], map[string]any{
		"value":  []any{30.0},
		"series": map[string]any{"op0": []any{20.0}, "op1": []any{10.0}},
	})
}

func TestFsMetadataNewOpMidstreamSingleSampleContributesNull(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "ops", Kind: "histogram"})
	mustHist(t, acc, 1_000, "ops", []float64{100.0}, "op0")
	mustHist(t, acc, 5_000, "ops", []float64{110.0}, "op0")
	out := mustHist(t, acc, 21_000, "ops", []float64{130.0}, "op0")
	assertEqual(t, metricsOf(t, out[0])["ops"], map[string]any{"value": []any{10.0}, "series": map[string]any{"op0": []any{10.0}}})
	mustHist(t, acc, 21_500, "ops", []float64{5.0}, "op2")
	final := acc.Flush()
	assertEqual(t, metricsOf(t, final[0])["ops"], map[string]any{
		"value":  []any{20.0},
		"series": map[string]any{"op0": []any{20.0}, "op2": nil},
	})
}

func TestHistogramSumModeAccumulatesAndDedupesSameTS(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "ih", Kind: "histogram", HistogramMode: "sum"})
	mustHist(t, acc, 1_000, "ih", []float64{1.0, 2.0}, "")
	mustHist(t, acc, 2_000, "ih", []float64{3.0, 4.0}, "")
	mustHist(t, acc, 2_000, "ih", []float64{3.0, 4.0}, "")
	out := mustHist(t, acc, 21_000, "ih", []float64{5.0, 6.0}, "")
	assertEqual(t, metricsOf(t, out[0])["ih"], map[string]any{"value": []any{4.0, 6.0}, "series": map[string]any{"": []any{4.0, 6.0}}})
	final := acc.Flush()
	assertEqual(t, metricsOf(t, final[0])["ih"], map[string]any{"value": []any{5.0, 6.0}, "series": map[string]any{"": []any{5.0, 6.0}}})
}

func TestOutOfOrderWithinOpenBucketLandsCorrectly(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"}, MetricSpec{Name: "h", Kind: "histogram"})
	mustValue(t, acc, 12_000, "cpu", 5.0)
	mustValue(t, acc, 11_500, "cpu", 9.0)
	mustHist(t, acc, 12_000, "h", []float64{10.0, 10.0}, "")
	mustHist(t, acc, 11_500, "h", []float64{4.0, 2.0}, "")
	mustHist(t, acc, 11_500, "h", []float64{4.0, 2.0}, "")
	out := mustValue(t, acc, 31_000, "cpu", 6.0)
	assertEqual(t, metricsOf(t, out[0])["cpu"], map[string]any{"min": 5.0, "max": 9.0})
	assertEqual(t, metricsOf(t, out[0])["h"], map[string]any{"value": []any{6.0, 8.0}, "series": map[string]any{"": []any{6.0, 8.0}}})
	mustHist(t, acc, 31_500, "h", []float64{12.0, 12.0}, "")
	final := acc.Flush()
	assertEqual(t, metricsOf(t, final[0])["h"], map[string]any{"value": []any{2.0, 2.0}, "series": map[string]any{"": []any{2.0, 2.0}}})
	if _, err := acc.AddValue(12_500, "cpu", 1.0); err == nil {
		t.Fatal("late sample for sealed bucket must fail")
	}
}

func TestRetainedStateBoundedAcrossManyBuckets(t *testing.T) {
	acc := newAcc(t,
		MetricSpec{Name: "cpu", Kind: "scalar"},
		MetricSpec{Name: "read_hist", Kind: "histogram"},
		MetricSpec{Name: "fileIO", Kind: "detail"},
	)
	probes := map[int][2]int{}
	emitted := 0
	for b := 1; b <= 200; b++ {
		ts := b*bucketW + 100
		emitted += len(mustValue(t, acc, ts, "cpu", float64(b%7)))
		for s := 0; s < 3; s++ {
			emitted += len(mustHist(t, acc, ts, "read_hist", []float64{float64(s), 2.0, 3.0, 4.0}, "h"+string(rune('0'+s))))
		}
		emitted += len(mustDetail(t, acc, ts, "fileIO", "/f"+string(rune('0'+b%5)), map[string]any{"rchar": 12345678}, 0))
		if b == 1 || b == 2 || b == 100 || b == 200 {
			probes[b] = [2]int{acc.RetainedCells(), acc.RetainedBytes()}
		}
	}
	if probes[1] != probes[2] || probes[1] != probes[100] || probes[1] != probes[200] {
		t.Fatalf("retained not bounded: %v", probes)
	}
	if acc.SeriesCount() != 3 {
		t.Fatalf("series_count=%d, want 3", acc.SeriesCount())
	}
	emitted += len(acc.Flush())
	if emitted != 200 {
		t.Fatalf("emitted=%d, want exactly once per bucket", emitted)
	}
	if acc.RetainedCells() >= probes[200][0] {
		t.Fatalf("flush must shrink retained cells")
	}
	if acc.RetainedBytes() >= probes[200][1] {
		t.Fatalf("flush must shrink retained bytes")
	}
}

func TestMetricSpecValidation(t *testing.T) {
	cases := []struct {
		spec MetricSpec
		want string
	}{
		{MetricSpec{Name: "", Kind: "scalar"}, "empty_metric_name"},
		{MetricSpec{Name: "x", Kind: "wrong"}, "unknown_metric_kind:wrong"},
		{MetricSpec{Name: "x", Kind: "histogram", HistogramMode: "bogus"}, "unknown_histogram_mode:bogus"},
		{MetricSpec{Name: "x", Kind: "scalar", HistogramMode: "sum"}, "histogram_mode_only_for_histogram"},
	}
	for _, tc := range cases {
		if err := tc.spec.Validate(); err == nil || err.Error() != tc.want {
			t.Fatalf("spec=%+v err=%v, want %s", tc.spec, err, tc.want)
		}
	}
}

func TestConstructorRejectsDuplicateAndEmptyMetrics(t *testing.T) {
	axis, _ := NewBucketAxis(bucketW)
	if _, err := NewChartBucketAccumulator(axis, []MetricSpec{
		{Name: "cpu", Kind: "scalar"}, {Name: "cpu", Kind: "counter"},
	}); err == nil || err.Error() != "duplicate_metric:cpu" {
		t.Fatalf("duplicate err=%v", err)
	}
	if _, err := NewChartBucketAccumulator(axis, nil); err == nil || err.Error() != "empty_metrics" {
		t.Fatalf("empty err=%v", err)
	}
}

func TestUnknownMetricAndKindMismatchRejected(t *testing.T) {
	acc := newAcc(t,
		MetricSpec{Name: "cpu", Kind: "scalar"},
		MetricSpec{Name: "h", Kind: "histogram"},
		MetricSpec{Name: "f", Kind: "detail"},
	)
	if _, err := acc.AddValue(1_000, "nope", 1.0); err == nil || err.Error() != "unknown_metric:nope" {
		t.Fatalf("unknown metric err=%v", err)
	}
	if _, err := acc.AddValue(1_000, "h", 1.0); err == nil {
		t.Fatal("kind mismatch scalar on histogram must fail")
	}
	if _, err := acc.AddHistogram(1_000, "cpu", []float64{1.0}, ""); err == nil {
		t.Fatal("kind mismatch histogram on scalar must fail")
	}
	if _, err := acc.AddDetail(1_000, "h", "/a", map[string]any{"x": 1}, 0); err == nil {
		t.Fatal("kind mismatch detail on histogram must fail")
	}
	if err := acc.SetHistogramPredecessor("cpu", []float64{1.0}, 500, ""); err == nil {
		t.Fatal("kind mismatch predecessor on scalar must fail")
	}
}

func TestMalformedScalarAndHistogramRowsRejected(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "cpu", Kind: "scalar"}, MetricSpec{Name: "h", Kind: "histogram"})
	for _, bad := range []float64{nan(), inf()} {
		if _, err := acc.AddValue(1_000, "cpu", bad); err == nil || err.Error() != "scalar_value_invalid" {
			t.Fatalf("bad scalar %v err=%v", bad, err)
		}
	}
	if _, err := acc.AddHistogram(1_000, "h", nil, ""); err == nil || err.Error() != "histogram_row_empty" {
		t.Fatalf("empty row err=%v", err)
	}
	if _, err := acc.AddHistogram(1_000, "h", []float64{nan()}, ""); err == nil || err.Error() != "histogram_row_element_invalid" {
		t.Fatalf("nan element err=%v", err)
	}
	if _, err := RowFromAny([]any{1.0, "x"}); err == nil || err.Error() != "histogram_row_element_invalid" {
		t.Fatalf("string element err=%v", err)
	}
	if _, err := RowFromAny(5.0); err == nil || err.Error() != "histogram_row_not_sequence" {
		t.Fatalf("non-sequence err=%v", err)
	}
	mustHist(t, acc, 1_000, "h", []float64{1.0, 2.0}, "")
	if _, err := acc.AddHistogram(2_000, "h", []float64{1.0, 2.0, 3.0}, ""); err == nil || err.Error() != "histogram_row_width_mismatch" {
		t.Fatalf("width mismatch err=%v", err)
	}
	out := append(mustHist(t, acc, 2_000, "h", []float64{3.0, 4.0}, ""), acc.Flush()...)
	assertEqual(t, metricsOf(t, out[0])["h"], map[string]any{"value": []any{2.0, 2.0}, "series": map[string]any{"": []any{2.0, 2.0}}})
}

func TestDetailValueMustBeJSONSerializable(t *testing.T) {
	acc := newAcc(t, MetricSpec{Name: "f", Kind: "detail"})
	if _, err := acc.AddDetail(1_000, "f", "/a", make(chan int), 0); err == nil || err.Error() != "detail_value_not_json" {
		t.Fatalf("err=%v, want detail_value_not_json", err)
	}
}

func nan() float64 { return math.NaN() }
func inf() float64 { return math.Inf(1) }
