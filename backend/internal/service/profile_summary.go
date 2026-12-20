package service

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	errCaptureLog = errors.New("invalid or incomplete capture log")
	publicLeaf    = regexp.MustCompile(`^(?:k:[A-Za-z_][A-Za-z0-9_.]{0,95}|u:[0-9a-f]{40}\+0x[0-9a-f]{1,16})$`)
)

// 只解码验收所需字段。节点原始回执、进程信息和任意文本不能进入工具结果。
type summaryReceipt struct {
	captureIdentity
	Clock    string  `json:"clock"`
	Phase    string  `json:"phase"`
	Last     *uint64 `json:"last_seq,string"`
	Coverage string  `json:"coverage_state"`
	Reason   string  `json:"reason"`
	Released bool    `json:"released"`
	Tail     *bool   `json:"tail_complete"`
	Flags    *uint64 `json:"kernel_quality_flags,string"`
	First    uint64  `json:"begin_earliest_ns,string"`
	Armed    uint64  `json:"begin_latest_ns,string"`
	Deadline uint64  `json:"deadline_ns,string"`
	Stop     uint64  `json:"stop_bound_ns,string"`
}

type summaryRecord struct {
	CaptureID    string `json:"capture_id"`
	JobID        string `json:"job_id"`
	Seq          int    `json:"seq,string"`
	Begin        uint64 `json:"observed_begin_ns,string"`
	End          uint64 `json:"observed_end_ns,string"`
	Schema, Kind string
	Target       struct{ Kind, Name string }
	Groups       []struct {
		Hits *uint64 `json:"hits,string"`
	}
	Flags              *uint64 `json:"kernel_quality_flags,string"`
	Start              uint64  `json:"begin_ns,string"`
	Finish             uint64  `json:"end_ns,string"`
	Pairing, Op        string
	Elapsed            *uint64 `json:"elapsed_ns,string"`
	Coverage           string  `json:"coverage_state"`
	Ret                *int64  `json:"ret,string"`
	Bytes              *uint64 `json:"transferred_bytes,string"`
	Mode, Unit, Folded string
	Weight             uint64 `json:"total_weight"`
	Diagnostics        map[string]uint64
}

type captureMetrics struct {
	records, beats                                int
	first, last, minSpan, maxSpan, total, clipped uint64
	ops, leaves                                   map[string]uint64
	degraded                                      bool
}

// SummarizeCapture 只接受从游标 0 开始的完整 follow 流。收到 end 之前不发布任何计量值。
// 由调用方关闭响应体并控制请求时限。
func SummarizeCapture(r io.Reader, id, preset, jobID, execution string) (map[string]any, error) {
	switch preset {
	case "point-getrusage", "span-wall", "file-io", "on-cpu", "off-cpu":
	default:
		return nil, errCaptureLog
	}
	if id == "" || execution == "" || jobID == "" {
		return nil, errCaptureLog
	}
	want := captureIdentity{id, jobID, execution, preset}
	// 节点最多 64 条记录，每条 64 KiB；为 Trigger 的 ASCII 转义留出余量。
	reader := bufio.NewReaderSize(r, 512<<10)
	metrics := captureMetrics{ops: map[string]uint64{}, leaves: map[string]uint64{}}
	var meta summaryReceipt
	for i := 0; i < 128; i++ {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return nil, errCaptureLog
		}
		var f struct {
			Type    string
			Version int
			ID      string `json:"capture_id"`
			After   string `json:"after_seq"`
			Capture summaryReceipt
			Record  *summaryRecord
		}
		if json.Unmarshal(line, &f) != nil || f.ID != id || (i == 0) != (f.Type == "meta") ||
			(f.Type == "record") != (f.Record != nil) {
			return nil, errCaptureLog
		}
		if f.Type == "meta" || f.Type == "end" {
			c := f.Capture
			if c.captureIdentity != want || c.Clock != "CLOCK_MONOTONIC" || c.Last == nil || *c.Last > 64 {
				return nil, errCaptureLog
			}
		}
		switch f.Type {
		case "meta":
			meta = f.Capture
			if f.Version != 1 || f.After != "0" || !slices.Contains([]string{"pending", "running", "stopping", "ended"}, meta.Phase) {
				return nil, errCaptureLog
			}
		case "heartbeat":
			metrics.beats++
		case "record":
			row := f.Record
			if row.CaptureID != id || row.JobID != jobID || metrics.records >= 64 || row.Seq != metrics.records+1 ||
				row.Begin == 0 || row.Begin > row.End || !metrics.observe(preset, row) {
				return nil, errCaptureLog
			}
			if metrics.records == 0 || row.Begin < metrics.first {
				metrics.first = row.Begin
			}
			metrics.last = max(metrics.last, row.End)
			metrics.records++
		case "end":
			if _, err := reader.ReadByte(); err != io.EOF {
				return nil, errCaptureLog
			}
			return metrics.result(meta, f.Capture)
		default:
			return nil, errCaptureLog
		}
	}
	return nil, errCaptureLog
}

func (m *captureMetrics) add(n uint64) bool {
	if n > math.MaxUint64-m.total {
		return false
	}
	m.total += n
	return true
}

func (m *captureMetrics) observe(preset string, r *summaryRecord) bool {
	if preset == "point-getrusage" {
		if r.Schema != "point_count/v1" || r.Kind != "summary" || r.Target.Kind != "syscall" ||
			r.Target.Name != "getrusage" || len(r.Groups) == 0 || r.Flags == nil {
			return false
		}
		m.degraded = m.degraded || *r.Flags != 0
		for _, g := range r.Groups {
			if g.Hits == nil || !m.add(*g.Hits) {
				return false
			}
		}
		return true
	}
	if r.Kind != "sample" {
		return false
	}
	if preset == "on-cpu" || preset == "off-cpu" {
		return m.flame(preset, r)
	}
	if r.Start != r.Begin || r.Finish != r.End {
		return false
	}
	if preset == "span-wall" {
		if r.Schema != "span_wall/v1" || r.Pairing != "strict" || r.Elapsed == nil || *r.Elapsed != r.End-r.Begin {
			return false
		}
		if m.records == 0 || *r.Elapsed < m.minSpan {
			m.minSpan = *r.Elapsed
		}
		m.maxSpan = max(m.maxSpan, *r.Elapsed)
		return m.add(*r.Elapsed)
	}
	if r.Schema != "file_io_sample/v1" || !slices.Contains([]string{"read", "write", "pread64", "pwrite64"}, r.Op) ||
		r.Ret == nil || r.Bytes == nil || uint64(max(*r.Ret, 0)) != *r.Bytes ||
		(r.Coverage != "observed" && r.Coverage != "partial") {
		return false
	}
	m.ops[r.Op]++
	m.degraded = m.degraded || r.Coverage == "partial"
	return m.add(*r.Bytes)
}

func (m *captureMetrics) flame(preset string, r *summaryRecord) bool {
	if r.Schema != "job_cpu_flamegraph/v1" || r.Weight == 0 || !m.add(r.Weight) ||
		(preset == "on-cpu" && (r.Mode != "oncpu" || r.Unit != "samples")) ||
		(preset == "off-cpu" && (r.Mode != "offcpu" || r.Unit != "nanoseconds")) {
		return false
	}
	var total, clipped uint64
	// 与节点 Snapshot 一致：每个窗口最多 64 行保留栈，另允许一行截断权重。
	retained := 0
	for line := range strings.SplitSeq(strings.TrimSuffix(r.Folded, "\n"), "\n") {
		at := strings.LastIndexByte(line, ' ')
		if at <= 0 {
			return false
		}
		weight, err := strconv.ParseUint(line[at+1:], 10, 64)
		if err != nil || weight == 0 || weight > r.Weight-total {
			return false
		}
		total += weight
		stack := line[:at]
		if stack == "[other-stacks]" {
			if clipped != 0 {
				return false
			}
			clipped = weight
			continue
		}
		retained++
		if retained > 64 || strings.TrimSpace(stack) == "" {
			return false
		}
		// 等待栈末端是调度器自身，跳过这些帧才能看见实际等待调用点。
		if preset == "off-cpu" {
			for {
				sep := strings.LastIndexByte(stack, ';')
				if sep <= 0 {
					break
				}
				switch stack[sep+1:] {
				case "k:__traceiter_sched_switch", "k:__schedule", "k:schedule", "k:schedule_timeout", "k:schedule_hrtimeout_range_clock":
					stack = stack[:sep]
					continue
				}
				break
			}
		}
		// 第一个分量是可控进程名，即使长得像符号也不输出。每份权重只计到一个叶帧。
		if sep := strings.LastIndexByte(stack, ';'); sep > 0 && publicLeaf.MatchString(stack[sep+1:]) {
			leaf := stack[sep+1:]
			m.leaves[strings.Clone(leaf)] += weight
		}
	}
	for _, v := range r.Diagnostics {
		m.degraded = m.degraded || v != 0
	}
	m.clipped += clipped
	expected, ok := r.Diagnostics["clipped_weight"]
	return total == r.Weight && ok && clipped == expected
}

func (m *captureMetrics) hotspots() []map[string]any {
	names := make([]string, 0, len(m.leaves))
	for name := range m.leaves {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case m.leaves[a] > m.leaves[b]:
			return -1
		case m.leaves[a] < m.leaves[b]:
			return 1
		default:
			return strings.Compare(a, b)
		}
	})
	result := make([]map[string]any, 0, 5)
	for _, name := range names[:min(len(names), 5)] {
		result = append(result, map[string]any{"frame": name, "weight": m.leaves[name]})
	}
	return result
}

func (m *captureMetrics) result(meta, end summaryReceipt) (map[string]any, error) {
	if end.Phase != "ended" || !end.Released || end.Tail == nil || end.Flags == nil ||
		*end.Last != uint64(m.records) || *meta.Last > *end.Last ||
		!slices.Contains([]string{"deadline", "stopped", "result_limit", "target_ended_or_changed",
			"counter_read_failed", "attach_failed", "stopped_before_arm"}, end.Reason) ||
		!slices.Contains([]string{"observed", "partial", "unobserved"}, end.Coverage) {
		return nil, errCaptureLog
	}
	if (meta.First != 0 && meta.First != end.First) || (meta.Armed != 0 && meta.Armed != end.Armed) ||
		(meta.Deadline != 0 && meta.Deadline != end.Deadline) || (meta.Stop != 0 && meta.Stop != end.Stop) {
		return nil, errCaptureLog
	}
	if end.Coverage == "unobserved" {
		if m.records != 0 || end.Armed != 0 || end.Reason == "deadline" {
			return nil, errCaptureLog
		}
	} else if end.First == 0 || end.First > end.Armed || end.Armed >= end.Deadline ||
		end.Stop < end.Armed || end.Stop > end.Deadline || (end.Reason == "deadline" && end.Stop != end.Deadline) ||
		(m.records > 0 && (m.first < end.First || m.last > end.Stop)) {
		return nil, errCaptureLog
	}

	flags := *end.Flags
	issues := []string{}
	for i, label := range []string{"producer_loss", "open_interval", "invalid_observation"} {
		if flags&(1<<(16+i)) != 0 {
			issues = append(issues, label)
		}
	}
	if flags & ^uint64(7<<16) != 0 {
		issues = append(issues, "other_kernel_flags")
	}
	if end.Coverage == "partial" {
		issues = append(issues, "partial_coverage")
	}
	if !*end.Tail {
		issues = append(issues, "incomplete_tail")
	}
	if end.Reason != "deadline" {
		issues = append(issues, end.Reason)
	}
	if m.degraded {
		issues = append(issues, "record_quality")
	}
	out := map[string]any{"protocol_version": 1, "preset": end.Preset, "records": m.records, "heartbeats": m.beats,
		"released": true, "coverage_state": end.Coverage, "reason": end.Reason, "tail_complete": *end.Tail,
		"kernel_quality_flags": flags}
	// Keep the public result relative to the capture's monotonic clock.  The
	// absolute node timestamps stay inside the relay receipt, while the Agent
	// still gets enough evidence to distinguish a short/partial window from a
	// measured zero and to align follow-up decisions with the same operation.
	evidence := map[string]any{
		"clock_domain": "CLOCK_MONOTONIC",
		"coverage_state": end.Coverage,
		"termination": end.Reason,
		"tail_complete": *end.Tail,
	}
	if end.First != 0 && end.Armed >= end.First {
		evidence["armed_duration_ns"] = end.Armed - end.First
	}
	if end.Deadline >= end.First && end.First != 0 {
		evidence["requested_duration_ns"] = end.Deadline - end.First
	}
	if end.Stop >= end.Armed && end.Armed != 0 {
		evidence["stop_duration_ns"] = end.Stop - end.Armed
	}
	if m.records > 0 && m.last >= m.first {
		evidence["observed_duration_ns"] = m.last - m.first
		evidence["observed_records"] = m.records
	}
	out["evidence"] = evidence
	var zero string
	switch end.Preset {
	case "point-getrusage":
		out["hits"] = m.total
		zero = "no_hits"
	case "span-wall":
		out["completed_spans"] = m.records
		out["elapsed_ns_min"], out["elapsed_ns_max"], out["elapsed_ns_sum"] = m.minSpan, m.maxSpan, m.total
		zero = "no_elapsed_time"
	case "file-io":
		out["sampled_operations"], out["sampled_bytes"] = m.ops, m.total
		zero = "no_transferred_bytes"
	case "on-cpu", "off-cpu":
		out["unit"] = "samples"
		if end.Preset == "off-cpu" {
			out["unit"] = "nanoseconds"
		}
		out["total_weight"], out["hotspots"], out["clipped_weight"] = m.total, m.hotspots(), m.clipped
		zero = "no_retained_stacks"
		if m.total > 0 && len(m.leaves) == 0 {
			issues = append(issues, "no_public_hotspots")
		}
	}
	switch {
	case end.Coverage == "unobserved":
		out["status"] = "unobserved"
		issues = append(issues, "unobserved")
	case m.records == 0 || m.total == m.clipped:
		out["status"] = "zero"
		if m.records == 0 {
			zero = "no_records"
		}
		issues = append(issues, zero)
	case len(issues) > 0:
		out["status"] = "partial"
	default:
		out["status"] = "complete"
	}
	out["quality_issues"] = issues
	return out, nil
}
