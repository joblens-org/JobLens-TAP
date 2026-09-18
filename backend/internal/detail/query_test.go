package detail

import "testing"

func TestRawParametersProjection(t *testing.T) {
	params, err := RawParameters(
		map[string]string{"job_io_latency": "fileio"},
		"2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", "", 60, 10000,
	)
	if err != nil {
		t.Fatalf("RawParameters: %v", err)
	}
	if params.Fields != "data.job_latency.read_hist,data.job_latency.write_hist" {
		t.Fatalf("fields=%q", params.Fields)
	}
	if params.Collector != "new_io_usage" {
		t.Fatalf("collector=%q", params.Collector)
	}
	if params.MaxRecords != 10000 {
		t.Fatalf("max_records=%d", params.MaxRecords)
	}
	if params.From != "2026-01-01T00:00:00+00:00" || params.To != "2026-01-01T01:00:00+00:00" {
		t.Fatalf("window=%s..%s", params.From, params.To)
	}
}

func TestRawParametersUnknownOutputRejects(t *testing.T) {
	_, err := RawParameters(
		map[string]string{"invented": "resources"},
		"2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", "", 60, 10000,
	)
	if err == nil || err.Error() != "unsupported_or_empty_selection" {
		t.Fatalf("err=%v, want unsupported_or_empty_selection", err)
	}
}

func TestRawParametersLookbackAndCollectorOrder(t *testing.T) {
	params, err := RawParameters(
		map[string]string{"job_net": "network", "job_cpu": "resources"},
		"2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", "2026-01-01T00:02:00Z", 60, 10000,
	)
	if err != nil {
		t.Fatalf("RawParameters: %v", err)
	}
	if params.From != "2026-01-01T00:01:00+00:00" {
		t.Fatalf("from=%q, want lookback-adjusted 00:01:00", params.From)
	}
	if params.Collector != "cpumem,net" {
		t.Fatalf("collector=%q, want PluginOrder order", params.Collector)
	}
}
