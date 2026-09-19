package vizapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
)

func TestMonitorCursorSurvivesAuthorizationObservation(t *testing.T) {
	// Given：真实监控服务、HTTP ES 替身和可改变所有权的调度器。
	var mu sync.Mutex
	var windows []string
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/" {
			_, _ = w.Write([]byte(`{"version":{"number":"8.0.0"}}`))
			return
		}
		var query map[string]any
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(r.URL.Path, "cpumem_collector") {
			encoded, _ := json.Marshal(query["query"])
			mu.Lock()
			windows = append(windows, string(encoded))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"hits":{"total":{"value":2},"hits":[{"_index":"cpumem_collector_2026.09.01","sort":[1],"_source":{"@timestamp":"2026-09-01T02:00:00Z","hostname":"node1","job_info":{"NativeJobID":"j"},"data":{"summary":{"cpuPercent":10,"mem_rss_kb":100}}}}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":{"total":{"value":0},"hits":[]}}`))
	}))
	defer es.Close()
	meta := condorCluster("c", []string{"mine", "other"})
	meta["extra"] = map[string]any{"es_url": es.URL}
	env := newShareFaceEnv(t, "dev", []map[string]any{meta})
	env.cfg.Registry = model.BuildDefaultRegistry()
	env.cfg.Normalize()
	esManager := repository.NewClientManager(env.agent.deps.Cluster)
	query := service.NewQueryService(env.cfg, esManager, env.agent.deps.Cluster)
	mon := monitor.NewService(env.cfg, query, esManager)
	owner, submitted := "alice", "2026-09-01T00:00:00Z"
	tags := []string{"mine", "other"}
	var observations []time.Time
	router := newMonitorRouter(t, &store.SessionUser{Username: "alice"}, func(h *jobHandler) {
		h.monitor = mon
		h.service.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: "c", Type: "condor", Tags: tags}, nil
		}
		h.service.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			observations = append(observations, time.Now())
			return &scheduler.Job{JobID: id, Owner: owner, QueueTime: submitted}, nil
		}
	})
	payload := map[string]any{"jobId": "j", "cluster_name": "c", "start_time": "2026-09-01T02:00:00Z", "limit": 1}
	_, first := doPostJSON(t, router, "/api/v2/joblens/job_monitor_data", payload)
	data, ok := first["data"].(map[string]any)
	if !ok {
		t.Fatalf("first=%v", first)
	}
	page, ok := data["pagination"].(map[string]any)
	if !ok {
		t.Fatalf("first=%v", first)
	}
	cursor, ok := page["next_cursor"].(string)
	if !ok || cursor == "" {
		t.Fatalf("page=%v", page)
	}
	// When：不提供 end_time，下一次授权观测时间已经前进。
	payload["cursor"] = cursor
	_, second := doPostJSON(t, router, "/api/v2/joblens/job_monitor_data", payload)
	// Then：续页使用签名的首屏窗口，而不是新的当前时间。
	secondData, ok := second["data"].(map[string]any)
	if !ok || secondData["require_full_refresh"] == true {
		t.Fatalf("second=%v", second)
	}
	if !observations[len(observations)-1].After(observations[0]) {
		t.Fatal("authorization time did not advance")
	}
	mu.Lock()
	if len(windows) != 2 || windows[0] != windows[1] {
		t.Errorf("windows=%v", windows)
	}
	mu.Unlock()
	for _, scenario := range []string{"tampered", "narrower-tags", "new-instance", "new-owner", "changed-window"} {
		t.Run(scenario, func(t *testing.T) {
			owner, submitted, tags = "alice", "2026-09-01T00:00:00Z", []string{"mine", "other"}
			payload["cursor"] = cursor
			delete(payload, "end_time")
			switch scenario {
			case "tampered":
				payload["cursor"] = cursor + "x"
			case "narrower-tags":
				tags = []string{"mine"}
			case "new-instance":
				submitted = "2026-09-01T01:00:00Z"
			case "new-owner":
				owner = "bob"
			case "changed-window":
				payload["end_time"] = "2026-09-02T00:00:00Z"
			}
			_, result := doPostJSON(t, router, "/api/v2/joblens/job_monitor_data", payload)
			if result["status"] != "403" {
				d, ok := result["data"].(map[string]any)
				if !ok || d["require_full_refresh"] != true {
					t.Fatalf("result=%v", result)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(windows) != 2 {
				t.Fatalf("denied request queried ES: %v", windows)
			}
		})
	}
}
