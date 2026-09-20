package detail

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/joblens/tap/internal/model"
)

// updateGolden 行为变更（如 IOPS 差分修复）后重建 frames 夹具：
// go test ./internal/detail -run TestGoldenReplay -update
var updateGolden = flag.Bool("update", false, "用当前实现重建 golden frames")

type goldenCase struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Query       struct {
		Params     [][]string `json:"params"`
		MaxRecords int        `json:"max_records"`
		Since      *string    `json:"since"`
	} `json:"query"`
	Charts           []goldenChart     `json:"charts"`
	SelectionOutputs map[string]string `json:"selection_outputs"`
	Branches         []goldenBranch    `json:"branches"`
	ExpectedDone     map[string]any    `json:"expected_done"`
}

type goldenChart struct {
	ChartID       string          `json:"chart_id"`
	Outputs       json.RawMessage `json:"outputs"`
	Metrics       []string        `json:"metrics"`
	From          string          `json:"from"`
	To            string          `json:"to"`
	BucketWidthMS *int            `json:"bucket_width_ms"`
	TargetPoints  *int            `json:"target_points"`
	Mode          string          `json:"mode"`
}

type goldenBranch struct {
	Collector     string   `json:"collector"`
	Fields        []string `json:"fields"`
	From          string   `json:"from"`
	To            string   `json:"to"`
	ChartIDs      []string `json:"chart_ids"`
	Source        string   `json:"source"`
	RecordOffset  int      `json:"record_offset"`
	RecordCount   int      `json:"record_count"`
	RecordBatches []int    `json:"record_batches"`
	DoneComplete  *bool    `json:"done_complete"`
	ErrorInjected bool     `json:"error_injected"`
}

func goldenDir() string { return filepath.Join("..", "..", "tests", "fixtures", "detail_v2_golden") }

func TestGoldenReplay(t *testing.T) {
	entries, err := os.ReadDir(goldenDir())
	if err != nil {
		t.Fatalf("golden dir: %v", err)
	}
	executed := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".case.json") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".case.json")
		t.Run(name, func(t *testing.T) {
			spec := loadGoldenCase(t, filepath.Join(goldenDir(), entry.Name()))
			records := readGoldenRecords(t, filepath.Join(goldenDir(), name+".input.ndjson"))
			expected := readGoldenFrames(t, filepath.Join(goldenDir(), name+".frames.ndjson"))
			up := buildGoldenStream(t, spec, records)
			var frames []byte
			if err := DetailStream(context.Background(), up, goldenInput(spec), func(chunk []byte) error {
				frames = append(frames, chunk...)
				return nil
			}); err != nil {
				t.Fatalf("DetailStream: %v", err)
			}
			got := parseFrames(t, frames)
			if *updateGolden {
				if err := os.WriteFile(filepath.Join(goldenDir(), name+".frames.ndjson"), frames, 0o644); err != nil {
					t.Fatalf("update golden: %v", err)
				}
				return
			}
			if len(got) != len(expected) {
				t.Fatalf("frame count: got %d want %d", len(got), len(expected))
			}
			mismatches := 0
			for i := range got {
				if !reflect.DeepEqual(got[i], expected[i]) {
					mismatches++
					if mismatches <= 2 {
						t.Errorf("frame %d mismatch:\n got:  %s\n want: %s", i, mustJSON(got[i]), mustJSON(expected[i]))
					}
				}
			}
			if mismatches > 0 {
				t.Fatalf("%d/%d frames mismatch", mismatches, len(got))
			}
		})
		executed++
	}
	if executed == 0 {
		t.Fatal("no golden cases executed")
	}
}

func loadGoldenCase(t *testing.T, path string) *goldenCase {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read case: %v", err)
	}
	var spec goldenCase
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatalf("parse case: %v", err)
	}
	return &spec
}

func readGoldenRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open records: %v", err)
	}
	defer file.Close()
	var out []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("parse record: %v", err)
		}
		out = append(out, record)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan records: %v", err)
	}
	return out
}

func readGoldenFrames(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open frames: %v", err)
	}
	defer file.Close()
	var out []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("parse frame: %v", err)
		}
		out = append(out, frame)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan frames: %v", err)
	}
	return out
}

func buildGoldenStream(t *testing.T, spec *goldenCase, records []map[string]any) RecordStream {
	t.Helper()
	var events []BranchEvent
	total := 0
	complete := true
	for _, branch := range spec.Branches {
		plan := BranchPlan{
			BranchID:  branch.Collector + "@" + branch.From + "/" + branch.To,
			Collector: branch.Collector,
			Fields:    branch.Fields,
			FromTime:  branch.From,
			ToTime:    branch.To,
			ChartIDs:  branch.ChartIDs,
			Source:    branch.Source,
		}
		batches := branch.RecordBatches
		if len(batches) == 0 {
			batches = []int{branch.RecordCount}
		}
		if branch.ErrorInjected && len(batches) > 1 {
			// 生成器语义（error=(0,1)）：Error 注入后截断剩余批
			batches = batches[:1]
		}
		cursor := branch.RecordOffset
		for _, size := range batches {
			if size == 0 {
				continue
			}
			if cursor+size > len(records) {
				t.Fatalf("record batches exceed input: cursor=%d size=%d total=%d", cursor, size, len(records))
			}
			batch := make([]model.Record, 0, size)
			for _, record := range records[cursor : cursor+size] {
				batch = append(batch, goldenRecord(record))
			}
			pointer := plan
			events = append(events, BranchEvent{Plan: &pointer, Records: batch})
			cursor += size
		}
		total += branch.RecordCount // done.returned 用分支记录总数（桩语义）
		if branch.DoneComplete != nil && !*branch.DoneComplete {
			complete = false
		}
	}
	stopReason := "exhausted"
	if !complete {
		stopReason = "upstream_partial"
	}
	events = append(events, BranchEvent{Done: &StreamDone{
		Returned:   total,
		Complete:   complete,
		Truncated:  !complete,
		StopReason: stopReason,
	}})
	return &scriptedStream{events: events}
}

func goldenRecord(record map[string]any) model.Record {
	out := model.Record{}
	out.Collector, _ = record["collector"].(string)
	out.Time, _ = record["time"].(string)
	out.Host, _ = record["host"].(string)
	out.Cluster, _ = record["cluster"].(string)
	out.Data, _ = record["data"].(map[string]any)
	return out
}

func goldenInput(spec *goldenCase) DetailStreamInput {
	params := map[string]string{}
	for _, kv := range spec.Query.Params {
		if len(kv) == 2 {
			params[kv[0]] = kv[1]
		}
	}
	charts := make([]ChartRequest, 0, len(spec.Charts))
	for _, chart := range spec.Charts {
		outputs, outputOrder := parseOrderedStringMap(chart.Outputs)
		charts = append(charts, ChartRequest{
			ChartID:       chart.ChartID,
			Outputs:       outputs,
			OutputOrder:   outputOrder,
			Metrics:       chart.Metrics,
			From:          chart.From,
			To:            chart.To,
			BucketWidthMS: chart.BucketWidthMS,
			TargetPoints:  chart.TargetPoints,
			Mode:          chart.Mode,
		})
	}
	since := ""
	if spec.Query.Since != nil {
		since = *spec.Query.Since
	}
	return DetailStreamInput{
		Charts:          charts,
		Outputs:         spec.SelectionOutputs,
		Since:           since,
		Cluster:         params["cluster"],
		From:            params["from"],
		To:              params["to"],
		ScalarSource:    "raw",
		LookbackSeconds: 60,
		Pipeline:        DefaultPipelineConfig(),
	}
}

// parseOrderedStringMap 保序解析 JSON 对象为 string map（对齐 Python dict 插入序）。
func parseOrderedStringMap(raw json.RawMessage) (map[string]string, []string) {
	out := map[string]string{}
	var order []string
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil {
		return out, order
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return out, order
	}
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return out, order
		}
		key, _ := keyToken.(string)
		var value string
		if err := dec.Decode(&value); err != nil {
			return out, order
		}
		out[key] = value
		order = append(order, key)
	}
	return out, order
}

func mustJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "<marshal error>"
	}
	if len(data) > 2500 {
		return string(data[:2500]) + "...(truncated)"
	}
	return string(data)
}
