package service

import (
	"testing"
	"time"

	"github.com/joblens/tap/internal/model"
)

func TestBuildDualAggTimeSeriesQueryCarriesMinAndMax(t *testing.T) {
	qsvc, _ := newQueryServiceForTest(t, "http://127.0.0.1:1")
	req := &model.TimeSeriesRequest{
		Cluster: "c1", Job: "73992885.0", Interval: "60000ms", Agg: "min", By: "host",
		From: "2026-01-01T00:00:00Z", To: "2026-01-01T01:00:00Z",
	}
	from, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-01-01T01:00:00Z")
	query := qsvc.BuildDualAggTimeSeriesQuery(req, from, to, []string{"cpu"}, "cpumem", "c1", "", nil)

	aggs := query["aggs"].(map[string]any)
	group := aggs["group_by_host"].(map[string]any)
	timeseries := group["aggs"].(map[string]any)["timeseries"].(map[string]any)
	metricAggs := timeseries["aggs"].(map[string]any)
	if _, ok := metricAggs["min_cpu"]; !ok {
		t.Fatalf("min_cpu missing: %v", metricAggs)
	}
	if _, ok := metricAggs["max_cpu"]; !ok {
		t.Fatalf("max_cpu missing: %v", metricAggs)
	}
	if _, ok := timeseries["date_histogram"]; !ok {
		t.Fatal("date_histogram missing (single query must share one histogram)")
	}
	if size := query["size"]; size != 0 {
		t.Fatalf("size=%v, want 0", size)
	}
}

func TestParseDualAggPointsFlatAndNested(t *testing.T) {
	flat := map[string]any{
		"group_by_host": map[string]any{
			"buckets": []any{
				map[string]any{
					"key": "h1",
					"timeseries": map[string]any{
						"buckets": []any{
							map[string]any{
								"key_as_string": "2026-01-01T00:00:00.000Z",
								"min_cpu":       map[string]any{"value": 1.0},
								"max_cpu":       map[string]any{"value": 5.0},
							},
						},
					},
				},
			},
		},
	}
	points := ParseDualAggPoints(flat, []string{"cpu"}, "host")
	if len(points) != 1 {
		t.Fatalf("points=%d, want 1", len(points))
	}
	point := points[0]
	if point.Metric != "cpu" || point.Label != "h1" || point.Timestamp != "2026-01-01T00:00:00.000Z" {
		t.Fatalf("point=%+v", point)
	}
	if point.Min == nil || *point.Min != 1.0 || point.Max == nil || *point.Max != 5.0 {
		t.Fatalf("min/max=%v/%v", point.Min, point.Max)
	}

	nested := map[string]any{
		"group_by_host": map[string]any{
			"buckets": []any{
				map[string]any{
					"key": "h2",
					"timeseries": map[string]any{
						"buckets": []any{
							map[string]any{
								"key":     float64(1767225600000),
								"min_cpu": map[string]any{"metric": map[string]any{"value": 2.0}},
								"max_cpu": map[string]any{"metric": map[string]any{"value": 3.0}},
							},
						},
					},
				},
			},
		},
	}
	points = ParseDualAggPoints(nested, []string{"cpu"}, "host")
	if len(points) != 1 || points[0].Timestamp == "" {
		t.Fatalf("nested points=%+v", points)
	}
	if points[0].Min == nil || *points[0].Min != 2.0 {
		t.Fatalf("nested min=%v", points[0].Min)
	}
}
