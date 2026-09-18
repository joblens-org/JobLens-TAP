package difftest

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// FetchResult 一次请求的原始结果。
// expect=json 时 Body 有效；expect=ndjson 时 Lines 为逐帧原始行（空行已跳过）。
type FetchResult struct {
	Status int
	Body   []byte
	Lines  [][]byte
}

// FetchCase 对 base URL 执行一个已展开占位符的用例并读取完整响应。
// ndjson 用 bufio.Scanner 逐行读取，单行上限 MaxLineBytes。
func FetchCase(ctx context.Context, client *http.Client, base string, c Case) (*FetchResult, error) {
	u := strings.TrimRight(base, "/") + c.Path
	if len(c.Query) > 0 {
		q := make(url.Values, len(c.Query))
		for k, v := range c.Query {
			q.Set(k, v)
		}
		u += "?" + q.Encode()
	}

	var body io.Reader
	if len(c.Body) > 0 {
		body = bytes.NewReader(c.Body)
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, u, body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if len(c.Body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", c.ExpectContentType())

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("do request %s %s: %w", c.Method, u, err)
	}
	defer resp.Body.Close()

	res := &FetchResult{Status: resp.StatusCode}
	if c.Expect == "ndjson" {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), MaxLineBytes)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			res.Lines = append(res.Lines, append([]byte(nil), line...))
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("scan ndjson response: %w", err)
		}
	} else {
		res.Body, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read response body: %w", err)
		}
	}
	return res, nil
}

// ExpectContentType 返回用例期望的响应 Content-Type（仅用于 Accept 头提示）。
func (c Case) ExpectContentType() string {
	if c.Expect == "ndjson" {
		return "application/x-ndjson"
	}
	return "application/json"
}

