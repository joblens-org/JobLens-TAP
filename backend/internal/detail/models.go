package detail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/joblens/tap/internal/collectors"
)

// RawPoint 上游原始记录（对齐 detail_models.RawPoint；extra=allow 由调用方保留）。
type RawPoint struct {
	Collector string
	Time      string
	Data      map[string]any
	Host      string
	Cluster   string
}

// ChartRequest 单张图的查询描述（v2 图级契约，对齐 detail_models.ChartRequest）。
// BucketWidthMS/TargetPoints 为指针以对齐 pydantic 的 None 语义（显式 0 与未设置必须区分）。
type ChartRequest struct {
	ChartID       string
	Outputs       map[string]string
	Metrics       []string
	From          string
	To            string
	BucketWidthMS *int
	TargetPoints  *int
	Mode          string
	// OutputOrder outputs 的键序（对齐 Python dict 插入序，json 解码时填充）；
	// 为空时按字典序兜底。帧的 output/series 顺序依赖它。
	OutputOrder []string
}

// OrderedOutputs 返回 outputs 的键序（OutputOrder 优先，空则字典序）。
func (c *ChartRequest) OrderedOutputs() []string {
	if len(c.OutputOrder) > 0 {
		return c.OutputOrder
	}
	keys := make([]string, 0, len(c.Outputs))
	for key := range c.Outputs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// DetailSelection 详情请求的选中集（对齐 detail_models.DetailSelection）。
type DetailSelection struct {
	Outputs   map[string]string
	MaxPoints *int
	Since     string
	Charts    []ChartRequest
}

var (
	outputSectionsOnce sync.Once
	outputSectionsMap  map[string]string
)

// outputSections output key -> section 的 registry 反查（对齐 detail_models._registry_output_sections）。
func outputSections() map[string]string {
	outputSectionsOnce.Do(func() {
		m := map[string]string{}
		for _, def := range collectors.Registry {
			for _, o := range def.Outputs {
				m[o.Key] = def.Section
			}
		}
		outputSectionsMap = m
	})
	return outputSectionsMap
}

// DecodeChartRequest 严格解码 ChartRequest（extra=forbid、from 别名、mode 默认 auto）。
func DecodeChartRequest(data []byte) (*ChartRequest, error) {
	var raw struct {
		ChartID       *string           `json:"chart_id"`
		Outputs       map[string]string `json:"outputs"`
		Metrics       []string          `json:"metrics"`
		From          *string           `json:"from"`
		To            *string           `json:"to"`
		BucketWidthMS *int              `json:"bucket_width_ms"`
		TargetPoints  *int              `json:"target_points"`
		Mode          *string           `json:"mode"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, &ValidationError{Kind: "json"}
	}
	if raw.ChartID == nil || raw.From == nil || raw.To == nil {
		return nil, &ValidationError{Kind: "required"}
	}
	c := &ChartRequest{
		ChartID:       *raw.ChartID,
		Outputs:       raw.Outputs,
		Metrics:       raw.Metrics,
		From:          *raw.From,
		To:            *raw.To,
		BucketWidthMS: raw.BucketWidthMS,
		TargetPoints:  raw.TargetPoints,
		Mode:          "auto",
	}
	if raw.Mode != nil {
		c.Mode = *raw.Mode
	}
	return c, nil
}

// Validate 复刻 pydantic 校验顺序与错误消息（契约 §2.4 的 ChartRequest ValueError 集合）。
func (c *ChartRequest) Validate() error {
	if c.ChartID == "" {
		return &ValidationError{Kind: "chart_id"}
	}
	if c.BucketWidthMS != nil && *c.BucketWidthMS <= 0 {
		return &ValidationError{Kind: "bucket_width_ms"}
	}
	if c.TargetPoints != nil && (*c.TargetPoints < 2 || *c.TargetPoints > 10000) {
		return &ValidationError{Kind: "target_points"}
	}
	switch c.Mode {
	case "", "raw", "bucket", "auto":
	default:
		return &ValidationError{Kind: "mode"}
	}
	if len(c.Outputs) == 0 {
		return &ValidationError{Kind: "empty_outputs"}
	}
	known := outputSections()
	for key, section := range c.Outputs {
		knownSection, knownOutput := known[key]
		if _, inFields := Fields[key]; !knownOutput || !inFields {
			return &ValidationError{Kind: fmt.Sprintf("unknown_output:%s", key)}
		}
		if section != knownSection {
			return &ValidationError{Kind: fmt.Sprintf("unknown_section:%s->%s", key, section)}
		}
	}
	start, err := Instant(c.From)
	if err != nil {
		return &ValidationError{Kind: "invalid_time_window"}
	}
	end, err := Instant(c.To)
	if err != nil {
		return &ValidationError{Kind: "invalid_time_window"}
	}
	if start >= end {
		return &ValidationError{Kind: "invalid_time_window"}
	}
	switch c.Mode {
	case "bucket":
		if c.BucketWidthMS == nil || *c.BucketWidthMS <= 0 {
			return &ValidationError{Kind: "bucket_mode_requires_positive_width"}
		}
	case "auto":
		if c.BucketWidthMS == nil || *c.BucketWidthMS <= 0 || c.TargetPoints == nil {
			return &ValidationError{Kind: "auto_mode_requires_width_and_points"}
		}
	}
	return nil
}

// instantLayouts 对齐 datetime.fromisoformat 的可接受形态：RFC3339（+08:00/Z）、
// 无冒号时区（+0800，TAP/ES 生产数据的实际形态）、空格分隔与无时区。
var instantLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05-0700",
	"2006-01-02T15:04:05.999999999-0700",
	"2006-01-02 15:04:05-0700",
	"2006-01-02 15:04:05.999999999-0700",
	"2006-01-02T15:04:05",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// Instant 解析 ISO 时间戳为 UTC epoch 秒（浮点，对齐 datetime.timestamp()）。
// 无时区输入按本地时区解释（对齐 naive datetime .timestamp() 语义）。
func Instant(timestamp string) (float64, error) {
	s := strings.TrimSpace(timestamp)
	for _, layout := range instantLayouts {
		t, err := time.ParseInLocation(layout, s, time.Local)
		if err == nil {
			return float64(t.Unix()) + float64(t.Nanosecond())/1e9, nil
		}
	}
	return 0, fmt.Errorf("invalid timestamp: %q", timestamp)
}
