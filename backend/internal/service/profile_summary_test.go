package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const (
	summaryID    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	summaryExec  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	summaryJob   = "789456"
	summaryPoint = `"schema":"point_count/v1","kind":"summary","target":{"kind":"syscall","name":"getrusage"},"groups":[{"hits":"12"},{"hits":"5"}],"kernel_quality_flags":"0"`
)

func summaryStream(preset, payload string) string {
	ident := fmt.Sprintf(`"id":%q,"JobID":%q,"execution_id":%q,"preset":%q,"clock":"CLOCK_MONOTONIC"`, summaryID, summaryJob, summaryExec, preset)
	frame := func(kind, fields string) string {
		return fmt.Sprintf(`{"type":%q,"capture_id":%q,%s}`+"\n", kind, summaryID, fields)
	}
	out := frame("meta", `"version":1,"after_seq":"0","capture":{`+ident+`,"phase":"pending","last_seq":"0"}`)
	out += frame("heartbeat", `"ignored":"PRIVATE"`)
	last := "0"
	if payload != "" {
		last = "1"
		out += frame("record", fmt.Sprintf(`"record":{"capture_id":%q,"job_id":%q,"seq":"1","observed_begin_ns":"120","observed_end_ns":"180","private":"PRIVATE",%s}`, summaryID, summaryJob, payload))
	}
	return out + frame("end", `"capture":{`+ident+`,"phase":"ended","last_seq":"`+last+`","coverage_state":"observed","reason":"deadline","tail_complete":true,"released":true,"kernel_quality_flags":"0","begin_earliest_ns":"100","begin_latest_ns":"101","deadline_ns":"3000000100","stop_bound_ns":"3000000100"}`)
}

func checkedSummary(t *testing.T, preset, input string) map[string]any {
	t.Helper()
	result, err := SummarizeCapture(strings.NewReader(input), summaryID, preset, summaryJob, summaryExec)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > 2048 {
		t.Fatalf("摘要不可序列化或过长：%v，长度 %d", err, len(data))
	}
	for _, private := range []string{summaryJob, summaryID, summaryExec, "PRIVATE", "/tmp/", ";"} {
		if strings.Contains(string(data), private) {
			t.Fatal("摘要泄漏内部字段")
		}
	}
	return result
}

func TestSummarizeCaptureOutcomes(t *testing.T) {
	input := summaryStream("point-getrusage", summaryPoint)
	got := checkedSummary(t, "point-getrusage", input)
	if got["status"] != "complete" || got["hits"] != uint64(17) || got["heartbeats"] != 1 {
		t.Fatal(got)
	}
	if got["protocol_version"] != 1 {
		t.Fatalf("protocol version: %#v", got["protocol_version"])
	}
	evidence, ok := got["evidence"].(map[string]any)
	if !ok || evidence["clock_domain"] != "CLOCK_MONOTONIC" || evidence["termination"] != "deadline" || evidence["coverage_state"] != "observed" {
		t.Fatalf("evidence: %#v", got["evidence"])
	}
	for _, tc := range []struct{ input, status, reason string }{
		{strings.Replace(input, "deadline\"", "stopped\"", 1), "partial", "stopped"},
		{strings.ReplaceAll(input, "\"hits\":\"12\"", "\"hits\":\"0\""), "complete", "deadline"},
		{strings.NewReplacer("\"hits\":\"12\"", "\"hits\":\"0\"", "\"hits\":\"5\"", "\"hits\":\"0\"").Replace(input), "zero", "deadline"},
		{strings.Replace(summaryStream("point-getrusage", ""), "deadline\"", "stopped\"", 1), "zero", "stopped"},
		{strings.NewReplacer("observed\"", "unobserved\"", "deadline\"", "stopped_before_arm\"", "\"100\"", "null", "\"101\"", "null", "\"3000000100\"", "null", "\"tail_complete\":true", "\"tail_complete\":false").Replace(summaryStream("point-getrusage", "")), "unobserved", "stopped_before_arm"},
	} {
		got := checkedSummary(t, "point-getrusage", tc.input)
		if got["status"] != tc.status || got["reason"] != tc.reason || got["released"] != true {
			t.Fatal(got)
		}
	}
}

func TestSummarizeCaptureRejectsBrokenStream(t *testing.T) {
	input := summaryStream("point-getrusage", summaryPoint)
	for _, tc := range [][2]string{
		{"\"version\":1", "\"version\":2"}, {"\"after_seq\":\"0\"", "\"after_seq\":\"1\""},
		{summaryID, "bad"}, {"\"seq\":\"1\"", "\"seq\":\"2\""}, {"\"last_seq\":\"1\"", "\"last_seq\":\"0\""},
		{"\"job_id\":\"" + summaryJob + "\"", "\"job_id\":\"123\""}, {"point_count/v1", "point_count/v2"},
		{"\"120\"", "\"90\""}, {"\"180\"", "\"4000000000\""}, {"\"released\":true", "\"released\":false"},
		{"\"end\"", "\"error\""}, {"\"deadline\"", "\"PRIVATE\""}, {"\"observed\"", "\"unobserved\""},
		{"\"hits\":\"12\"", "\"hits\":\"18446744073709551615\""},
	} {
		corrupted := strings.Replace(input, tc[0], tc[1], 1)
		if corrupted == input {
			t.Fatal("无效的变异", tc)
		}
		if got, err := SummarizeCapture(strings.NewReader(corrupted), summaryID, "point-getrusage", summaryJob, summaryExec); err == nil || got != nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("误接受 %v: %v", tc, got)
		}
	}
	for _, bad := range []string{input[:len(input)-1], input + "{}\n", strings.Repeat("a", 513<<10) + "\n", input[:strings.LastIndex(input, "{\"type\":\"end\"")]} {
		if _, err := SummarizeCapture(strings.NewReader(bad), summaryID, "point-getrusage", summaryJob, summaryExec); err == nil {
			t.Error("接受缺失终帧、截断或超限流")
		}
	}
}

func TestSummarizeCaptureMeasurements(t *testing.T) {
	span := `"schema":"span_wall/v1","kind":"sample","begin_ns":"120","end_ns":"180","pairing":"strict","elapsed_ns":"60"`
	file := `"schema":"file_io_sample/v1","kind":"sample","begin_ns":"120","end_ns":"180","op":"pread64","ret":"512","transferred_bytes":"512","coverage_state":"observed"`
	if got := checkedSummary(t, "span-wall", summaryStream("span-wall", span)); got["elapsed_ns_sum"] != uint64(60) {
		t.Fatal(got)
	}
	if got := checkedSummary(t, "file-io", summaryStream("file-io", file)); got["sampled_bytes"] != uint64(512) {
		t.Fatal(got)
	}
	for preset, bad := range map[string]string{"span-wall": strings.Replace(span, "\"60\"", "\"50\"", 1), "file-io": strings.Replace(file, "\"512\"", "\"0\"", 1)} {
		if _, err := SummarizeCapture(strings.NewReader(summaryStream(preset, bad)), summaryID, preset, summaryJob, summaryExec); err == nil {
			t.Error("接受无效测量", preset)
		}
	}
}

func TestSummarizeCaptureHotspots(t *testing.T) {
	folded := "PRIVATE;k:hot 10\nk:PRIVATE;k:hot 2\nPRIVATE;u:0123456789abcdef0123456789abcdef01234567+0x1a 8\nPRIVATE;k:x 4\nPRIVATE;k:y 3\nPRIVATE;k:z 2\nPRIVATE;k:w 1\nPRIVATE;/tmp/PRIVATE 1\nk:PRIVATE 1\n"
	payload := fmt.Sprintf(`"schema":"job_cpu_flamegraph/v1","kind":"sample","mode":"offcpu","unit":"nanoseconds","total_weight":32,"diagnostics":{"clipped_weight":0,"ring_full":1},"folded":%q`, folded)
	got := checkedSummary(t, "off-cpu", summaryStream("off-cpu", payload))
	hot := got["hotspots"].([]map[string]any)
	if got["status"] != "partial" || got["unit"] != "nanoseconds" || got["total_weight"] != uint64(32) || len(hot) != 5 || hot[0]["frame"] != "k:hot" || hot[0]["weight"] != uint64(12) || hot[1]["weight"] != uint64(8) {
		t.Fatal(got)
	}
	for _, bad := range []string{strings.Replace(payload, "weight\":32", "weight\":30", 1), strings.Replace(payload, "nanoseconds", "samples", 1)} {
		if _, err := SummarizeCapture(strings.NewReader(summaryStream("off-cpu", bad)), summaryID, "off-cpu", summaryJob, summaryExec); err == nil {
			t.Error("错误栈权重或单位未拒绝")
		}
	}
}

func TestOffCPUWaitSite(t *testing.T) {
	folded := "PRIVATE;k:do_nanosleep;k:schedule;k:__schedule;k:__traceiter_sched_switch 12\n"
	payload := fmt.Sprintf(`"schema":"job_cpu_flamegraph/v1","kind":"sample","mode":"offcpu","unit":"nanoseconds","total_weight":12,"diagnostics":{"clipped_weight":0},"folded":%q`, folded)
	got := checkedSummary(t, "off-cpu", summaryStream("off-cpu", payload))
	if got["hotspots"].([]map[string]any)[0]["frame"] != "k:do_nanosleep" {
		t.Fatal("scheduler bookkeeping hid the blocking caller")
	}
}

func TestSummarizeCaptureStackBudget(t *testing.T) {
	stack := strings.Builder{}
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&stack, "PRIVATE;k:leaf%d 1\n", i)
	}
	payload := fmt.Sprintf(`"schema":"job_cpu_flamegraph/v1","kind":"sample","mode":"oncpu","unit":"samples","total_weight":65,"diagnostics":{"clipped_weight":0},"folded":%q`, stack.String())
	if _, err := SummarizeCapture(strings.NewReader(summaryStream("on-cpu", payload)), summaryID, "on-cpu", summaryJob, summaryExec); err == nil {
		t.Fatal("接受超过节点单窗口上限的栈")
	}
}
