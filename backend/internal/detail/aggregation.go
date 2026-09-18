package detail

import (
	"context"
	"encoding/json"
	"strings"
)

// SelectedDetailStreamInput 多 cluster 详情聚合输入（对齐 selected_detail_stream）。
type SelectedDetailStreamInput struct {
	Clusters        []string // identity.cluster 按逗号切分
	Selection       DetailSelection
	Params          map[string]string
	ScalarSource    string
	LookbackSeconds int
	Pipeline        PipelineConfig
	Outbound        *OutboundBudget
	// NewUpstream 为每个 cluster 构造上游流（cluster 参数已覆盖）。
	NewUpstream func(cluster string) RecordStream
}

// SelectedDetailStream 逐 cluster 拉取详情流并透传帧；done 重新汇总
// （returned 求和、complete 取与、covered_until 取最早、snapshot 语义覆盖）。
func SelectedDetailStream(ctx context.Context, in SelectedDetailStreamInput, emit func([]byte) error) error {
	mt := func(chunk []byte) error {
		if in.Outbound == nil {
			return emit(chunk)
		}
		accepted, err := in.Outbound.Accept(chunk)
		if err != nil {
			return err
		}
		return emit(accepted)
	}
	meta := DetailMetadata(MetadataInput{
		Cluster:      strings.Join(in.Clusters, ","),
		Params:       in.Params,
		Selection:    in.Selection,
		ScalarSource: in.ScalarSource,
	})
	if err := mt(line("meta", meta)); err != nil {
		return err
	}

	returned := 0
	complete := true
	var final map[string]any
	covered := []string{}
	for _, cluster := range in.Clusters {
		upstream := in.NewUpstream(cluster)
		branchInput := DetailStreamInput{
			Charts:          in.Selection.Charts,
			Outputs:         in.Selection.Outputs,
			MaxPoints:       in.Selection.MaxPoints,
			Since:           in.Selection.Since,
			Cluster:         cluster,
			From:            in.Params["from"],
			To:              in.Params["to"],
			ScalarSource:    in.ScalarSource,
			LookbackSeconds: in.LookbackSeconds,
			Pipeline:        in.Pipeline,
		}
		innerErr := DetailStream(ctx, upstream, branchInput, func(chunk []byte) error {
			kind := frameType(chunk)
			if kind == "done" {
				data := map[string]any{}
				if err := unmarshalFrameData(chunk, &data); err != nil {
					return err
				}
				final = data
				if count, ok := data["returned"].(float64); ok {
					returned += int(count)
				}
				branchComplete, _ := data["complete"].(bool)
				branchTruncated, _ := data["truncated"].(bool)
				complete = complete && branchComplete && !branchTruncated
				if coveredUntil, ok := data["covered_until"].(string); ok && complete {
					covered = append(covered, coveredUntil)
				}
				return nil
			}
			if kind == "meta" {
				return nil
			}
			return mt(chunk)
		})
		if innerErr != nil {
			return innerErr
		}
	}
	if final == nil {
		final = map[string]any{}
	}
	final["returned"] = returned
	final["complete"] = complete
	final["truncated"] = !complete
	final["snapshot_atomic"] = false
	final["snapshot_scope"] = "per_branch_query_only"
	if complete {
		final["stop_reason"] = "exhausted"
	} else {
		final["stop_reason"] = "upstream_partial"
	}
	delete(final, "covered_until")
	if complete {
		fallback := in.Params["to"]
		best := fallback
		bestEpoch, err := Instant(fallback)
		if err != nil {
			return err
		}
		for _, stamp := range covered {
			epoch, err := Instant(stamp)
			if err != nil {
				return err
			}
			if epoch <= bestEpoch {
				bestEpoch = epoch
				best = stamp
			}
		}
		final["covered_until"] = best
	}
	return mt(line("done", final))
}

// frameType 读取 NDJSON 帧的 type 字段。
func frameType(chunk []byte) string {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(chunk, &header); err != nil {
		return ""
	}
	return header.Type
}

func unmarshalFrameData(chunk []byte, target *map[string]any) error {
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(chunk, &envelope); err != nil {
		return err
	}
	if envelope.Data != nil {
		*target = envelope.Data
	}
	return nil
}
