package detail

import "testing"

func metadataFor(outputs map[string]string, maxPoints *int, scalarSource string, charts []ChartRequest) map[string]any {
	return DetailMetadata(MetadataInput{
		Clusters:     []string{"c1", "c2"},
		Params:       map[string]string{"from": "2026-01-01T00:00:00+00:00", "to": "2026-01-01T00:01:00+00:00"},
		Selection:    DetailSelection{Outputs: outputs, MaxPoints: maxPoints, Charts: charts},
		ScalarSource: scalarSource,
	})
}

func TestDetailMetadataCarriesRequestDerivedFields(t *testing.T) {
	meta := metadataFor(map[string]string{"job_cpu": "resources"}, intp(779), "raw", nil)
	if meta["protocol_version"] != ProtocolVersion {
		t.Fatalf("protocol_version=%v", meta["protocol_version"])
	}
	if meta[MetaTargetPoints] != 779 {
		t.Fatalf("target_points=%v", meta[MetaTargetPoints])
	}
	if v, ok := meta[MetaBucketWidthMS]; !ok || v != nil {
		t.Fatalf("bucket_width_ms=%v (want nil placeholder)", v)
	}
	if _, ok := meta[MetaRepresentation]; ok {
		t.Fatal("representation must not be emitted at meta time")
	}
	if _, ok := meta[MetaTailIncomplete]; ok {
		t.Fatal("tail_incomplete must not be emitted at meta time")
	}
	if _, ok := meta[MetaChartID]; ok {
		t.Fatal("chart_id must not be emitted at meta time")
	}
	if _, ok := meta["iops_without_predecessor"]; ok {
		t.Fatal("retired key must not be emitted")
	}
	for _, key := range []string{
		"from", "to", "query_clusters", "identity_schema", "cluster_identity",
		"snapshot_atomic", "snapshot_scope", "sources", "scalar_source",
		"zero_policy", "histogram_mode",
	} {
		if _, ok := meta[key]; !ok {
			t.Fatalf("missing v1 required key %s", key)
		}
	}
	sources := meta["sources"].(map[string]any)
	src := sources["job_cpu"].(map[string]any)
	if src["source"] != "bounded_raw" || src["zero_policy"] != "preserve_observed_skip_missing" {
		t.Fatalf("sources[job_cpu]=%v", src)
	}
	if meta["zero_policy"] != "per_output_sources" || meta["histogram_mode"] != "cumulative" {
		t.Fatalf("zero_policy=%v histogram_mode=%v", meta["zero_policy"], meta["histogram_mode"])
	}
	clusters := meta["query_clusters"].([]string)
	if len(clusters) != 2 || clusters[0] != "c1" || clusters[1] != "c2" {
		t.Fatalf("query_clusters=%v", clusters)
	}
}

func TestDetailMetadataWithoutMaxPointsEmitsNilAndRawSource(t *testing.T) {
	meta := metadataFor(map[string]string{"job_cpu": "resources"}, nil, "raw", nil)
	if v := meta[MetaTargetPoints]; v != nil {
		t.Fatalf("target_points=%v, want nil", v)
	}
	src := meta["sources"].(map[string]any)["job_cpu"].(map[string]any)
	if src["source"] != "raw" {
		t.Fatalf("source=%v, want raw (max_points absent)", src["source"])
	}
}

func TestDetailMetadataTimeseriesSourcePolicy(t *testing.T) {
	meta := metadataFor(map[string]string{"job_cpu": "resources", "job_io": "fileio"}, intp(100), "timeseries", nil)
	sources := meta["sources"].(map[string]any)
	scalar := sources["job_cpu"].(map[string]any)
	if scalar["source"] != "timeseries" || scalar["zero_policy"] != "reject_ambiguous_zero" {
		t.Fatalf("scalar=%v", scalar)
	}
	io := sources["job_io"].(map[string]any)
	if io["source"] != "raw" || io["zero_policy"] != "collector_native" {
		t.Fatalf("io=%v", io)
	}
}

func TestSharedBucketWidth(t *testing.T) {
	width := 1000
	charts := []ChartRequest{{BucketWidthMS: &width}}
	if got := sharedBucketWidth(DetailSelection{Charts: charts}); got != 1000 {
		t.Fatalf("shared width=%v, want 1000", got)
	}
	other := 2000
	mixed := []ChartRequest{{BucketWidthMS: &width}, {BucketWidthMS: &other}}
	if got := sharedBucketWidth(DetailSelection{Charts: mixed}); got != nil {
		t.Fatalf("mixed width=%v, want nil", got)
	}
	if got := sharedBucketWidth(DetailSelection{}); got != nil {
		t.Fatalf("empty charts=%v, want nil", got)
	}
}
