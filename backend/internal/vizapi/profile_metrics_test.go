package vizapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

func profileMetricsDeps(t *testing.T, submitted time.Time, search http.HandlerFunc) ProfileStreamDeps {
	t.Helper()
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/" {
			fmt.Fprint(w, `{"version":{"number":"8.0.0"}}`)
			return
		}
		search(w, r)
	}))
	t.Cleanup(es.Close)
	meta := condorCluster("pool", []string{"selected", "other"})
	meta["extra"] = map[string]any{"es_url": es.URL}
	_, h := newStreamTestServer(t, config.VizConfig{}, []map[string]any{meta})
	h.deps.Config.Registry = model.BuildDefaultRegistry()
	h.deps.Jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		since := submitted
		if tag == "other" {
			since = since.Add(time.Second)
		}
		return &scheduler.Job{JobID: id, Owner: "alice", Status: "RUNNING", QueueTime: since.Format(time.RFC3339Nano)}, nil
	}
	return ProfileStreamDeps{Config: h.deps.Config, Jobs: h.deps.Jobs, Cluster: h.deps.Cluster, ESManager: repository.NewClientManager(h.deps.Cluster)}
}

func TestProfileMetricsScopeAndZero(t *testing.T) {
	submitted := time.Now().UTC().Add(-5 * time.Second)
	started := submitted.Add(2 * time.Second)
	deps := profileMetricsDeps(t, submitted, func(w http.ResponseWriter, r *http.Request) {
		var query map[string]any
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			t.Error(err)
			return
		}
		encoded, _ := json.Marshal(query["query"])
		for _, term := range []string{
			`"job_info.clusterTag.keyword":"selected"`, `"job_info.JobNativeID.keyword":"42.0"`,
			`"job_info.clusterName.keyword":"pool"`, `"job_info.sub_attr.owner.keyword":"alice"`,
			`"gte":"` + started.Format(time.RFC3339Nano) + `"`,
		} {
			if !strings.Contains(string(encoded), term) {
				t.Errorf("missing %s in %s", term, encoded)
			}
		}
		if strings.Contains(string(encoded), "other") || strings.Contains(string(encoded), `"job_info.clusterTag.keyword":""`) || query["size"] != float64(0) {
			t.Errorf("too broad: %v", query)
		}
		aggs := map[string]any{}
		for key, raw := range query["aggs"].(map[string]any) {
			field := raw.(map[string]any)["stats"].(map[string]any)["field"]
			switch field {
			case "data.summary.cpuPercent":
				aggs[key] = map[string]any{"count": 2, "avg": 0, "max": 0}
			case "data.summary.mem_rss_kb":
				aggs[key] = map[string]any{"count": 2, "avg": 2, "max": 3}
			case "data.job_total.rchar_speed":
				aggs[key] = map[string]any{"count": 1, "avg": 40, "max": 40}
			case "data.job_total.wchar_speed":
				aggs[key] = map[string]any{"count": 0, "avg": nil, "max": nil}
			default:
				t.Errorf("unexpected metric %v", field)
			}
		}
		aggs["extra"] = "credentials-on-worker"
		json.NewEncoder(w).Encode(map[string]any{"hits": map[string]any{"total": map[string]any{"value": 2}}, "aggregations": aggs})
	})
	result, err := profileMetrics(context.Background(), deps, "alice", "pool", "42.0", "selected", nil, 60, started)
	if err != nil || result["status"] != "partial" {
		t.Fatalf("result=%v err=%v", result, err)
	}
	serialized, _ := json.Marshal(result)
	for _, private := range []string{"credentials-on-worker", `"42.0"`, "selected", "alice", "job_info", "worker"} {
		if strings.Contains(string(serialized), private) {
			t.Fatalf("private value in %s", serialized)
		}
	}
	metrics := result["metrics"].(map[string]any)
	for key, want := range map[string]string{
		"cpu_percent":               `{"avg":0,"max":0,"samples":2}`,
		"rss_bytes":                 `{"avg":2048,"max":3072,"samples":2}`,
		"io_read_bytes_per_second":  `{"avg":40,"max":40,"samples":1}`,
		"io_write_bytes_per_second": `{"samples":0}`,
	} {
		got, _ := json.Marshal(metrics[key])
		if string(got) != want {
			t.Errorf("%s: got %s, want %s", key, got, want)
		}
	}
}

func TestProfileMetricsEmptyAndUnavailable(t *testing.T) {
	for _, scenario := range []string{"empty", "timeout", "partial_shards", "bad_response", "http_error"} {
		t.Run(scenario, func(t *testing.T) {
			deps := profileMetricsDeps(t, time.Now().Add(-time.Hour), func(w http.ResponseWriter, r *http.Request) {
				var query struct {
					Aggs map[string]any `json:"aggs"`
				}
				if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
					t.Error(err)
					return
				}
				aggs := map[string]any{}
				for key := range query.Aggs {
					aggs[key] = map[string]any{"count": 0, "avg": nil, "max": nil}
				}
				response := map[string]any{"hits": map[string]any{"total": map[string]any{"value": 0}}, "aggregations": aggs}
				switch scenario {
				case "timeout":
					response["timed_out"] = true
				case "partial_shards":
					response["_shards"] = map[string]any{"failed": 1}
				case "bad_response":
					delete(response, "aggregations")
				case "http_error":
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `{"error":"private ES upstream credentials"}`)
					return
				}
				json.NewEncoder(w).Encode(response)
			})
			got, err := profileMetrics(context.Background(), deps, "alice", "pool", "42.0", "selected", nil, 17, time.Time{})
			if scenario != "empty" {
				if got != nil || err != errProfileMetricsUnavailable {
					t.Fatalf("result=%v err=%v", got, err)
				}
				return
			}
			if err != nil || got["status"] != "no_data" {
				t.Fatalf("result=%v err=%v", got, err)
			}
			from, _ := time.Parse(time.RFC3339Nano, got["from"].(string))
			to, _ := time.Parse(time.RFC3339Nano, got["to"].(string))
			if to.Sub(from) != 17*time.Second {
				t.Fatalf("incorrect window: %v", got)
			}
			for _, metric := range got["metrics"].(map[string]any) {
				values := metric.(map[string]any)
				if len(values) != 1 || values["samples"] != int64(0) {
					t.Fatalf("invented value: %v", metric)
				}
			}
		})
	}
}

func TestProfileMetricsUnauthorizedSchedd(t *testing.T) {
	deps := profileMetricsDeps(t, time.Now().Add(-time.Minute), func(http.ResponseWriter, *http.Request) { t.Error("unexpected ES query") })
	for _, pair := range [][2]string{{"alice", ""}, {"alice", "unknown"}, {"bob", "selected"}} {
		got, err := profileMetrics(context.Background(), deps, pair[0], "pool", "42.0", pair[1], nil, 30, time.Time{})
		if got != nil || !errors.Is(err, jobs.ErrJobNotVisible) {
			t.Errorf("result=%v err=%v", got, err)
		}
	}
}
