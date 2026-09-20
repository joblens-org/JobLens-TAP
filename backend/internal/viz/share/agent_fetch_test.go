package share

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

type fetchRequestLog struct {
	mu    sync.Mutex
	paths []string
}

func (log *fetchRequestLog) add(path string) {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.paths = append(log.paths, path)
}

func (log *fetchRequestLog) snapshot() []string {
	log.mu.Lock()
	defer log.mu.Unlock()
	return append([]string(nil), log.paths...)
}

func TestAgentFetchScript_uses_compatibility_get_when_result_complete(t *testing.T) {
	// Given
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 不可用")
	}
	requests := &fetchRequestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.add(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"records":[{"cluster":"cluster-a","collector":"cpumem","time":"2026-09-20T00:00:00Z","host":"node-a","job":"123.0","cpu":12.5}],"pagination":{"total":1,"has_more":false,"truncated":false,"pages_fetched":1}}}`))
	}))
	defer server.Close()

	tempDir := t.TempDir()
	scriptPath := filepath.Join(tempDir, "joblens_fetch.py")
	if err := os.WriteFile(scriptPath, []byte(AgentFetchScript()), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	outputPath := filepath.Join(tempDir, "tap-result.json")
	cmd := exec.Command(python, scriptPath,
		"--mode", "auto",
		"--cluster", "cluster-a",
		"--job", "123.0",
		"--from", "2026-09-20T00:00:00Z",
		"--to", "2026-09-20T01:00:00Z",
		"--output", outputPath,
	)
	cmd.Env = append(os.Environ(),
		"JOBLENS_BASE_URL="+server.URL,
		"JOBLENS_TOKEN=test-token",
	)

	// When
	combined, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run fetcher: %v\n%s", err, combined)
	}

	// Then
	raw, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	var result struct {
		Records    []map[string]any `json:"records"`
		Pagination struct {
			Truncated bool `json:"truncated"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if len(result.Records) != 1 || result.Pagination.Truncated {
		t.Fatalf("result=%s", raw)
	}
	wantPath := "/api/v2/agent/test-token/jobs/cluster-a/123.0"
	gotPaths := requests.snapshot()
	if len(gotPaths) != 1 || gotPaths[0] != wantPath {
		t.Fatalf("paths=%v want=[%s]", gotPaths, wantPath)
	}
}

func TestAgentFetchScript_falls_back_to_stream_when_get_is_truncated(t *testing.T) {
	// Given
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 不可用")
	}
	requests := &fetchRequestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.add(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/agent/test-token/jobs/cluster-a/123.0" {
			_, _ = w.Write([]byte(`{"data":{"records":[{"time":"partial"}],"pagination":{"total":200000,"has_more":true,"truncated":true,"pages_fetched":20}}}`))
			return
		}
		if r.URL.Path == "/api/v2/agent/test-token/jobs/cluster-a/123.0/stream" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte("{\"type\":\"meta\",\"data\":{}}\n"))
			_, _ = w.Write([]byte("{\"type\":\"records\",\"data\":{\"records\":[{\"cluster\":\"cluster-a\",\"collector\":\"cpumem\",\"time\":\"2026-09-20T00:00:00Z\",\"host\":\"node-a\",\"job\":\"123.0\",\"cpu\":12.5}],\"returned\":1}}\n"))
			_, _ = w.Write([]byte("{\"type\":\"done\",\"data\":{\"complete\":true,\"truncated\":false,\"stop_reason\":\"exhausted\",\"returned\":1,\"cursor\":\"\",\"failed_clusters\":[]}}\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	outputPath := runEmbeddedFetcher(t, python, server.URL, "2026-09-20T00:00:00Z", "2026-09-20T01:00:00Z", "--mode", "auto")

	// When
	raw, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}

	// Then
	var result struct {
		Records    []map[string]any `json:"records"`
		Pagination struct {
			Truncated bool `json:"truncated"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if len(result.Records) != 1 || result.Records[0]["time"] != "2026-09-20T00:00:00Z" || result.Pagination.Truncated {
		t.Fatalf("result=%s", raw)
	}
	wantPaths := []string{
		"/api/v2/agent/test-token/jobs/cluster-a/123.0",
		"/api/v2/agent/test-token/jobs/cluster-a/123.0/stream",
	}
	gotPaths := requests.snapshot()
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("paths=%v want=%v", gotPaths, wantPaths)
	}
}

func TestAgentFetchScript_splits_time_window_when_stream_is_truncated(t *testing.T) {
	// Given
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 不可用")
	}
	requests := &fetchRequestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.add(r.URL.Path + "?" + r.URL.RawQuery)
		if r.URL.Path == "/api/v2/agent/test-token/jobs/cluster-a/123.0" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"records":[],"pagination":{"total":200000,"has_more":true,"truncated":true,"pages_fetched":20}}}`))
			return
		}
		if r.URL.Path != "/api/v2/agent/test-token/jobs/cluster-a/123.0/stream" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		from := r.URL.Query().Get("from")
		to := r.URL.Query().Get("to")
		_, _ = w.Write([]byte("{\"type\":\"meta\",\"data\":{}}\n"))
		if from == "2026-09-20T00:00:00Z" && to == "2026-09-20T01:00:00Z" {
			_, _ = w.Write([]byte("{\"type\":\"done\",\"data\":{\"complete\":false,\"truncated\":true,\"stop_reason\":\"record_limit\",\"returned\":0,\"cursor\":\"\",\"failed_clusters\":[]}}\n"))
			return
		}

		record := `{"cluster":"cluster-a","collector":"cpumem","time":"2026-09-20T00:30:00Z","host":"node-a","job":"123.0","cpu":12.5}`
		_, _ = w.Write([]byte("{\"type\":\"records\",\"data\":{\"records\":[" + record + "],\"returned\":1}}\n"))
		_, _ = w.Write([]byte("{\"type\":\"done\",\"data\":{\"complete\":true,\"truncated\":false,\"stop_reason\":\"exhausted\",\"returned\":1,\"cursor\":\"\",\"failed_clusters\":[]}}\n"))
	}))
	defer server.Close()

	// When
	outputPath := runEmbeddedFetcher(t, python, server.URL, "2026-09-20T00:00:00Z", "2026-09-20T01:00:00Z")

	// Then
	raw, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	var result struct {
		Records    []map[string]any `json:"records"`
		Pagination struct {
			Truncated bool `json:"truncated"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if len(result.Records) != 1 || result.Pagination.Truncated {
		t.Fatalf("result=%s", raw)
	}
	gotRequests := requests.snapshot()
	if len(gotRequests) != 3 {
		t.Fatalf("requests=%v", gotRequests)
	}
	for _, fragment := range []string{
		"from=2026-09-20T00%3A00%3A00Z&to=2026-09-20T00%3A30%3A00Z",
		"from=2026-09-20T00%3A30%3A00Z&to=2026-09-20T01%3A00%3A00Z",
	} {
		if !slices.ContainsFunc(gotRequests, func(request string) bool { return strings.Contains(request, fragment) }) {
			t.Fatalf("requests=%v missing=%s", gotRequests, fragment)
		}
	}
}

func runEmbeddedFetcher(t *testing.T, python, baseURL, fromTime, toTime string, extra ...string) string {
	t.Helper()
	tempDir := t.TempDir()
	scriptPath := filepath.Join(tempDir, "joblens_fetch.py")
	if err := os.WriteFile(scriptPath, []byte(AgentFetchScript()), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	outputPath := filepath.Join(tempDir, "tap-result.json")
	cmd := exec.Command(python, scriptPath,
		"--cluster", "cluster-a",
		"--job", "123.0",
		"--from", fromTime,
		"--to", toTime,
		"--output", outputPath,
	)
	cmd.Args = append(cmd.Args, extra...)
	cmd.Env = append(os.Environ(),
		"JOBLENS_BASE_URL="+baseURL,
		"JOBLENS_TOKEN=test-token",
	)
	combined, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run fetcher: %v\n%s", err, combined)
	}
	return outputPath
}
