package detail

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func intp2(v int) *int { return &v }

func bucketChart(from, to string, widthMS, targetPoints int) ChartRequest {
	c := *baseChart()
	c.ChartID = "c1"
	c.Mode = "auto"
	c.From = from
	c.To = to
	c.BucketWidthMS = intp2(widthMS)
	c.TargetPoints = intp2(targetPoints)
	return c
}

func rawModeChart(from, to string, targetPoints int) ChartRequest {
	c := *baseChart()
	c.ChartID = "c1"
	c.Mode = "raw"
	c.From = from
	c.To = to
	c.BucketWidthMS = nil
	c.TargetPoints = intp2(targetPoints)
	return c
}

func cpuPoint(ts string, cpu float64) *RawPoint {
	return &RawPoint{
		Collector: "cpumem",
		Time:      ts,
		Host:      "h1",
		Cluster:   "c1",
		Data:      map[string]any{"summary": map[string]any{"cpuPercent": cpu}},
	}
}

func parseFrames(t *testing.T, chunks []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(chunks), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatalf("bad frame %q: %v", raw, err)
		}
		out = append(out, frame)
	}
	return out
}

func framesContain(chunks []byte, needle string) bool {
	return strings.Contains(string(chunks), needle)
}

func TestPipelineAutoSwitchesToBucket(t *testing.T) {
	// 窗口 [t0, t0+12s]，页大小 1s；10 个去重位置 > target 4 → bucket
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(4)
	p, err := NewChartPipeline(bucketChart("2026-01-01T00:00:00Z", "2026-01-01T00:00:12Z", 1000, 4), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	base, _ := Instant("2026-01-01T00:00:00Z")
	for i := 9; i >= 0; i-- {
		point := cpuPoint(isoFormatUTC(base+float64(i)), float64(i))
		if err := p.Push(point, nil, 0); err != nil {
			t.Fatalf("push %d: %v", i, err)
		}
	}
	if p.Representation() != RepresentationBucket {
		t.Fatalf("representation=%q, want bucket", p.Representation())
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	if len(chunks) == 0 {
		t.Fatal("no frames")
	}
	if !framesContain(chunks, `"representation":"bucket"`) {
		t.Fatalf("frames must carry bucket representation: %s", chunks)
	}
	for _, frame := range parseFrames(t, chunks) {
		if frame["type"] != "section" && frame["type"] != "meta" {
			t.Fatalf("unexpected frame type %v", frame["type"])
		}
	}
}

func TestPipelineWideDocLocksRaw(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(1000)
	cfg.ChartBufferBytes = 100 // 极小字节阈值 → 首条即锁 raw
	p, err := NewChartPipeline(bucketChart("2026-01-01T00:00:00Z", "2026-01-01T00:01:00Z", 1000, 1000), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	if err := p.Push(cpuPoint("2026-01-01T00:00:10Z", 1), nil, 0); err != nil {
		t.Fatalf("push: %v", err)
	}
	if p.Representation() != RepresentationRaw {
		t.Fatalf("representation=%q, want raw (byte lock)", p.Representation())
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	if !framesContain(chunks, `"representation":"raw"`) {
		t.Fatalf("frames must carry raw representation: %s", chunks)
	}
}

func TestPipelineRawDirtySlicesOnly(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(8) // count = 4（每桶 1s）
	// 窗口 [0,4s) epoch 0；target_points=8 → count=4
	p, err := NewChartPipeline(rawModeChart("1970-01-01T00:00:00Z", "1970-01-01T00:00:04Z", 8), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	base := 0.0
	if err := p.Push(cpuPoint(isoFormatUTC(base+3.5), 3), nil, 0); err != nil {
		t.Fatalf("push: %v", err)
	}
	if err := p.Push(cpuPoint(isoFormatUTC(base+1.5), 1), nil, 0); err != nil {
		t.Fatalf("push: %v", err)
	}
	batch, err := p.Drain()
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	frames := parseFrames(t, batch)
	if len(frames) == 0 {
		t.Fatal("drain must emit dirty slices")
	}
	payload := frames[0]["data"].(map[string]any)["payload"].(map[string]any)
	stamps := payload["timestamp"].([]any)
	if len(stamps) != 2 {
		t.Fatalf("dirty slice stamps=%v, want 2 (only dirty buckets)", stamps)
	}
	final, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	finalFrames := parseFrames(t, final)
	if len(finalFrames) == 0 {
		t.Fatal("finish must emit full grid")
	}
	finalPayload := finalFrames[0]["data"].(map[string]any)["payload"].(map[string]any)
	if got := len(finalPayload["timestamp"].([]any)); got != 4 {
		t.Fatalf("final grid stamps=%d, want 4 (full count)", got)
	}
}

func TestPipelineCoveredUntilTailIncomplete(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(4)
	// 桶宽 1s；查询 to = 2.5s；最后样本落在桶 2（[2s,3s) 越过 to）→ tail
	p, err := NewChartPipeline(bucketChart("1970-01-01T00:00:00Z", "1970-01-01T00:00:02.500Z", 1000, 4), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	// 6 个降序位置触发 bucket 判定；最后样本落在桶 2（[2s,3s) 越过 to=2.5s）→ tail
	for _, ts := range []float64{2.2, 1.4, 1.2, 0.9, 0.5, 0.2} {
		point := cpuPoint(isoFormatUTC(ts), ts)
		if err := p.Push(point, nil, 0); err != nil {
			t.Fatalf("push %v: %v", ts, err)
		}
	}
	if p.Representation() != RepresentationBucket {
		t.Fatalf("representation=%q", p.Representation())
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	if !framesContain(chunks, `"tail_incomplete":true`) {
		t.Fatalf("tail bucket must be flagged: %s", chunks)
	}
	wantCovered, _ := Instant("1970-01-01T00:00:02Z")
	gotCovered, _ := Instant(p.CoveredUntil())
	if gotCovered != wantCovered {
		t.Fatalf("covered_until=%q, want bucket 2 start", p.CoveredUntil())
	}
}

func TestPipelineStateBudgetErrorOnHugeDetail(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(4)
	cfg.StateCells = 1 // 仅允许极少单元
	p, err := NewChartPipeline(bucketChart("1970-01-01T00:00:00Z", "1970-01-01T00:00:10Z", 1000, 4), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	// bucket 判定后推入大量 detail 样本（job_io files）
	big := make([]any, 50)
	for i := range big {
		big[i] = map[string]any{"path": "/data/x", "pos": float64(i)}
	}
	ioPoint := func(ts string) *RawPoint {
		return &RawPoint{
			Collector: "new_io_usage",
			Time:      ts,
			Host:      "h1",
			Cluster:   "c1",
			Data:      map[string]any{"files": big},
		}
	}
	chart := *baseChart()
	chart.ChartID = "c1"
	chart.Outputs = map[string]string{"job_io": "fileio"}
	chart.Mode = "raw" // raw 路径的稀疏树预约同样受 StateBudget 约束
	chart.From = "1970-01-01T00:00:00Z"
	chart.To = "1970-01-01T00:00:10Z"
	chart.BucketWidthMS, chart.TargetPoints = nil, nil
	p, err = NewChartPipeline(chart, cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	var gotErr error
	for i := 50; i >= 0; i-- {
		if err := p.Push(ioPoint(isoFormatUTC(float64(i)*0.1)), nil, 0); err != nil {
			gotErr = err
			break
		}
	}
	if gotErr == nil || gotErr.Error() != "detail_state_budget" {
		t.Fatalf("err=%v, want detail_state_budget", gotErr)
	}
}

func TestPipelineRejectsRawOrderAndEntityBudget(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(100)
	p, err := NewChartPipeline(rawModeChart("1970-01-01T00:00:00Z", "1970-01-01T01:00:00Z", 100), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	if err := p.Push(cpuPoint("1970-01-01T00:00:10Z", 1), nil, 0); err != nil {
		t.Fatalf("push: %v", err)
	}
	// 升序破坏 → raw_order
	if err := p.Push(cpuPoint("1970-01-01T00:00:20Z", 1), nil, 0); err == nil || err.Error() != "raw_order" {
		t.Fatalf("err=%v, want raw_order", err)
	}
	// 同 ts 重复 → 去重（无错）
	if err := p.Push(cpuPoint("1970-01-01T00:00:10Z", 2), nil, 0); err != nil {
		t.Fatalf("duplicate ts must dedupe: %v", err)
	}
	// entity 超限
	small := DefaultPipelineConfig()
	small.MaxPoints = intp2(100)
	small.Entities = 1
	p2, err := NewChartPipeline(rawModeChart("1970-01-01T00:00:00Z", "1970-01-01T01:00:00Z", 100), small)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	if err := p2.Push(cpuPoint("1970-01-01T00:00:10Z", 1), nil, 0); err != nil {
		t.Fatalf("push: %v", err)
	}
	other := cpuPoint("1970-01-01T00:00:09Z", 1)
	other.Host = "h2"
	if err := p2.Push(other, nil, 0); err == nil || err.Error() != "entity_budget" {
		t.Fatalf("err=%v, want entity_budget", err)
	}
}

func TestPipelineAggregatedRequiresRaw(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(4)
	p, err := NewChartPipeline(bucketChart("1970-01-01T00:00:00Z", "1970-01-01T00:00:10Z", 1000, 4), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	// 强制 bucket 判定
	for i := 4; i >= 0; i-- {
		if err := p.Push(cpuPoint(isoFormatUTC(float64(i)), 1), nil, 0); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	if p.Representation() != RepresentationBucket {
		t.Fatalf("representation=%q", p.Representation())
	}
	err = p.PushAggregated(cpuPoint(isoFormatUTC(1.0), 5), nil, 0)
	if err == nil || err.Error() != "aggregated_requires_raw" {
		t.Fatalf("err=%v, want aggregated_requires_raw", err)
	}
}

func TestPipelineCoveredUntilTailIsUTC(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(4)
	// 尾桶分支：legacy 用 datetime.fromtimestamp(ts, timezone.utc).isoformat()，
	// 故即使窗口是 +08:00，输出也必须落在 UTC（+00:00）。
	p, err := NewChartPipeline(bucketChart("2026-09-17T10:00:00+08:00", "2026-09-17T10:00:02.500+08:00", 1000, 4), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	base, err := Instant("2026-09-17T10:00:00+08:00")
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	for _, offset := range []float64{2.2, 1.4, 1.2, 0.9, 0.5, 0.2} {
		ts := base + offset
		if err := p.Push(cpuPoint(isoFormatUTC(ts), ts), nil, 0); err != nil {
			t.Fatalf("push %v: %v", ts, err)
		}
	}
	if _, err := p.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	got := p.CoveredUntil()
	want := isoFormatUTC(base + 2)
	if got != want {
		t.Fatalf("covered_until=%q, want %q (尾桶恒 UTC)", got, want)
	}
}

// ioPoint 构造 new_io_usage 样本：job_total 携带 syscr/syscw 累计计数器。
func ioPoint(ts string, syscr, syscw float64) *RawPoint {
	return &RawPoint{
		Collector: "new_io_usage",
		Time:      ts,
		Host:      "h1",
		Cluster:   "c1",
		Data: map[string]any{
			"job_total": map[string]any{"syscr": syscr, "syscw": syscw},
		},
	}
}

func ioChart(mode string, from, to string, widthMS, targetPoints int) ChartRequest {
	c := *baseChart()
	c.ChartID = "chart_io"
	c.Outputs = map[string]string{"job_io": "fileio"}
	c.Mode = mode
	c.From, c.To = from, to
	if widthMS > 0 {
		c.BucketWidthMS = intp2(widthMS)
	} else {
		c.BucketWidthMS = nil
	}
	c.TargetPoints = intp2(targetPoints)
	return c
}

// ioSectionValue 取指定 output 的 section 帧 payload.value。
func ioSectionValue(t *testing.T, chunks []byte, output string) map[string]any {
	t.Helper()
	for _, frame := range parseFrames(t, chunks) {
		if frame["type"] != "section" {
			continue
		}
		data, _ := frame["data"].(map[string]any)
		if data["output"] != output {
			continue
		}
		payload, _ := data["payload"].(map[string]any)
		value, _ := payload["value"].(map[string]any)
		return value
	}
	t.Fatalf("no %s section frame in %s", output, chunks)
	return nil
}

func TestPipelineIopsDifferencedFromSyscallCounters(t *testing.T) {
	// 4 个可见样本 + target 3：第 5 条到达时超过点数阈值 → auto 转 bucket。
	// read_iops/write_iops 必须由相邻样本的 syscr/syscw 差分得出，而非逐条
	// 适配的首点 0；最旧样本无更早前驱时为 null（不冒充 0）。
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(3)
	p, err := NewChartPipeline(ioChart("auto", "1970-01-01T00:00:00Z", "1970-01-01T00:00:05Z", 1000, 3), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	samples := []struct {
		at           float64
		syscr, syscw float64
	}{
		{4, 50, 500}, {3, 40, 400}, {2, 30, 300}, {1, 20, 200}, {0, 10, 100},
	}
	for _, sample := range samples {
		if err := p.Push(ioPoint(isoFormatUTC(sample.at), sample.syscr, sample.syscw), nil, 0); err != nil {
			t.Fatalf("push %v: %v", sample.at, err)
		}
	}
	if p.Representation() != RepresentationBucket {
		t.Fatalf("representation=%q, want bucket", p.Representation())
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	value := ioSectionValue(t, chunks, "job_io")
	rate := map[string]any{"min": 10.0, "max": 10.0}
	wantRead := []any{nil, rate, rate, rate, rate}
	if got := value["read_iops"]; !reflect.DeepEqual(got, wantRead) {
		t.Fatalf("read_iops=%v, want %v", got, wantRead)
	}
	wantWrite := []any{nil, map[string]any{"min": 100.0, "max": 100.0}, map[string]any{"min": 100.0, "max": 100.0}, map[string]any{"min": 100.0, "max": 100.0}, map[string]any{"min": 100.0, "max": 100.0}}
	if got := value["write_iops"]; !reflect.DeepEqual(got, wantWrite) {
		t.Fatalf("write_iops=%v, want %v", got, wantWrite)
	}
}

func TestPipelineRawIopsFromSyscallCounters(t *testing.T) {
	// raw 网格 [0,4s) 每 1s 一格：t=3/2 的样本有更早后继 → 真实差分；t=1
	// 在 Finish 仍挂起（无更早前驱）→ null。旧实现整列 null。
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(8)
	p, err := NewChartPipeline(ioChart("raw", "1970-01-01T00:00:00Z", "1970-01-01T00:00:04Z", 0, 8), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	for _, sample := range []struct {
		at           float64
		syscr, syscw float64
	}{{3, 30, 300}, {2, 20, 200}, {1, 10, 100}} {
		if err := p.Push(ioPoint(isoFormatUTC(sample.at), sample.syscr, sample.syscw), nil, 0); err != nil {
			t.Fatalf("push %v: %v", sample.at, err)
		}
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	want := []any{nil, nil, 10.0, 10.0}
	seen := 0
	for _, frame := range parseFrames(t, chunks) {
		if frame["type"] != "section" {
			continue
		}
		data, _ := frame["data"].(map[string]any)
		if data["output"] != "job_io" || data["aggregation"] != "min" {
			continue
		}
		seen++
		payload, _ := data["payload"].(map[string]any)
		value, _ := payload["value"].(map[string]any)
		if got := value["read_iops"]; !reflect.DeepEqual(got, want) {
			t.Fatalf("read_iops=%v, want %v", got, want)
		}
	}
	if seen != 1 {
		t.Fatalf("job_io min frames=%d, want 1", seen)
	}
}

func TestPipelineIopsUsesLookbackPredecessor(t *testing.T) {
	// lower 之前的样本不交付，但仍作为更早前驱参与差分：t=2 的速率来自
	// t=1（低于 since=2），而不是 null。
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(8)
	cfg.Since = "1970-01-01T00:00:02Z"
	p, err := NewChartPipeline(ioChart("raw", "1970-01-01T00:00:00Z", "1970-01-01T00:00:04Z", 0, 8), cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	for _, sample := range []struct {
		at           float64
		syscr, syscw float64
	}{{3, 30, 300}, {2, 20, 200}, {1, 10, 100}} {
		if err := p.Push(ioPoint(isoFormatUTC(sample.at), sample.syscr, sample.syscw), nil, 0); err != nil {
			t.Fatalf("push %v: %v", sample.at, err)
		}
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	want := []any{nil, nil, 10.0, 10.0}
	for _, frame := range parseFrames(t, chunks) {
		if frame["type"] != "section" {
			continue
		}
		data, _ := frame["data"].(map[string]any)
		if data["output"] != "job_io" || data["aggregation"] != "min" {
			continue
		}
		payload, _ := data["payload"].(map[string]any)
		value, _ := payload["value"].(map[string]any)
		if got := value["read_iops"]; !reflect.DeepEqual(got, want) {
			t.Fatalf("read_iops=%v, want %v", got, want)
		}
	}
}

func TestPipelineCoveredUntilNonTailEchoesWindow(t *testing.T) {
	cfg := DefaultPipelineConfig()
	cfg.MaxPoints = intp2(4)
	// 非尾桶分支：legacy 直接回显 self.chart.to 原文，不做时区归一化。
	chart := bucketChart("2026-09-17T10:00:00+08:00", "2026-09-17T10:00:10+08:00", 1000, 4)
	p, err := NewChartPipeline(chart, cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	base, err := Instant("2026-09-17T10:00:00+08:00")
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	for _, offset := range []float64{9.5, 9.2, 8.5, 5.0, 1.0, 0.2} {
		ts := base + offset
		if err := p.Push(cpuPoint(isoFormatUTC(ts), ts), nil, 0); err != nil {
			t.Fatalf("push %v: %v", ts, err)
		}
	}
	if _, err := p.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if got := p.CoveredUntil(); got != chart.To {
		t.Fatalf("covered_until=%q, want 窗口原文 %q", got, chart.To)
	}
}

// gpuPoint GPU 采样点（raw 适配形态：summary 下每个标量都是单元素列表）。
func gpuPoint(ts string, util, memUsed float64) *RawPoint {
	return &RawPoint{
		Collector: "gpu",
		Time:      ts,
		Host:      "gpu036",
		Cluster:   "c1",
		Data: map[string]any{"summary": map[string]any{
			"gpu_count":            2.0,
			"total_gpu_mem_bytes":  171798691840.0,
			"avg_gpu_util":         util,
			"avg_sm_util":          util - 5,
			"avg_mem_bw_util":      util - 20,
			"avg_gpu_mem_bw_util":  util - 30,
			"total_mem_used_bytes": memUsed,
			"devices": []any{map[string]any{
				"gpu_index": 0.0, "gpu_name": "H100", "gpu_mem_total_bytes": 85899345920.0,
				"process_type": "C", "gpu_util": util, "sm_util": util - 5,
				"mem_bw_util": util - 20, "mem_used_bytes": memUsed,
				"gpu_mem_bw_util": util - 30,
			}},
		}},
	}
}

// TestPipelineGpuRawGaugeEnvelopeAndDevices：GPU 标量必须走 raw 车道的 min/max
// 包络（与 cpu/net 一致），devices 明细仍进稀疏树；summary 不再重复承载标量。
func TestPipelineGpuRawGaugeEnvelopeAndDevices(t *testing.T) {
	cfg := DefaultPipelineConfig()
	chart := rawModeChart("1970-01-01T00:00:00Z", "1970-01-01T00:00:08Z", 8) // count=4
	chart.Outputs = map[string]string{"job_gpu": "gpu"}
	chart.OutputOrder = []string{"job_gpu"}
	p, err := NewChartPipeline(chart, cfg)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	// 同一桶两个样本 → 该桶 min/max 不同，用于确认包络确实保留。
	// TAP 契约：记录按时间降序到达（管线对 raw_order 严格校验）。
	for _, sample := range []struct {
		offset float64
		util   float64
	}{{5.0, 90}, {0.9, 95}, {0.5, 60}} {
		if err := p.Push(gpuPoint(isoFormatUTC(sample.offset), sample.util, 12e9), nil, 0); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	frames := parseFrames(t, chunks)
	byAgg := map[string]map[string]any{}
	var tree map[string]any
	for _, frame := range frames {
		data, _ := frame["data"].(map[string]any)
		if data["output"] != "job_gpu" {
			continue
		}
		agg, _ := data["aggregation"].(string)
		if agg == "raw" {
			tree = data
			continue
		}
		byAgg[agg] = data
	}
	if len(byAgg) != 2 {
		t.Fatalf("gpu raw frames must carry min+max entities, got %v", frames)
	}
	leaf := func(agg string, index int) any {
		payload, _ := byAgg[agg]["payload"].(map[string]any)
		value, _ := payload["value"].(map[string]any)
		series, _ := value["avg_gpu_util"].([]any)
		if index >= len(series) {
			t.Fatalf("%s avg_gpu_util series=%v", agg, series)
		}
		return series[index]
	}
	if low, high := leaf("min", 0), leaf("max", 0); low != 60.0 || high != 95.0 {
		t.Fatalf("bucket0 envelope = %v/%v, want 60/95", low, high)
	}
	if tree == nil {
		t.Fatal("gpu devices must still be emitted through the sparse tree")
	}
	treePayload, _ := tree["payload"].(map[string]any)
	if _, ok := treePayload["devices"]; !ok {
		t.Fatalf("tree payload lost devices: %v", treePayload)
	}
	if summary, ok := treePayload["summary"].(map[string]any); ok {
		if _, duplicated := summary["avg_gpu_util"]; duplicated {
			t.Fatalf("gpu gauge leaf duplicated into tree summary: %v", summary)
		}
	}
}

// TestPipelineGpuBucketKeepsSummaryMetrics：bucket 表示下 GPU 标量也必须入桶。
// adapt 后 avg_* 是单元素列表（[v]），只认标量的旧实现会把 5 个指标全丢掉，
// 长窗口（>target_points 采样）的 GPU 图因此没有序列。
func TestPipelineGpuBucketKeepsSummaryMetrics(t *testing.T) {
	chart := bucketChart("1970-01-01T00:00:00Z", "1970-01-01T00:00:08Z", 2000, 8)
	chart.Outputs = map[string]string{"job_gpu": "gpu"}
	chart.OutputOrder = []string{"job_gpu"}
	chart.Mode = RepresentationBucket
	p, err := NewChartPipeline(chart, DefaultPipelineConfig())
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	for _, sample := range []struct {
		offset float64
		util   float64
	}{{5.0, 90}, {0.9, 95}} {
		if err := p.Push(gpuPoint(isoFormatUTC(sample.offset), sample.util, 12e9), nil, 0); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	chunks, err := p.Finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	for _, frame := range parseFrames(t, chunks) {
		data, _ := frame["data"].(map[string]any)
		if data["output"] != "job_gpu" {
			continue
		}
		payload, _ := data["payload"].(map[string]any)
		value, ok := payload["value"].(map[string]any)
		if !ok {
			continue
		}
		util, ok := value["avg_gpu_util"].([]any)
		if !ok || len(util) == 0 {
			continue
		}
		first, ok := util[0].(map[string]any)
		if !ok {
			t.Fatalf("avg_gpu_util leaf must be {min,max}, got %v", util[0])
		}
		if first["min"] != 95.0 || first["max"] != 95.0 {
			t.Fatalf("bucket0 avg_gpu_util = %v, want min=max=95", first)
		}
		if _, ok := value["devices"]; !ok {
			t.Fatalf("bucket payload lost devices: %v", value)
		}
		return
	}
	t.Fatalf("no bucket frame carries avg_gpu_util: %s", chunks)
}
