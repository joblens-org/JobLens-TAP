package detail

import "testing"

func TestProtocolVersionPinnedToV2AndEnumFrozen(t *testing.T) {
	if ProtocolVersion != 2 {
		t.Fatalf("PROTOCOL_VERSION=%d, want 2", ProtocolVersion)
	}
	want := []string{"min", "max", "raw"}
	if len(AggregationValues) != len(want) {
		t.Fatalf("aggregation enum size=%d, want %d", len(AggregationValues), len(want))
	}
	for i, v := range want {
		if AggregationValues[i] != v {
			t.Fatalf("aggregation[%d]=%q, want %q", i, AggregationValues[i], v)
		}
	}
}

func TestMetaFieldNameConstants(t *testing.T) {
	pairs := map[string]string{
		MetaRepresentation: "representation",
		MetaBucketWidthMS:  "bucket_width_ms",
		MetaTargetPoints:   "target_points",
		MetaTailIncomplete: "tail_incomplete",
		MetaChartID:        "chart_id",
	}
	for got, want := range pairs {
		if got != want {
			t.Fatalf("meta field constant=%q, want %q", got, want)
		}
	}
}
