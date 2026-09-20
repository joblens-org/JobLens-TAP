package share

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fetchMeta = "{\"type\":\"meta\",\"data\":{}}\n"
const fetchDone = "{\"type\":\"done\",\"data\":{\"complete\":true,\"truncated\":false,\"stop_reason\":\"exhausted\",\"returned\":0}}\n"
const fetchTruncated = "{\"type\":\"done\",\"data\":{\"complete\":false,\"truncated\":true,\"stop_reason\":\"record_limit\",\"returned\":0}}\n"
const fetchPartialJSON = `{"data":{"records":[],"pagination":{"total":1,"has_more":true,"truncated":true,"pages_fetched":1}}}`

type fetchExecution struct {
	output []byte
	logs   string
	err    error
}

func executeFetcher(t *testing.T, baseURL string, extra []string) fetchExecution {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 不可用", err)
	}
	path := filepath.Join(t.TempDir(), "output.json")
	if err := os.WriteFile(path, []byte("previous-output"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	args := []string{"joblens_fetch.py", "--cluster", "cluster-a", "--job", "123.0", "--from", "2026-09-20T00:00:00Z", "--to", "2026-09-20T01:00:00Z", "--output", path}
	cmd := exec.CommandContext(ctx, python, append(args, extra...)...)
	cmd.Env = append(os.Environ(), "JOBLENS_BASE_URL="+baseURL, "JOBLENS_TOKEN=secret-test-token")
	logs, runErr := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("fetcher exceeded test deadline: %s", logs)
	}
	output, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fetchExecution{output: output, logs: string(logs), err: runErr}
}

func TestAgentFetch_rejects_malformed_responses_without_replacing_output(t *testing.T) {
	for name, body := range map[string]string{
		"missing pagination": `{"data":{"records":[]}}`,
		"missing flags":      `{"data":{"records":[],"pagination":{"total":0}}}`,
		"wrong flag type":    `{"data":{"records":[],"pagination":{"total":0,"truncated":"false","has_more":false,"pages_fetched":1}}}`,
		"invalid records":    `{"data":{"records":[1],"pagination":{"total":1,"truncated":false,"has_more":false,"pages_fetched":1}}}`,
		"wrong total":        `{"data":{"records":[],"pagination":{"total":2,"truncated":false,"has_more":false,"pages_fetched":1}}}`,
		"duplicate keys":     `{"data":{"records":[],"pagination":{"total":0,"truncated":true,"truncated":false,"has_more":false,"pages_fetched":1}}}`,
		"missing done":       fetchMeta,
		"missing meta":       fetchDone,
		"duplicate meta":     fetchMeta + fetchMeta + fetchDone,
		"after done":         fetchMeta + fetchDone + fetchMeta,
		"error":              fetchMeta + "{\"type\":\"error\",\"data\":{\"message\":\"secret-test-token\"}}\n",
		"unknown frame":      fetchMeta + "{\"type\":\"secret-test-token\",\"data\":{}}\n" + fetchDone,
		"incomplete":         fetchMeta + strings.Replace(fetchDone, `"complete":true`, `"complete":false`, 1),
		"failed clusters":    fetchMeta + strings.Replace(fetchDone, `"returned":0`, `"returned":0,"failed_clusters":["c"]`, 1),
		"wrong count":        fetchMeta + strings.Replace(fetchDone, `"returned":0`, `"returned":1`, 1),
		"missing flags done": fetchMeta + "{\"type\":\"done\",\"data\":{}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			// Given：协议错误不能覆盖已有结果，也不能输出远端回显的令牌。
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(body, `{"data"`) && !strings.HasSuffix(r.URL.Path, "/stream") {
					_, _ = w.Write([]byte(fetchPartialJSON))
					return
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			// When
			result := executeFetcher(t, server.URL, nil)
			// Then
			if result.err == nil || string(result.output) != "previous-output" || strings.Contains(result.logs, "secret-test-token") {
				t.Fatalf("result=%+v", result)
			}
		})
	}
}

func TestAgentFetch_refuses_redirects_without_contacting_target(t *testing.T) {
	// Given
	var contacted atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted.Add(1)
		_, _ = w.Write([]byte(fetchPartialJSON))
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer server.Close()
	// When
	result := executeFetcher(t, server.URL, nil)
	// Then
	if result.err == nil || contacted.Load() != 0 || strings.Contains(result.logs, "secret-test-token") || string(result.output) != "previous-output" {
		t.Fatalf("contacts=%d result=%+v", contacted.Load(), result)
	}
}

func TestAgentFetch_bounds_permanent_truncation(t *testing.T) {
	// Given
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/stream") {
			_, _ = w.Write([]byte(fetchPartialJSON))
			return
		}
		_, _ = w.Write([]byte(fetchMeta + fetchTruncated))
	}))
	defer server.Close()
	// When
	result := executeFetcher(t, server.URL, nil)
	// Then
	if result.err == nil || requests.Load() > 18 || string(result.output) != "previous-output" {
		t.Fatalf("requests=%d result=%+v", requests.Load(), result)
	}
}

func TestAgentFetch_rejects_invalid_time_before_request(t *testing.T) {
	for _, value := range []string{"invalid", "2026-09-20T00:00:00", "2026-09-21T00:00:00Z", "2026-09-20T01:00:00Z"} {
		t.Run(value, func(t *testing.T) {
			// Given
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = w.Write([]byte(`{"data":{"records":[],"pagination":{"total":0,"has_more":false,"truncated":false,"pages_fetched":1}}}`))
			}))
			defer server.Close()
			// When
			result := executeFetcher(t, server.URL, []string{"--from", value})
			// Then
			if result.err == nil || requests.Load() != 0 || string(result.output) != "previous-output" {
				t.Fatalf("requests=%d result=%+v", requests.Load(), result)
			}
		})
	}
}
