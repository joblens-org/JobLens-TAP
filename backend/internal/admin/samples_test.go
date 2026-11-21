package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/viz/jobs"
)

func sampleFixtureReader(t *testing.T, respond func(*http.Request, map[string]any) string, configs ...*config.Config) func(context.Context, string, []jobs.AdminJob, time.Time) ([]Sample, error) {
	t.Helper()
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/" {
			fmt.Fprint(w, `{"version":{"number":"8.17.0"}}`)
			return
		}
		var query map[string]any
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, respond(r, query))
	}))
	t.Cleanup(es.Close)
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"clusters": []any{map[string]any{"cluster_name": "cluster-a", "cluster_type": "slurm", "tags": []string{"tag-a", "tag-b"}, "enabled": true, "extra": map[string]any{"es_url": es.URL}}}, "total": 1})
	}))
	t.Cleanup(management.Close)
	manager := cluster.NewManager(management.URL, time.Hour)
	cfg := &config.Config{}
	if len(configs) > 0 {
		cfg = configs[0]
	}
	return NewSampleReader(cfg, repository.NewClientManager(manager), manager)
}

const emptySamplePage = `{"timed_out":false,"_shards":{"failed":0},"hits":{"total":{"value":0},"hits":[]},"aggregations":{"instances":{"buckets":[]}}}`

func samplePage(tag string, step int, after bool) string {
	suffix := ""
	if after {
		suffix = fmt.Sprintf(`,"after_key":{"tag":%q,"job":"42","host":"node-a","step":%d}`, tag, step)
	}
	return fmt.Sprintf(`{"timed_out":false,"_shards":{"failed":0},"hits":{"total":{"value":2},"hits":[]},"aggregations":{"instances":{"buckets":[{"key":{"tag":%q,"job":"42","host":"node-a","step":%d},"doc_count":1,"latest":{"hits":{"hits":[{"_source":{"@timestamp":"2026-09-23T02:59:59Z","hostname":"node-a","job_info":{"NativeJobID":"42","cluster_name":"cluster-a","clusterTag":%q,"sub_attr":{"step_id":%d,"user":"alice"}},"data":{"collect_period":5,"summary":{"cpuPercent":250,"mem_rss_kb":2048},"process_data":[{"cpuPercent":900,"mem_rss_kb":9999}]}}}]}}}]%s}}}`, tag, step, tag, step, suffix)
}

func sampleCurrentJobs() []jobs.AdminJob {
	return []jobs.AdminJob{
		{ClusterName: "cluster-a", ClusterType: "slurm", Tag: "tag-a", JobID: "42", Owner: "alice", SubmittedAt: "2026-09-23 10:50:00"},
		{ClusterName: "cluster-a", ClusterType: "slurm", Tag: "tag-b", JobID: "42", Owner: "alice", SubmittedAt: "2026-09-22T01:00:00Z"},
	}
}
func sampleNow() time.Time { return time.Date(2026, 9, 23, 3, 0, 0, 0, time.UTC) }

func TestSampleReaderQueriesCurrentIdentitiesAndPages(t *testing.T) {
	cpuPages, totalCalls := 0, 0
	reader := sampleFixtureReader(t, func(r *http.Request, q map[string]any) string {
		totalCalls++
		raw, _ := json.Marshal(q)
		body := string(raw)
		for _, required := range []string{"job_info.clusterName.keyword", "job_info.cluster_name.keyword", "cluster-a", "job_info.JobNativeID.keyword", "job_info.NativeJobID.keyword", "job_info.clusterTag.keyword", "tag-a", "tag-b", "job_info.sub_attr.user.keyword", "alice", "2026-09-23T02:50:00Z", "2026-09-23T02:45:00Z", "2026-09-23T03:00:00Z", "top_hits", "composite", "job_info.sub_attr.step_id", "missing_bucket"} {
			if !strings.Contains(body, required) {
				t.Errorf("query missing %q: %s", required, body)
			}
		}
		if q["size"] != float64(0) {
			t.Errorf("raw scan: %v", q["size"])
		}
		if strings.Contains(body, `"data"`) || strings.Contains(body, "data.files") || strings.Contains(body, "connections") {
			t.Errorf("unbounded projection: %s", body)
		}
		if strings.Contains(r.URL.Path, "cpumem_collector_") {
			cpuPages++
			if cpuPages == 1 {
				return samplePage("tag-a", 0, true)
			}
			if !strings.Contains(body, `"after":{"host":"node-a","job":"42","step":0,"tag":"tag-a"}`) {
				t.Errorf("lost after_key: %s", body)
			}
			return samplePage("tag-b", 1, false)
		}
		return emptySamplePage
	})
	samples, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow())
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 || cpuPages != 2 || totalCalls != 6 {
		t.Fatalf("samples=%+v cpu pages=%d total=%d", samples, cpuPages, totalCalls)
	}
	for i, s := range samples {
		if s.Tag != []string{"tag-a", "tag-b"}[i] || s.Step != fmt.Sprint(i) || s.JobID != "42" || s.PeriodMS != 5000 || s.Owner != "alice" {
			t.Errorf("identity: %+v", s)
		}
		if s.Metrics.CPUCores == nil || *s.Metrics.CPUCores != 2.5 || s.Metrics.RSSBytes == nil || *s.Metrics.RSSBytes != 2097152 {
			t.Errorf("metrics: %+v", s.Metrics)
		}
	}
}

func TestSampleReaderRejectsIncompleteResponses(t *testing.T) {
	for name, response := range map[string]string{
		"timeout":             strings.Replace(emptySamplePage, `"timed_out":false`, `"timed_out":true`, 1),
		"partial shards":      strings.Replace(emptySamplePage, `"failed":0`, `"failed":1`, 1),
		"missing aggregation": `{"hits":{"hits":[]}}`,
		"malformed bucket":    strings.Replace(emptySamplePage, `"buckets":[]`, `"buckets":[{}]`, 1),
		"foreign owner":       strings.ReplaceAll(samplePage("tag-a", 0, false), "alice", "mallory"),
		"old submission":      strings.ReplaceAll(samplePage("tag-a", 0, false), "02:59:59Z", "02:49:59Z"),
		"foreign cluster":     strings.ReplaceAll(samplePage("tag-a", 0, false), `"cluster_name":"cluster-a"`, `"cluster_name":"foreign"`),
	} {
		t.Run(name, func(t *testing.T) {
			reader := sampleFixtureReader(t, func(*http.Request, map[string]any) string { return response })
			if _, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow()); err == nil {
				t.Fatal("incomplete or foreign evidence reported complete")
			}
		})
	}
}

func TestSampleReaderRejectsRepeatedCursor(t *testing.T) {
	calls := 0
	reader := sampleFixtureReader(t, func(*http.Request, map[string]any) string { calls++; return samplePage("tag-a", 0, true) })
	if _, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow()); err == nil {
		t.Fatal("repeated page accepted")
	}
	if calls > 3 {
		t.Fatalf("unbounded retry: %d", calls)
	}
}

func TestSampleReaderEmptyJobsNeedNoElasticsearch(t *testing.T) {
	samples, err := NewSampleReader(nil, nil, nil)(context.Background(), "cluster-a", nil, sampleNow())
	if err != nil || samples == nil || len(samples) != 0 {
		t.Fatalf("samples=%v err=%v", samples, err)
	}
}

func TestSampleMetricsUseSummaryAndPerMetricFallback(t *testing.T) {
	metrics := metricsFromSample("cpumem", map[string]any{"summary": map[string]any{"cpuPercent": float64(0)}, "process_data": []any{map[string]any{"cpuPercent": float64(100), "mem_rss_kb": float64(1024)}}})
	if metrics.CPUCores == nil || *metrics.CPUCores != 0 || metrics.RSSBytes == nil || *metrics.RSSBytes != 1048576 {
		t.Fatalf("summary/fallback = %+v", metrics)
	}
}

func TestSampleReaderBoundsPaginationAndJobCount(t *testing.T) {
	calls := 0
	reader := sampleFixtureReader(t, func(*http.Request, map[string]any) string { calls++; return samplePage("tag-a", calls, true) })
	samples, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow())
	if err == nil || calls != 50 || len(samples) != 50 {
		t.Fatalf("unbounded/incomplete pagination: calls=%d samples=%d err=%v", calls, len(samples), err)
	}
	calls = 0
	if _, err := reader(context.Background(), "cluster-a", make([]jobs.AdminJob, 1001), sampleNow()); err == nil || calls != 0 {
		t.Fatalf("job budget: calls=%d err=%v", calls, err)
	}
}

func TestSampleReaderPreservesSameJobSteps(t *testing.T) {
	page := 0
	reader := sampleFixtureReader(t, func(r *http.Request, q map[string]any) string {
		if !strings.Contains(r.URL.Path, "cpumem_collector_") {
			return emptySamplePage
		}
		page++
		return samplePage("tag-a", page, page == 1)
	})
	samples, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow())
	if err != nil || len(samples) != 2 || samples[0].Step != "1" || samples[1].Step != "2" {
		t.Fatalf("lost step identity: %+v %v", samples, err)
	}
}

func TestSampleReaderCondorMissingStepAndOwner(t *testing.T) {
	reader := sampleFixtureReader(t, func(r *http.Request, q map[string]any) string {
		body, _ := json.Marshal(q)
		if !strings.Contains(string(body), "job_info.sub_attr.owner.keyword") {
			t.Errorf("missing Condor owner predicate: %s", body)
		}
		if !strings.Contains(r.URL.Path, "cpumem_collector_") {
			return emptySamplePage
		}
		raw := strings.ReplaceAll(samplePage("tag-a", 0, false), `"step":0`, `"step":null`)
		raw = strings.ReplaceAll(raw, `"step_id":0,"user":"alice"`, ``)
		return raw
	})
	current := sampleCurrentJobs()[:1]
	current[0].ClusterType = "condor"
	samples, err := reader(context.Background(), "cluster-a", current, sampleNow())
	if err != nil || len(samples) != 1 || samples[0].Step != "" || samples[0].Owner != "" {
		t.Fatalf("missing optional metadata: %+v %v", samples, err)
	}
}

func TestSampleReaderRejectsMalformedOwnerAndCount(t *testing.T) {
	for name, response := range map[string]string{
		"owner number": strings.ReplaceAll(samplePage("tag-a", 0, false), `"user":"alice"`, `"user":42`),
		"zero count":   strings.ReplaceAll(samplePage("tag-a", 0, false), `"doc_count":1`, `"doc_count":0`),
	} {
		t.Run(name, func(t *testing.T) {
			reader := sampleFixtureReader(t, func(*http.Request, map[string]any) string { return response })
			if _, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow()); err == nil {
				t.Fatal("malformed evidence accepted")
			}
		})
	}
}

func TestSampleMetricsMissingInvalidAndRateValues(t *testing.T) {
	for _, data := range []map[string]any{
		{}, {"job_total": map[string]any{"rchar": float64(999), "wchar": float64(1000)}},
		{"job_total": map[string]any{"rchar_speed": float64(8)}},
		{"job_total": map[string]any{"rchar_speed": float64(8), "wchar_speed": float64(-1)}},
	} {
		if got := metricsFromSample("new_io_usage", data); got.IOBytesPerSecond != nil {
			t.Fatalf("fabricated throughput: %+v", got)
		}
	}
	got := metricsFromSample("new_io_usage", map[string]any{"job_total": map[string]any{"rchar_speed": float64(8), "wchar_speed": float64(2), "rchar": float64(999999)}})
	if got.IOBytesPerSecond == nil || *got.IOBytesPerSecond != 10 {
		t.Fatalf("rate: %+v", got)
	}
	got = metricsFromSample("cpumem", map[string]any{"process_data": []any{map[string]any{"cpuPercent": float64(100), "mem_rss_kb": float64(10)}, map[string]any{"mem_rss_kb": float64(20)}}})
	if got.CPUCores != nil || got.RSSBytes == nil || *got.RSSBytes != 30720 {
		t.Fatalf("partial process metrics should be unknown: %+v", got)
	}
	for _, collector := range []string{"gpu", "net", "fs_metadata"} {
		got = metricsFromSample(collector, map[string]any{"summary": map[string]any{"cpuPercent": float64(900), "avg_gpu_util": float64(900)}})
		if got.CPUCores != nil || got.RSSBytes != nil || got.IOBytesPerSecond != nil {
			t.Fatalf("invented %s metric: %+v", collector, got)
		}
	}
}

func TestSampleReaderUsesCollectorRegistryIndexPattern(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"collectors":[{"name":"cpumem","index_pattern":"site_{collector}_metrics_{date}"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := model.LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	reader := sampleFixtureReader(t, func(r *http.Request, q map[string]any) string {
		if strings.Contains(r.URL.Path, "cpumem") {
			if r.URL.Path != "/site_cpumem_metrics_*/_search" {
				t.Errorf("registry index ignored: %s", r.URL.Path)
			}
			seen = true
			return strings.ReplaceAll(samplePage("tag-a", 0, false), `"summary":{"cpuPercent":250,"mem_rss_kb":2048},`, "")
		}
		return emptySamplePage
	}, &config.Config{Registry: registry})
	samples, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow())
	if err != nil || !seen || len(samples) != 1 {
		t.Fatalf("samples=%+v seen=%v err=%v", samples, seen, err)
	}
	if samples[0].Metrics.CPUCores == nil || *samples[0].Metrics.CPUCores != 9 || samples[0].Metrics.RSSBytes == nil || *samples[0].Metrics.RSSBytes != 10238976 {
		t.Fatalf("process-only frame metrics: %+v", samples[0].Metrics)
	}
}

func TestSampleReaderRejectsOversizedResponse(t *testing.T) {
	reader := sampleFixtureReader(t, func(*http.Request, map[string]any) string { return strings.Repeat(" ", 8<<20) + emptySamplePage })
	if _, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow()); err == nil || !strings.Contains(err.Error(), "response_too_large") {
		t.Fatalf("response byte cap: %v", err)
	}
}

func TestSampleMetricsNeverReturnNonFiniteValues(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), -1} {
		got := metricsFromSample("cpumem", map[string]any{"summary": map[string]any{"cpuPercent": value, "mem_rss_kb": value}})
		if got.CPUCores != nil || got.RSSBytes != nil {
			t.Fatalf("invalid metric escaped: %+v", got)
		}
	}
	got := metricsFromSample("cpumem", map[string]any{"summary": map[string]any{"mem_rss_kb": math.MaxFloat64}})
	if got.RSSBytes != nil {
		t.Fatalf("RSS conversion overflow escaped: %v", *got.RSSBytes)
	}
	got = metricsFromSample("new_io_usage", map[string]any{"job_total": map[string]any{"rchar_speed": math.MaxFloat64, "wchar_speed": math.MaxFloat64}})
	if got.IOBytesPerSecond != nil {
		t.Fatal("speed sum overflow escaped")
	}
}

func TestSampleReaderRejectsFullPageWithoutContinuation(t *testing.T) {
	buckets := []any{}
	for step := 0; step < 200; step++ {
		var wire map[string]any
		if err := json.Unmarshal([]byte(samplePage("tag-a", step, false)), &wire); err != nil {
			t.Fatal(err)
		}
		instance := wire["aggregations"].(map[string]any)["instances"].(map[string]any)
		buckets = append(buckets, instance["buckets"].([]any)[0])
	}
	raw, _ := json.Marshal(map[string]any{"hits": map[string]any{"hits": []any{}}, "aggregations": map[string]any{"instances": map[string]any{"buckets": buckets}}})
	reader := sampleFixtureReader(t, func(*http.Request, map[string]any) string { return string(raw) })
	if _, err := reader(context.Background(), "cluster-a", sampleCurrentJobs(), sampleNow()); err == nil {
		t.Fatal("full page without cursor reported complete")
	}
}
