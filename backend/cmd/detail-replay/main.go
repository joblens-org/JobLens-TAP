// detail-replay 真实数据回放器（Phase 2 Task 12 真机对拍用）：
// 读取 TAP /data/raw/stream 的捕获帧 + 用例规格，驱动 internal/detail 的
// DetailStream 产出帧序列并输出耗时。
//
// 与 legacy/backend/tools/replay_detail_stream.py 配合：两侧消费同一份
// TAP 捕获帧与同一份 spec，产出的帧序列按 difftest 归一化规则逐帧比对，
// 从而在真实数据上验证 Go 管线与 Python 基线一致（无需 ES 直连凭据）。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"iter"
	"os"
	"time"

	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/model"
)

// Spec 对拍用例规格（Python/Go 两侧共用）。
type Spec struct {
	Job         string            `json:"job"`
	Cluster     string            `json:"cluster"`
	From        string            `json:"from"`
	To          string            `json:"to"`
	Since       string            `json:"since"`
	MaxPoints   *int              `json:"max_points"`
	Charts      []Chart           `json:"charts"`
	RecordFiles map[string]string `json:"record_files"`
}

// Chart 图级规格（与 v2 ChartRequest 对齐）。
type Chart struct {
	ChartID       string            `json:"chart_id"`
	Outputs       map[string]string `json:"outputs"`
	OutputOrder   []string          `json:"output_order"`
	From          string            `json:"from"`
	To            string            `json:"to"`
	Mode          string            `json:"mode"`
	BucketWidthMS *int              `json:"bucket_width_ms"`
	TargetPoints  *int              `json:"target_points"`
}

type scriptedStream struct {
	events []detail.BranchEvent
}

func (s *scriptedStream) Messages(_ context.Context, _ []detail.BranchPlan) iter.Seq2[detail.BranchEvent, error] {
	return func(yield func(detail.BranchEvent, error) bool) {
		for i := range s.events {
			if !yield(s.events[i], nil) {
				return
			}
		}
	}
}

func main() {
	specPath := flag.String("spec", "", "用例规格 JSON 路径（必填）")
	outPath := flag.String("out", "", "输出帧 NDJSON 路径（必填）")
	flag.Parse()
	if *specPath == "" || *outPath == "" {
		fmt.Fprintln(os.Stderr, "usage: detail-replay -spec <spec.json> -out <frames.ndjson>")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*specPath)
	if err != nil {
		fatal("read spec: %v", err)
	}
	var spec Spec
	if err := json.Unmarshal(raw, &spec); err != nil {
		fatal("parse spec: %v", err)
	}

	charts := make([]detail.ChartRequest, 0, len(spec.Charts))
	for _, c := range spec.Charts {
		charts = append(charts, detail.ChartRequest{
			ChartID:       c.ChartID,
			Outputs:       c.Outputs,
			OutputOrder:   c.OutputOrder,
			From:          c.From,
			To:            c.To,
			Mode:          c.Mode,
			BucketWidthMS: c.BucketWidthMS,
			TargetPoints:  c.TargetPoints,
		})
	}

	branches, err := detail.PlanBranches(charts, spec.Since, "raw", 60)
	if err != nil {
		fatal("plan branches: %v", err)
	}

	events, err := buildEvents(spec, branches)
	if err != nil {
		fatal("%v", err)
	}

	in := detail.DetailStreamInput{
		Charts:          charts,
		Since:           spec.Since,
		Cluster:         spec.Cluster,
		From:            spec.From,
		To:              spec.To,
		MaxPoints:       spec.MaxPoints,
		ScalarSource:    "raw",
		LookbackSeconds: 60,
		Pipeline:        detail.DefaultPipelineConfig(),
	}

	out, err := os.Create(*outPath)
	if err != nil {
		fatal("create out: %v", err)
	}
	defer out.Close()

	frames := 0
	started := time.Now()
	err = detail.DetailStream(context.Background(), &scriptedStream{events: events}, in, func(chunk []byte) error {
		frames++
		if _, err := out.Write(chunk); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		fatal("detail stream: %v", err)
	}
	elapsed := time.Since(started)
	fmt.Printf("go-frames=%d elapsed_ms=%d branches=%d events=%d\n", frames, elapsed.Milliseconds(), len(branches), len(events))
}

// buildEvents 按分支装载 TAP 捕获帧：每分支重放其采集器的 records 批 + 聚合 Done。
func buildEvents(spec Spec, branches []detail.BranchPlan) ([]detail.BranchEvent, error) {
	// collector -> 捕获帧序列（保留 TAP 的分批与 done 完整性）
	type captured struct {
		batches  [][]map[string]any
		returned int
		complete bool
	}
	capturedByCollector := map[string]*captured{}
	for collector, path := range spec.RecordFiles {
		batches, returned, complete, err := readTapStream(path)
		if err != nil {
			return nil, fmt.Errorf("read tap stream %s: %w", path, err)
		}
		capturedByCollector[collector] = &captured{batches: batches, returned: returned, complete: complete}
	}

	var events []detail.BranchEvent
	total := 0
	overallComplete := true
	for i := range branches {
		plan := branches[i]
		src := capturedByCollector[plan.Collector]
		if src == nil {
			// 无捕获数据的分支：0 条记录、complete
			continue
		}
		pointer := plan
		for _, batch := range src.batches {
			records := make([]model.Record, 0, len(batch))
			for _, record := range batch {
				records = append(records, toRecord(record))
			}
			events = append(events, detail.BranchEvent{Plan: &pointer, Records: records})
		}
		total += src.returned
		if !src.complete {
			overallComplete = false
		}
	}
	stopReason := "exhausted"
	if !overallComplete {
		stopReason = "upstream_partial"
	}
	events = append(events, detail.BranchEvent{Done: &detail.StreamDone{
		Returned:   total,
		Complete:   overallComplete,
		Truncated:  !overallComplete,
		StopReason: stopReason,
	}})
	return events, nil
}

// readTapStream 解析 TAP NDJSON 流捕获：records 帧按原分批返回，done 帧取完整性。
func readTapStream(path string) ([][]map[string]any, int, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, false, err
	}
	var batches [][]map[string]any
	returned := 0
	complete := true
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var frame struct {
			Type string `json:"type"`
			Data struct {
				Records  []map[string]any `json:"records"`
				Returned int              `json:"returned"`
				Complete bool             `json:"complete"`
			} `json:"data"`
		}
		if err := dec.Decode(&frame); err != nil {
			if err != io.EOF {
				return nil, 0, false, err
			}
			break
		}
		switch frame.Type {
		case "records":
			batches = append(batches, frame.Data.Records)
			returned += len(frame.Data.Records)
		case "done":
			complete = frame.Data.Complete
		}
	}
	return batches, returned, complete, nil
}

func toRecord(record map[string]any) model.Record {
	out := model.Record{}
	out.Collector, _ = record["collector"].(string)
	out.Time, _ = record["time"].(string)
	out.Host, _ = record["host"].(string)
	out.Cluster, _ = record["cluster"].(string)
	if data, ok := record["data"].(map[string]any); ok {
		out.Data = data
	}
	if job, ok := record["job"]; ok {
		out.Job = job
	}
	return out
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
