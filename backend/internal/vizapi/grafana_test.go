// grafana_test.go Grafana SimpleJSON 适配层测试（Phase 3 Task 10.2）。
//
// 覆盖：
//   - 开关关闭 → 3 条 /grafana 路由均不存在（404）；
//   - 开关词表（1/true/yes，大小写与空白宽松）；
//   - 开启 → 连通性/search/query 形状；
//   - datapoints 为 [value, ts_ms]，缺失桶补 null；
//   - 仅可聚合别名可用，未知/非可聚合 target → 明确 400；
//   - TAP /data/timeseries 仍解析到 TAP handler（未被适配层改动）。
package vizapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// newGrafanaConfig 构造带内置注册中心的测试配置。
func newGrafanaConfig() *config.Config {
	return &config.Config{Registry: model.BuildDefaultRegistry(), DefaultInterval: "1m"}
}

// newGrafanaEngine 按开关状态装配 /grafana 路由；enabled=true 时 t.Setenv 打开。
func newGrafanaEngine(t *testing.T, enabled bool, deps GrafanaDeps) *gin.Engine {
	t.Helper()
	if enabled {
		t.Setenv("JOBLENS_GRAFANA_ENABLED", "true")
	} else {
		t.Setenv("JOBLENS_GRAFANA_ENABLED", "")
	}
	engine := gin.New()
	RegisterGrafanaRoutes(engine.Group(""), deps)
	return engine
}

// doGrafanaJSON 发起一次请求（body 为 raw JSON 字节，可为 nil）。
func doGrafanaJSON(engine *gin.Engine, method, path string, body []byte) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

// fakeGrafanaQuerier 是可注入的查询接缝：记录调用次数并返回预设结果。
type fakeGrafanaQuerier struct {
	calls int
	reqs  []*model.TimeSeriesRequest
	resp  *model.TimeSeriesResponse
	err   error
}

func (f *fakeGrafanaQuerier) QuerySeries(_ context.Context, req *model.TimeSeriesRequest) (*model.TimeSeriesResponse, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	return f.resp, f.err
}

// TestGrafanaRoutesAbsentWhenDisabled 开关关闭时不得注册任何 /grafana 路由。
func TestGrafanaRoutesAbsentWhenDisabled(t *testing.T) {
	engine := newGrafanaEngine(t, false, GrafanaDeps{})
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/grafana/"},
		{http.MethodPost, "/grafana/query"},
		{http.MethodPost, "/grafana/search"},
	} {
		rec := doGrafanaJSON(engine, tc.method, tc.path, []byte(`{}`))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: status=%d, want 404 when disabled", tc.method, tc.path, rec.Code)
		}
	}
}

// TestGrafanaEnabledWordList 校验宽松开关词表（对齐 legacyBool）。
func TestGrafanaEnabledWordList(t *testing.T) {
	for _, raw := range []string{"1", "true", "TRUE", "yes", " Yes "} {
		t.Setenv("JOBLENS_GRAFANA_ENABLED", raw)
		if !GrafanaEnabled() {
			t.Errorf("value %q: want enabled", raw)
		}
	}
	for _, raw := range []string{"", "0", "false", "no", "on", "enabled"} {
		t.Setenv("JOBLENS_GRAFANA_ENABLED", raw)
		if GrafanaEnabled() {
			t.Errorf("value %q: want disabled", raw)
		}
	}
}

// TestGrafanaConnectivityAndSearch 开启后连通性最小 JSON + search 返回可聚合别名。
func TestGrafanaConnectivityAndSearch(t *testing.T) {
	cfg := newGrafanaConfig()
	engine := newGrafanaEngine(t, true, GrafanaDeps{Config: cfg})

	rec := doGrafanaJSON(engine, http.MethodGet, "/grafana/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("connectivity status=%d, want 200", rec.Code)
	}
	var conn map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatalf("connectivity body: %v", err)
	}
	if conn["status"] != "ok" {
		t.Errorf("connectivity status=%v, want ok", conn["status"])
	}

	rec = doGrafanaJSON(engine, http.MethodPost, "/grafana/search", []byte(`{}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("search status=%d, want 200", rec.Code)
	}
	var got []string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("search body: %v", err)
	}
	want := []string{"cpu", "mem", "io_bytes", "io_write_bytes", "metadata_ops", "metadata_ops_total"}
	if len(got) != len(want) {
		t.Fatalf("search metrics=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("search metrics=%v, want %v", got, want)
		}
	}
	if containsString(got, "name") {
		t.Errorf("search must not expose non-aggregatable alias \"name\": %v", got)
	}
}

// TestGrafanaQueryDatapointsAndNullBucket datapoints 为 [value, ts_ms]，缺失桶补 null。
func TestGrafanaQueryDatapointsAndNullBucket(t *testing.T) {
	base := time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)
	fake := &fakeGrafanaQuerier{resp: &model.TimeSeriesResponse{
		Metrics:   []string{"cpu"},
		Interval:  "1m",
		TimeRange: &model.TimeRange{From: base.Format(time.RFC3339), To: base.Add(3 * time.Minute).Format(time.RFC3339)},
		Records: []model.TimeSeriesRecord{
			{Metric: "cpu", Timestamp: base.Format(time.RFC3339), Value: 1.5},
			{Metric: "cpu", Timestamp: base.Add(2 * time.Minute).Format(time.RFC3339), Value: 2.5},
		},
	}}
	cfg := newGrafanaConfig()
	engine := newGrafanaEngine(t, true, GrafanaDeps{
		Config:  cfg,
		Query:   service.NewQueryService(cfg, nil, nil), // 仅用其 ParserService（区间解析）
		Querier: fake,
	})

	body, _ := json.Marshal(gin.H{
		"range":   gin.H{"from": base.Format(time.RFC3339), "to": base.Add(3 * time.Minute).Format(time.RFC3339)},
		"cluster": "clusterA",
		"job":     "172.0",
		"targets": []gin.H{{"target": "cpu"}},
	})
	rec := doGrafanaJSON(engine, http.MethodPost, "/grafana/query", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("query status=%d body=%s", rec.Code, rec.Body.String())
	}

	var got []grafanaSeries
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("query body: %v", err)
	}
	if len(got) != 1 || got[0].Target != "cpu" {
		t.Fatalf("series=%+v, want single target cpu", got)
	}
	wantTS := []int64{
		base.UnixMilli(),
		base.Add(time.Minute).UnixMilli(),
		base.Add(2 * time.Minute).UnixMilli(),
		base.Add(3 * time.Minute).UnixMilli(),
	}
	if len(got[0].Datapoints) != len(wantTS) {
		t.Fatalf("datapoints=%v, want %d points", got[0].Datapoints, len(wantTS))
	}
	// 校验顺序为 [value, ts_ms]，且缺失桶（第 1、3 个）为 null。
	for i, dp := range got[0].Datapoints {
		ts, ok := dp[1].(float64)
		if !ok || int64(ts) != wantTS[i] {
			t.Fatalf("datapoint[%d].ts=%v, want %d", i, dp[1], wantTS[i])
		}
	}
	if got[0].Datapoints[0][0] != 1.5 {
		t.Errorf("datapoint[0].value=%v, want 1.5", got[0].Datapoints[0][0])
	}
	if got[0].Datapoints[1][0] != nil {
		t.Errorf("datapoint[1].value=%v, want null (missing bucket)", got[0].Datapoints[1][0])
	}
	if got[0].Datapoints[2][0] != 2.5 {
		t.Errorf("datapoint[2].value=%v, want 2.5", got[0].Datapoints[2][0])
	}
	if got[0].Datapoints[3][0] != nil {
		t.Errorf("datapoint[3].value=%v, want null (missing bucket)", got[0].Datapoints[3][0])
	}

	// 请求确实透传到同一 service 查询路径（cluster/job/metric/interval 原样）。
	if fake.calls != 1 {
		t.Fatalf("querier calls=%d, want 1", fake.calls)
	}
	req := fake.reqs[0]
	if req.Cluster != "clusterA" || req.Job != "172.0" || req.Metric != "cpu" || req.Interval != "1m" {
		t.Errorf("querier req=%+v, want clusterA/172.0/cpu/1m", req)
	}
}

// TestGrafanaQueryRejectsNonAggregatable 未知/非可聚合 target 返回明确 400 且不触发查询。
func TestGrafanaQueryRejectsNonAggregatable(t *testing.T) {
	cfg := newGrafanaConfig()
	fake := &fakeGrafanaQuerier{}
	engine := newGrafanaEngine(t, true, GrafanaDeps{Config: cfg, Querier: fake})
	for _, metric := range []string{"name", "io_read_speed", "does_not_exist"} {
		payload, _ := json.Marshal(gin.H{
			"range":   gin.H{"from": "2026-09-17T10:00:00Z", "to": "2026-09-17T11:00:00Z"},
			"cluster": "clusterA",
			"job":     "172.0",
			"targets": []gin.H{{"target": metric}},
		})
		rec := doGrafanaJSON(engine, http.MethodPost, "/grafana/query", payload)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("metric %q: status=%d, want 400", metric, rec.Code)
		}
		var errBody map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Errorf("metric %q: error body: %v", metric, err)
		} else if errBody["error"] == "" {
			t.Errorf("metric %q: want clear error message, got %s", metric, rec.Body.String())
		}
	}
	if fake.calls != 0 {
		t.Errorf("non-aggregatable targets must not reach the query path, calls=%d", fake.calls)
	}
}

// TestGrafanaDoesNotTouchTAPRoutes 适配层不注册/不覆盖 TAP /data/timeseries。
func TestGrafanaDoesNotTouchTAPRoutes(t *testing.T) {
	cfg := newGrafanaConfig()
	t.Setenv("JOBLENS_GRAFANA_ENABLED", "true")
	engine := gin.New()
	// 模拟 TAP 端点：/data/timeseries 仍有自己的 handler。
	engine.GET("/data/timeseries", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"marker": "tap"})
	})
	RegisterGrafanaRoutes(engine.Group(""), GrafanaDeps{Config: cfg})

	rec := doGrafanaJSON(engine, http.MethodGet, "/data/timeseries?cluster=c&job=j&metric=cpu&interval=1m&from=now-1h", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("TAP /data/timeseries status=%d, want 200", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("TAP body: %v", err)
	}
	if body["marker"] != "tap" {
		t.Fatalf("TAP /data/timeseries must still resolve to TAP handler, got %s", rec.Body.String())
	}
	// 适配层自身路由仍可用，且未占用 TAP 路径。
	if rec := doGrafanaJSON(engine, http.MethodGet, "/grafana/", nil); rec.Code != http.StatusOK {
		t.Fatalf("/grafana/ status=%d, want 200", rec.Code)
	}
	if rec := doGrafanaJSON(engine, http.MethodGet, "/data/timeseries", nil); rec.Code == http.StatusNotFound {
		t.Fatal("TAP route disappeared after registering Grafana adapter")
	}
}
