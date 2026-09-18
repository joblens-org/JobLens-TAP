package difftest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// SummaryText 生成人类可读的逐用例摘要（CLI stdout 用）。
func SummaryText(rep Report) string {
	var b strings.Builder
	for _, c := range rep.Cases {
		fmt.Fprintf(&b, "[%-5s] %-32s face=%-11s", strings.ToUpper(c.Status), c.Name, c.Face)
		switch c.Status {
		case StatusSkip:
			fmt.Fprintf(&b, " %s", c.SkipReason)
		case StatusError:
			fmt.Fprintf(&b, " %s", c.Error)
		case StatusFail:
			if c.FirstDiff != nil {
				fmt.Fprintf(&b, " first_diff=%s baseline=%s target=%s",
					c.FirstDiff.Path, truncate(c.FirstDiff.Baseline, 80), truncate(c.FirstDiff.Target, 80))
			}
		default:
			fmt.Fprintf(&b, " %d/%d frames=%d/%d", c.BaselineStatus, c.TargetStatus, c.FramesBaseline, c.FramesTarget)
		}
		fmt.Fprintf(&b, " (%dms)\n", c.DurationMS)
	}
	s := rep.Summary
	fmt.Fprintf(&b, "\nsummary: total=%d pass=%d fail=%d skip=%d error=%d\n",
		s.Total, s.Pass, s.Fail, s.Skip, s.Error)
	return b.String()
}

// WriteReport 将报告序列化为缩进 JSON 写入 w。
func WriteReport(w io.Writer, rep Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// WriteReportFile 将报告写入路径 path（覆盖，0644）。
func WriteReportFile(path string, rep Report) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create report file: %w", err)
	}
	defer f.Close()
	return WriteReport(f, rep)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
