// Package difftest 实现 JobLens 后端合并 Phase 0 的双跑对拍：
// 同一请求分别打到 baseline（Python 后端）与 target（Go 单体），
// 对 HTTP 响应做归一化（JSON 递归键排序 + 白名单剔除，NDJSON 逐帧同规则）
// 后比对，输出逐用例报告。仅依赖标准库。
package difftest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// DefaultWhitelist 默认回归白名单：这些字段的值在两次运行间天然漂移
// （自增 id、分页 cursor、耗时、时间戳），比对前直接剔除。
var DefaultWhitelist = []string{"id", "cursor", "duration_ms", "timestamp"}

// MaxLineBytes NDJSON 单行上限（8MiB），防止异常超长帧撑爆内存。
const MaxLineBytes = 8 << 20

// BuildWhitelist 合并默认白名单与用例级扩展白名单，返回去重集合。
func BuildWhitelist(extra []string) map[string]struct{} {
	wl := make(map[string]struct{}, len(DefaultWhitelist)+len(extra))
	for _, k := range DefaultWhitelist {
		wl[k] = struct{}{}
	}
	for _, k := range extra {
		if k = strings.TrimSpace(k); k != "" {
			wl[k] = struct{}{}
		}
	}
	return wl
}

// NormalizeValue 递归剔除白名单键。键序归一化由两层保证：
//  1. encoding/json 对 map 的 Marshal 输出本身按键排序；
//  2. 比较阶段（CompareValues）按排序后的键序列遍历。
func NormalizeValue(v any, wl map[string]struct{}) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			if _, drop := wl[k]; drop {
				continue
			}
			m[k] = NormalizeValue(val, wl)
		}
		return m
	case []any:
		arr := make([]any, len(t))
		for i, e := range t {
			arr[i] = NormalizeValue(e, wl)
		}
		return arr
	default:
		return t
	}
}

// NormalizeJSON 解析单个 JSON 文档（expect=json 的响应体），
// 返回恰好一帧的归一化结果。
func NormalizeJSON(body []byte, wl map[string]struct{}) ([]any, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	return []any{NormalizeValue(v, wl)}, nil
}

// ScanNDJSON 逐行读取 NDJSON 流并逐帧归一化：
// 跳过空行；单行超过 MaxLineBytes 时报错（bufio.ErrTooLong）。
func ScanNDJSON(r io.Reader, wl map[string]struct{}) ([]any, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), MaxLineBytes)
	var frames []any
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var v any
		if err := json.Unmarshal(line, &v); err != nil {
			return nil, fmt.Errorf("ndjson line %d: invalid JSON: %w", lineNo, err)
		}
		frames = append(frames, NormalizeValue(v, wl))
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("ndjson scan: %w", err)
	}
	return frames, nil
}
