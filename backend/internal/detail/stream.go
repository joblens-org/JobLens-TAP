package detail

import (
	"bytes"
	"context"

	"github.com/joblens/tap/internal/model"
)

// DetailStreamInput 单 cluster 详情流的编排输入。
type DetailStreamInput struct {
	Charts          []ChartRequest
	Outputs         map[string]string
	MaxPoints       *int
	Since           string
	Cluster         string // params["cluster"]（用于 point.cluster 覆盖与 meta）
	From, To        string
	ScalarSource    string
	LookbackSeconds int
	Pipeline        PipelineConfig
}

// DetailStream 单 cluster 详情流：meta → 分支记录扇出 → section/done 帧。
// 上游错误直接返回（调用方转 error 帧）；帧通过 emit 顺序交付。
func DetailStream(ctx context.Context, up RecordStream, in DetailStreamInput, emit func([]byte) error) error {
	var chartList []ChartRequest
	if len(in.Charts) > 0 {
		chartList = in.Charts
	} else {
		legacy := ChartRequest{ChartID: "default", Outputs: in.Outputs, From: in.From, To: in.To, Mode: "raw"}
		chartList = []ChartRequest{legacy}
	}
	cfg := in.Pipeline
	cfg.MaxPoints = in.MaxPoints
	cfg.Since = in.Since
	cfg.Cluster = in.Cluster

	pipelines := map[string]*ChartPipeline{}
	pipelineOrder := make([]*ChartPipeline, 0, len(chartList))
	for _, chart := range chartList {
		p, err := NewChartPipeline(chart, cfg)
		if err != nil {
			return err
		}
		pipelines[chart.ChartID] = p
		pipelineOrder = append(pipelineOrder, p)
	}
	// 内层 meta（detail_stream 形态）：聚合层会过滤它并重发完整 detail_metadata。
	metaFrom := in.From
	if in.Since != "" {
		metaFrom = in.Since
	}
	meta := map[string]any{
		"protocol_version": ProtocolVersion,
		"from":             metaFrom,
		"to":               in.To,
		"histogram_mode":   "cumulative",
		"identity_schema":  []any{"collector", "cluster", "host"},
		"query_from":       in.From,
	}
	if err := emit(line("meta", meta)); err != nil {
		return err
	}

	branches, err := PlanBranches(chartList, in.Since, in.ScalarSource, in.LookbackSeconds)
	if err != nil {
		return err
	}
	for ev, err := range up.Messages(ctx, branches) {
		if err != nil {
			return err
		}
		if ev.Done != nil {
			return finishDetailStream(pipelines, pipelineOrder, ev.Done, in, emit)
		}
		if ev.Plan == nil {
			continue
		}
		if err := fanoutRecords(pipelines, ev.Plan, ev.Records, in, emit); err != nil {
			return err
		}
	}
	return nil
}

func fanoutRecords(pipelines map[string]*ChartPipeline, plan *BranchPlan, records []model.Record, in DetailStreamInput, emit func([]byte) error) error {
	points := make([]*RawPoint, 0, len(records))
	raws := make([]map[string]any, 0, len(records))
	for i := range records {
		// 字段投影未命中任何请求路径时，ES 不返回 data 包裹（如 GPU 空闲文档
		// 只有 data.process_data=[]、没有 data.summary.*）：该记录对图形没有贡献，
		// 跳过而不是让整条流以 invalid_raw_record 中断。
		if records[i].Data == nil {
			continue
		}
		point, raw, err := RecordToRawPoint(&records[i])
		if err != nil {
			return err
		}
		if in.Cluster != "" {
			point.Cluster = in.Cluster
		}
		points = append(points, point)
		raws = append(raws, raw)
	}
	shares := recordByteShares(raws)
	aggregated := plan.Source == "timeseries"
	for i, point := range points {
		for _, chartID := range plan.ChartIDs {
			pipeline, ok := pipelines[chartID]
			if !ok {
				continue
			}
			if aggregated {
				if err := pipeline.PushAggregated(point, raws[i], shares[i]); err != nil {
					return err
				}
				continue
			}
			if err := pipeline.Push(point, raws[i], shares[i]); err != nil {
				return err
			}
			chunks, err := pipeline.Drain()
			if err != nil {
				return err
			}
			if len(chunks) > 0 {
				if err := emitFrames(chunks, emit); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func finishDetailStream(pipelines map[string]*ChartPipeline, order []*ChartPipeline, done *StreamDone, in DetailStreamInput, emit func([]byte) error) error {
	covered := []string{}
	representations := map[string]bool{}
	widths := map[int]bool{}
	pointBudgets := map[int]bool{}
	for _, pipeline := range order {
		chunks, err := pipeline.Finish()
		if err != nil {
			return err
		}
		if len(chunks) > 0 {
			if err := emitFrames(chunks, emit); err != nil {
				return err
			}
		}
		if coveredUntil := pipeline.CoveredUntil(); coveredUntil != "" {
			covered = append(covered, coveredUntil)
		}
		if representation := pipeline.Representation(); representation != "" {
			representations[representation] = true
		}
		if width := pipeline.BucketWidthMS(); width != nil {
			widths[*width] = true
		}
		if target := pipeline.TargetPoints(); target != nil {
			pointBudgets[*target] = true
		}
	}
	outputs := map[string]bool{}
	for _, pipeline := range order {
		for output := range pipeline.chart.Outputs {
			outputs[output] = true
		}
	}
	failed := done.FailedClusters
	if failed == nil {
		failed = []string{}
	}
	doneData := map[string]any{
		"returned":        done.Returned,
		"complete":        done.Complete,
		"truncated":       done.Truncated,
		"stop_reason":     done.StopReason,
		"failed_clusters": failed,
		"resolution": map[string]any{
			"method":           "time_bucket_minmax",
			"max_points":       intOrNil(in.MaxPoints),
			"outputs":          sortedKeysBool(outputs),
			MetaRepresentation: sharedValueStr(representations),
			MetaBucketWidthMS:  sharedValueInt(widths),
			MetaTargetPoints:   sharedValueInt(pointBudgets),
		},
	}
	if done.Complete && !done.Truncated {
		coveredUntil := in.To
		best, err := Instant(coveredUntil)
		if err != nil {
			return err
		}
		for _, stamp := range covered {
			epoch, err := Instant(stamp)
			if err != nil {
				return err
			}
			if epoch <= best {
				best = epoch
				coveredUntil = stamp
			}
		}
		doneData["covered_until"] = coveredUntil
	}
	return emit(line("done", doneData))
}

func sharedValueStr(values map[string]bool) any {
	if len(values) != 1 {
		return nil
	}
	for value := range values {
		return value
	}
	return nil
}

func sharedValueInt(values map[int]bool) any {
	if len(values) != 1 {
		return nil
	}
	for value := range values {
		return value
	}
	return nil
}

// RecordToRawPoint service 记录 → 管线 RawPoint（要求 flatten=false 的嵌套 Data）。
func RecordToRawPoint(r *model.Record) (*RawPoint, map[string]any, error) {
	if r.Collector == "" || r.Time == "" || r.Data == nil {
		return nil, nil, newProtocolError("invalid_raw_record")
	}
	point := &RawPoint{
		Collector: r.Collector,
		Time:      r.Time,
		Data:      r.Data,
		Host:      r.Host,
		Cluster:   r.Cluster,
	}
	raw := map[string]any{
		"collector": r.Collector,
		"time":      r.Time,
		"data":      r.Data,
		"host":      r.Host,
		"cluster":   r.Cluster,
	}
	if r.Job != nil {
		raw["job"] = r.Job
	}
	return point, raw, nil
}

func recordByteShares(records []map[string]any) []int {
	count := len(records)
	if count == 0 {
		return nil
	}
	sample, err := jsonByteSize(records[0])
	if err != nil {
		sample = 0
	}
	if count > 1 {
		last, err := jsonByteSize(records[count-1])
		if err != nil {
			last = 0
		}
		sample = (sample + last) / 2
	}
	shares := make([]int, count)
	for i := range shares {
		shares[i] = sample
	}
	return shares
}

// emitFrames 逐帧发出管线返回的多帧 blob（对齐 Python drain()/finish() 的逐帧消费）：
// 出站预算按单帧计量，整块 blob 会被误判为超限帧（detail_frame_budget）。
func emitFrames(chunks []byte, emit func([]byte) error) error {
	for len(chunks) > 0 {
		end := bytes.IndexByte(chunks, '\n')
		if end < 0 {
			return emit(chunks)
		}
		if err := emit(chunks[:end+1]); err != nil {
			return err
		}
		chunks = chunks[end+1:]
	}
	return nil
}
