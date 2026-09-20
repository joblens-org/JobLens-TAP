package share

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentFetch_preserves_distinct_records_and_integer_precision(t *testing.T) {
	// Given：重复仅来自相邻窗口边界，同标签但不同数值及缺失标识都应保留。
	boundary := `{"time":"2026-09-20T00:30:00Z","value":9007199254740993}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/stream") {
			_, _ = w.Write([]byte(fetchPartialJSON))
			return
		}
		query := r.URL.Query()
		if query.Get("from") == "2026-09-20T00:00:00Z" && query.Get("to") == "2026-09-20T01:00:00Z" {
			_, _ = w.Write([]byte(fetchMeta + strings.Replace(fetchTruncated, "record_limit", "upstream_partial", 1)))
			return
		}
		records := boundary + `,{"value":1},{"value":1}`
		if query.Get("from") == "2026-09-20T00:30:00Z" {
			records = boundary + `,{"time":"2026-09-20T00:30:00Z","value":9007199254740994},{"value":2}`
		}
		_, _ = w.Write([]byte(fetchMeta + `{"type":"records","data":{"returned":3,"records":[` + records + "]}}\n" + strings.Replace(fetchDone, `"returned":0`, `"returned":3`, 1)))
	}))
	defer server.Close()
	// When
	result := executeFetcher(t, server.URL, nil)
	// Then
	var data struct {
		Records []struct {
			Value json.Number `json:"value"`
		} `json:"records"`
	}
	if err := json.Unmarshal(result.output, &data); err != nil {
		t.Fatalf("decode: %v; result=%+v", err, result)
	}
	if result.err != nil || len(data.Records) != 5 || data.Records[0].Value.String() != "9007199254740993" || data.Records[3].Value.String() != "9007199254740994" {
		t.Fatalf("result=%+v data=%+v", result, data)
	}
}

func TestAgentFetch_collector_applies_in_both_modes(t *testing.T) {
	for _, mode := range []string{"auto", "stream"} {
		t.Run(mode, func(t *testing.T) {
			// Given
			requests := &fetchRequestLog{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.add(r.URL.Path + "?" + r.URL.RawQuery)
				if strings.HasSuffix(r.URL.Path, "/stream") {
					_, _ = w.Write([]byte(fetchMeta + "{\"type\":\"records\",\"data\":{\"returned\":1,\"records\":[{\"collector\":\"io\",\"value\":9007199254740993}]}}\n" + strings.Replace(fetchDone, `"returned":0`, `"returned":1`, 1)))
					return
				}
				_, _ = w.Write([]byte(`{"data":{"records":[{"collector":"io","value":9007199254740993},{"collector":"cpu","value":2}],"pagination":{"total":2,"has_more":false,"truncated":false,"pages_fetched":1}}}`))
			}))
			defer server.Close()
			// When
			result := executeFetcher(t, server.URL, []string{"--mode", mode, "--collector", "io"})
			// Then
			var data struct {
				Records []struct {
					Collector string      `json:"collector"`
					Value     json.Number `json:"value"`
				} `json:"records"`
				Pagination struct {
					Total int `json:"total"`
				} `json:"pagination"`
			}
			if err := json.Unmarshal(result.output, &data); err != nil {
				t.Fatalf("decode: %v; result=%+v", err, result)
			}
			paths := requests.snapshot()
			if result.err != nil || len(data.Records) != 1 || data.Records[0].Collector != "io" || data.Records[0].Value.String() != "9007199254740993" || data.Pagination.Total != 1 || len(paths) != 1 {
				t.Fatalf("result=%+v data=%+v paths=%v", result, data, paths)
			}
			if mode == "stream" && (!strings.Contains(paths[0], "/stream?") || !strings.Contains(paths[0], "collector=io")) {
				t.Fatalf("paths=%v", paths)
			}
		})
	}
}
