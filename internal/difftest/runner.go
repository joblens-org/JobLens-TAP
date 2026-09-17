package difftest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// 用例执行状态
const (
	StatusPass  = "pass"
	StatusFail  = "fail"
	StatusSkip  = "skip"
	StatusError = "error"
)

// Options 一次对拍运行的全局参数。
type Options struct {
	Baseline string            // Python 基线地址（必填）
	Target   string            // Go 目标地址；空则取 Baseline（Phase 0 自检）
	Client   *http.Client      // 空则用默认无超时 client（超时由每请求 ctx 控制）
	Vars     map[string]string // 占位符变量表（token/job/cluster/...）
	Timeout  time.Duration     // 单请求超时；0 取 60s
}

// CaseResult 单用例结果，即报告 cases 数组的一项。
type CaseResult struct {
	Name           string `json:"name"`
	Face           string `json:"face"`
	Status         string `json:"status"` // pass|fail|skip|error
	SkipReason     string `json:"skip_reason,omitempty"`
	Error          string `json:"error,omitempty"`
	BaselineStatus int    `json:"baseline_status"`
	TargetStatus   int    `json:"target_status"`
	FirstDiff      *Diff  `json:"first_diff"`
	FramesBaseline int    `json:"frames_baseline"`
	FramesTarget   int    `json:"frames_target"`
	DurationMS     int64  `json:"duration_ms"`
}

// Summary 汇总计数。Skip 单独统计，不阻断退出码。
type Summary struct {
	Total int `json:"total"`
	Pass  int `json:"pass"`
	Fail  int `json:"fail"`
	Skip  int `json:"skip"`
	Error int `json:"error"`
}

// Report 对拍整体报告，序列化为 -out 指定的 report.json。
type Report struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Baseline    string       `json:"baseline"`
	Target      string       `json:"target"`
	Summary     Summary      `json:"summary"`
	Cases       []CaseResult `json:"cases"`
}

// HasBlocking 报告中是否存在 fail/error（决定退出码 1）。
func (r Report) HasBlocking() bool {
	return r.Summary.Fail > 0 || r.Summary.Error > 0
}

// Run 顺序执行全部用例（避免对被测端并发压力）并生成报告。
func Run(cases []Case, opt Options) Report {
	target := opt.Target
	if target == "" {
		target = opt.Baseline
	}
	client := opt.Client
	if client == nil {
		client = &http.Client{}
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}

	rep := Report{
		GeneratedAt: time.Now().UTC(),
		Baseline:    opt.Baseline,
		Target:      target,
		Cases:       make([]CaseResult, 0, len(cases)),
	}

	for _, c := range cases {
		rep.Cases = append(rep.Cases, runOne(client, opt.Baseline, target, c, opt.Vars, timeout))
	}
	for _, cr := range rep.Cases {
		rep.Summary.Total++
		switch cr.Status {
		case StatusPass:
			rep.Summary.Pass++
		case StatusFail:
			rep.Summary.Fail++
		case StatusSkip:
			rep.Summary.Skip++
		case StatusError:
			rep.Summary.Error++
		}
	}
	return rep
}

// runOne 执行单个用例：占位符展开 → 双侧请求 → 归一化 → 比对。
func runOne(client *http.Client, baseline, target string, c Case, vars map[string]string, timeout time.Duration) CaseResult {
	res := CaseResult{Name: c.Name, Face: c.Face}
	start := time.Now()
	defer func() { res.DurationMS = time.Since(start).Milliseconds() }()

	expanded, ok, missing := c.Expand(vars)
	if !ok {
		res.Status = StatusSkip
		res.SkipReason = fmt.Sprintf("missing placeholder %s (provide via flag/env)", missing)
		return res
	}

	wl := BuildWhitelist(expanded.ExtraWhitelist)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	fb, err := FetchCase(ctx, client, baseline, expanded)
	if err != nil {
		res.Status = StatusError
		res.Error = "baseline: " + err.Error()
		return res
	}
	res.BaselineStatus = fb.Status
	ft, err := FetchCase(ctx, client, target, expanded)
	if err != nil {
		res.Status = StatusError
		res.Error = "target: " + err.Error()
		return res
	}
	res.TargetStatus = ft.Status

	fbFrames, err := normalizeFetch(expanded, fb, wl)
	if err != nil {
		res.Status = StatusError
		res.Error = "baseline: " + err.Error()
		return res
	}
	ftFrames, err := normalizeFetch(expanded, ft, wl)
	if err != nil {
		res.Status = StatusError
		res.Error = "target: " + err.Error()
		return res
	}
	res.FramesBaseline = len(fbFrames)
	res.FramesTarget = len(ftFrames)

	if fb.Status != ft.Status {
		res.Status = StatusFail
		res.FirstDiff = &Diff{
			Path:     "http_status",
			Baseline: fmt.Sprintf("%d", fb.Status),
			Target:   fmt.Sprintf("%d", ft.Status),
		}
		return res
	}

	if d := CompareFrames(fbFrames, ftFrames); d != nil {
		res.Status = StatusFail
		res.FirstDiff = d
		return res
	}
	res.Status = StatusPass
	return res
}

// normalizeFetch 按用例期望类型把原始响应归一化为帧序列，
// 再对每帧应用 sort_arrays 声明的路径级数组排序（在白名单剔除之后，排序键不含漂移字段）。
func normalizeFetch(c Case, f *FetchResult, wl map[string]struct{}) ([]any, error) {
	var frames []any
	if c.Expect == "ndjson" {
		for i, line := range f.Lines {
			var v any
			if err := json.Unmarshal(line, &v); err != nil {
				return nil, fmt.Errorf("ndjson frame %d: %w", i, err)
			}
			frames = append(frames, NormalizeValue(v, wl))
		}
	} else {
		norm, err := NormalizeJSON(f.Body, wl)
		if err != nil {
			return nil, err
		}
		frames = norm
	}
	for i := range frames {
		ApplySortPaths(frames[i], c.SortArrays)
	}
	return frames, nil
}
