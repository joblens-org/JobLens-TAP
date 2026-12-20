package difftest

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Case 对拍用例，对应 tools/difftest/cases.json 中的一项。
// 占位符（{token}/{job}/{cluster} 等）可出现在 path、query 值、body 中，
// 由 CLI/env 提供的变量表展开；缺失时该用例在 Run 阶段标 skip。
type Case struct {
	Name           string            `json:"name"`
	Face           string            `json:"face"`                      // frontend | agent | thirdparty
	Method         string            `json:"method"`                    // GET | POST，空默认 GET
	Path           string            `json:"path"`                      // 以 / 开头，可含占位符
	Query          map[string]string `json:"query,omitempty"`           // 值可含占位符
	Body           json.RawMessage   `json:"body,omitempty"`            // POST JSON 体，可含占位符
	Expect         string            `json:"expect"`                    // "json" | "ndjson"
	ExtraWhitelist []string          `json:"extra_whitelist,omitempty"` // 用例级白名单扩展
	SortArrays     []string          `json:"sort_arrays,omitempty"`     // 路径级数组排序（点分对象路径，如 "data.collectors"），默认严格保序
}

// placeholderRe 匹配 {word} 形式的占位符；JSON 文本中不会出现裸 {word}，无冲突。
var placeholderRe = regexp.MustCompile(`\{[a-zA-Z_][a-zA-Z0-9_]*\}`)

// LoadCases 从 JSON 文件加载用例列表并做基础校验
// （name 必填且唯一、path 以 / 开头、expect ∈ {json, ndjson}）。
func LoadCases(path string) ([]Case, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read cases file: %w", err)
	}
	var cases []Case
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse cases file %s: %w", path, err)
	}
	seen := make(map[string]struct{}, len(cases))
	for i := range cases {
		c := &cases[i]
		if strings.TrimSpace(c.Name) == "" {
			return nil, fmt.Errorf("case #%d: name is required", i)
		}
		if _, dup := seen[c.Name]; dup {
			return nil, fmt.Errorf("case %q: duplicate name", c.Name)
		}
		seen[c.Name] = struct{}{}
		if !strings.HasPrefix(c.Path, "/") {
			return nil, fmt.Errorf("case %q: path must start with '/', got %q", c.Name, c.Path)
		}
		if c.Expect == "" {
			c.Expect = "json"
		}
		if c.Expect != "json" && c.Expect != "ndjson" {
			return nil, fmt.Errorf("case %q: expect must be \"json\" or \"ndjson\", got %q", c.Name, c.Expect)
		}
		if c.Method == "" {
			c.Method = "GET"
		}
		c.Method = strings.ToUpper(c.Method)
		if c.Method != "GET" && c.Method != "POST" {
			return nil, fmt.Errorf("case %q: unsupported method %q (only GET/POST)", c.Name, c.Method)
		}
	}
	return cases, nil
}

// expandString 展开字符串中的全部占位符。
// 发现 vars 中不存在的占位符时返回缺失的占位符名（调用方据此标 skip）。
func expandString(s string, vars map[string]string) (string, string) {
	var missing string
	expanded := placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		key := m[1 : len(m)-1]
		if v, ok := vars[key]; ok && v != "" {
			return v
		}
		if missing == "" {
			missing = m
		}
		return m
	})
	return expanded, missing
}

// Expand 返回占位符全部展开后的用例副本。
// 任一字段存在缺失占位符时 ok=false（用例应标 skip），missing 为首个缺失占位符。
func (c Case) Expand(vars map[string]string) (out Case, ok bool, missing string) {
	out = c
	if out.Path, missing = expandString(out.Path, vars); missing != "" {
		return out, false, missing
	}
	// 深拷贝 query，避免展开写回污染原用例（Run 可能重复使用同一 Case）
	if len(out.Query) > 0 {
		q := make(map[string]string, len(out.Query))
		for k, v := range out.Query {
			ev, m := expandString(v, vars)
			if m != "" {
				return out, false, m
			}
			q[k] = ev
		}
		out.Query = q
	}
	if len(out.Body) > 0 {
		eb, m := expandString(string(out.Body), vars)
		if m != "" {
			return out, false, m
		}
		out.Body = json.RawMessage(eb)
	}
	return out, true, ""
}
