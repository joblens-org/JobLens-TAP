package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/handler"
	"github.com/joblens/tap/internal/model"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// setupRouter 创建测试路由（公网收敛后仅 health + timeseries）
func setupRouter() *gin.Engine {
	initQueryService()
	router := gin.New()

	healthHandler := handler.NewHealthHandler(esManager, "test", "abc1234", "2026-01-01T00:00:00Z")
	timeseriesHandler := handler.NewTimeSeriesHandler(esManager, querySvc)

	router.GET("/health", healthHandler.Health)
	router.GET("/data/timeseries", timeseriesHandler.Query)

	return router
}

// TestHealthHandler_Health 测试健康检查（统一响应 {"status":"healthy"}）
func TestHealthHandler_Health(t *testing.T) {
	router := setupRouter()

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}
	if resp["status"] != "healthy" {
		t.Errorf("Expected status healthy, got %v", resp["status"])
	}
}

// TestTimeSeriesHandler_Query 测试 Timeseries 接口
func TestTimeSeriesHandler_Query(t *testing.T) {
	skipIfShort(t)
	skipIfNoJobID(t)
	router := setupRouter()

	url := "/data/timeseries?cluster=" + testCfg.ClusterID +
		"&job=" + testCfg.JobID +
		"&metric=cpu" +
		"&interval=5m" +
		"&from=2026-03-28T00:00:00Z" +
		"&to=2026-03-28T23:59:59Z"

	req := httptest.NewRequest("GET", url, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var resp model.Response
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	t.Logf("Timeseries response: code=%d", resp.Code)

	if data, ok := resp.Data.(map[string]any); ok {
		if metrics, ok := data["metrics"].([]any); ok {
			t.Logf("Metrics: %v", metrics)
		}
		if records, ok := data["records"].([]any); ok {
			t.Logf("Record count: %d", len(records))
		}
	}
}

// TestTimeSeriesHandler_Query_MultiMetric 测试多 metric
func TestTimeSeriesHandler_Query_MultiMetric(t *testing.T) {
	skipIfShort(t)
	skipIfNoJobID(t)
	router := setupRouter()

	url := "/data/timeseries?cluster=" + testCfg.ClusterID +
		"&job=" + testCfg.JobID +
		"&metric=cpu,mem" +
		"&interval=5m" +
		"&from=2026-03-28T00:00:00Z" +
		"&to=2026-03-28T23:59:59Z"

	req := httptest.NewRequest("GET", url, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d, body: %s", w.Code, w.Body.String())
	}

	t.Logf("Timeseries multi-metric response: %s", w.Body.String())
}

// TestTimeSeriesHandler_Query_GroupByHost 测试按主机分组
func TestTimeSeriesHandler_Query_GroupByHost(t *testing.T) {
	skipIfShort(t)
	skipIfNoJobID(t)
	router := setupRouter()

	url := "/data/timeseries?cluster=" + testCfg.ClusterID +
		"&job=" + testCfg.JobID +
		"&metric=cpu" +
		"&interval=5m" +
		"&from=2026-03-28T00:00:00Z" +
		"&to=2026-03-28T23:59:59Z" +
		"&by=host"

	req := httptest.NewRequest("GET", url, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d, body: %s", w.Code, w.Body.String())
	}

	t.Logf("Timeseries group by host response: %s", w.Body.String())
}

// TestTimeSeriesHandler_Query_InvalidRequest 测试无效请求
func TestTimeSeriesHandler_Query_InvalidRequest(t *testing.T) {
	router := setupRouter()

	tests := []struct {
		name   string
		url    string
		expect int
	}{
		{"missing metric", "/data/timeseries?cluster=test&job=12345&interval=1m&from=now-1h", http.StatusBadRequest},
		{"missing interval", "/data/timeseries?cluster=test&job=12345&metric=cpu&from=now-1h", http.StatusBadRequest},
		{"multi cluster", "/data/timeseries?cluster=test,test2&job=12345&metric=cpu&interval=1m&from=now-1h", http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.url, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != tt.expect {
				t.Errorf("Expected status %d, got %d, body: %s", tt.expect, w.Code, w.Body.String())
			}
		})
	}
}

// getKeys 获取 map 的键列表
func getKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

