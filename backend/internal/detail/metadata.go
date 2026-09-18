package detail

import "strings"

// MetadataInput detail_metadata 的输入（对齐 StreamClient/StreamQuery 的消费子集）。
type MetadataInput struct {
	Cluster      string
	Params       map[string]string
	Selection    DetailSelection
	ScalarSource string // "raw" | "timeseries"
}

// DetailMetadata 构造 meta 帧数据（对齐 detail_metadata.detail_metadata）。
// 键序与 Python 插入序可能不同（Go map），归一化对拍不受影响。
func DetailMetadata(in MetadataInput) map[string]any {
	from := in.Params["from"]
	if in.Selection.Since != "" {
		from = in.Selection.Since
	}
	sources := map[string]any{}
	for output := range in.Selection.Outputs {
		scalar := output == "job_cpu" || output == "job_mem"
		aggregated := scalar && in.Selection.MaxPoints != nil
		source := "raw"
		if aggregated {
			if in.ScalarSource == "raw" {
				source = "bounded_raw"
			} else {
				source = "timeseries"
			}
		}
		zeroPolicy := "collector_native"
		switch {
		case source == "timeseries":
			zeroPolicy = "reject_ambiguous_zero"
		case scalar:
			zeroPolicy = "preserve_observed_skip_missing"
		}
		sources[output] = map[string]any{"source": source, "zero_policy": zeroPolicy}
	}
	return map[string]any{
		"protocol_version": ProtocolVersion,
		"from":             from,
		"to":               in.Params["to"],
		"query_clusters":   strings.Split(in.Cluster, ","),
		"identity_schema":  []any{"collector", "cluster", "host"},
		"cluster_identity": "authorized_query_cluster_including_tag",
		"snapshot_atomic":  false,
		"snapshot_scope":   "per_branch_query_only",
		"sources":          sources,
		"scalar_source":    in.ScalarSource,
		"zero_policy":      "per_output_sources",
		"histogram_mode":   "cumulative",
		MetaBucketWidthMS:  sharedBucketWidth(in.Selection),
		MetaTargetPoints:   intOrNil(in.Selection.MaxPoints),
	}
}

// sharedBucketWidth 各图桶宽一致时返回公共值，否则 nil（对齐 _shared_bucket_width）。
func sharedBucketWidth(sel DetailSelection) any {
	widths := map[int]bool{}
	for _, chart := range sel.Charts {
		if chart.BucketWidthMS != nil {
			widths[*chart.BucketWidthMS] = true
		}
	}
	if len(sel.Charts) == 0 || len(widths) != 1 {
		return nil
	}
	for w := range widths {
		return w
	}
	return nil
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
