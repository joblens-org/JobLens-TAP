package detail

import (
	"math"
	"strings"

	"github.com/joblens/tap/internal/collectors"
)

// RawParams 上游 raw 查询参数（对齐 detail_query.raw_parameters 的返回）。
type RawParams struct {
	From       string
	To         string
	Collector  string
	Fields     string
	MaxRecords int
}

// RawParameters 构造上游分支查询参数：lookback 下调 from、collector 反查、
// `data.` 前缀字段并集（排序）。
func RawParameters(outputs map[string]string, from, to, since string, lookbackSeconds, detailRecords int) (*RawParams, error) {
	if len(outputs) == 0 {
		return nil, &SelectionError{Outputs: nil}
	}
	unknown := false
	outputNames := make([]string, 0, len(outputs))
	for output := range outputs {
		outputNames = append(outputNames, output)
		if _, ok := Fields[output]; !ok {
			unknown = true
		}
	}
	if unknown {
		return nil, &SelectionError{Outputs: outputNames}
	}
	start, err := Instant(from)
	if err != nil {
		return nil, err
	}
	end, err := Instant(to)
	if err != nil {
		return nil, err
	}
	lower := start
	if since != "" {
		sinceEpoch, err := Instant(since)
		if err != nil {
			return nil, err
		}
		lower = math.Max(start, sinceEpoch-float64(lookbackSeconds))
	}
	collectorNames := []string{}
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		for _, out := range def.Outputs {
			if _, selected := outputs[out.Key]; selected {
				collectorNames = append(collectorNames, id)
				break
			}
		}
	}
	fieldSet := map[string]bool{}
	for output := range outputs {
		for _, field := range Fields[output] {
			fieldSet["data."+field] = true
		}
	}
	return &RawParams{
		From:       isoFormatUTC(lower),
		To:         isoFormatUTC(end),
		Collector:  strings.Join(collectorNames, ","),
		Fields:     strings.Join(sortedKeysBool(fieldSet), ","),
		MaxRecords: detailRecords,
	}, nil
}
