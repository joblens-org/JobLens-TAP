package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// captureLogs 将默认 slog 指向内存 TextHandler 以捕获日志输出（测试后恢复）。
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// serve 构造挂载给定中间件的引擎并执行一次请求。
func serve(t *testing.T, mw gin.HandlerFunc, register func(r *gin.Engine), method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := gin.New()
	r.Use(mw)
	register(r)
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// isHex32 校验 32 位小写 hex（crypto/rand 16 字节生成的请求 id 形态）。
func isHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func TestRedactTokenPath(t *testing.T) {
	cases := []struct {
		name string
		path string
		want string
	}{
		{"agent token 中段（契约必测用例）", "/api/v2/agent/abc123secret/collect", "/api/v2/agent/***/collect"},
		{"share 单段 token", "/api/v2/share/tok123", "/api/v2/share/***"},
		{"share 多后续段仅首段替换", "/api/v2/share/tok/a/b", "/api/v2/share/***/a/b"},
		{"agent 多后续段仅首段替换", "/api/v2/agent/tok/x/y", "/api/v2/agent/***/x/y"},
		{"空前缀段原样返回", "/api/v2/agent/", "/api/v2/agent/"},
		{"空前缀段原样返回（share）", "/api/v2/share/", "/api/v2/share/"},
		{"无尾斜杠不命中", "/api/v2/agent", "/api/v2/agent"},
		{"无尾斜杠不命中（share）", "/api/v2/share", "/api/v2/share"},
		{"普通业务路径不变", "/api/v2/joblens/query_job", "/api/v2/joblens/query_job"},
		{"其他版本前缀不变", "/api/v1/share/abc", "/api/v1/share/abc"},
		{"根路径不变", "/", "/"},
		{"空路径不变", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactTokenPath(tc.path); got != tc.want {
				t.Errorf("RedactTokenPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestSafeQuery(t *testing.T) {
	cases := []struct {
		name     string
		rawQuery string
		want     string
	}{
		{"空 query", "", ""},
		{"普通值原样", "foo=bar", "foo=bar"},
		{"token 命中", "token=abc", "token=%5BREDACTED%5D"},
		{"大小写不敏感（键大写）", "TOKEN=abc", "TOKEN=%5BREDACTED%5D"},
		{"authorization 命中（解码后判定）", "Authorization=Bearer%20xyz", "Authorization=%5BREDACTED%5D"},
		{"子串命中 user_token", "user_token=x&foo=bar", "user_token=%5BREDACTED%5D&foo=bar"},
		{"子串命中 session_id", "session_id=x", "session_id=%5BREDACTED%5D"},
		{"默认九词全量命中", "authorization=1&cookie=2&csrf=3&jwt=4&password=5&secret=6&session=7&ticket=8&token=9",
			"authorization=%5BREDACTED%5D&cookie=%5BREDACTED%5D&csrf=%5BREDACTED%5D&jwt=%5BREDACTED%5D&password=%5BREDACTED%5D&secret=%5BREDACTED%5D&session=%5BREDACTED%5D&ticket=%5BREDACTED%5D&token=%5BREDACTED%5D"},
		{"非敏感值不脱敏且顺序保留", "b=2&a=1", "b=2&a=1"},
		{"空值保留（keep_blank_values）", "a=&b=1", "a=&b=1"},
		{"加号往返", "q=hello+world", "q=hello+world"},
		{"中文值 percent 编码", "q=集群", "q=%E9%9B%86%E7%BE%A4"},
		{"超长值按字符截断", "v=" + strings.Repeat("a", 300), "v=" + strings.Repeat("a", 256) + "..."},
		{"多字节字符按 rune 不截断（300 字节但 100 字符）", "q=" + strings.Repeat("中", 100), "q=" + strings.Repeat("%E4%B8%AD", 100)},
		{"多字节字符按 rune 截断", "q=" + strings.Repeat("中", 300), "q=" + strings.Repeat("%E4%B8%AD", 256) + "..."},
		{"解码后命中（键重编码为解码形态）", "user%5Ftoken=v", "user_token=%5BREDACTED%5D"},
		{"无等号片段跳过", "a&b=1", "b=1"},
		{"连续分隔符片段跳过", "a=1&&b=2", "a=1&b=2"},
		{"首个等号后内容整体为值", "a=b=c", "a=b%3Dc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SafeQuery(tc.rawQuery); got != tc.want {
				t.Errorf("SafeQuery(%q)\n got  %q\n want %q", tc.rawQuery, got, tc.want)
			}
		})
	}
}

func TestSafeResponseMeta(t *testing.T) {
	cases := []struct {
		name        string
		body        []byte
		contentType string
		wantStatus  string
		wantMsg     string
	}{
		{"json 字符串 status + msg", []byte(`{"status":"200","msg":"ok"}`), "application/json", "200", "ok"},
		{"json 数字 status 保留原文", []byte(`{"status":200,"msg":"ok"}`), "application/json; charset=utf-8", "200", "ok"},
		{"msg 缺失回退 detail", []byte(`{"status":"J06","detail":"no record"}`), "application/json", "J06", "no record"},
		{"msg 空真值回退 detail", []byte(`{"status":"S00","msg":"","detail":"d"}`), "application/json", "S00", "d"},
		{"status 为 null 视为缺失", []byte(`{"status":null,"msg":"x"}`), "application/json", "", "x"},
		{"缺 status 仅出 msg", []byte(`{"msg":"x"}`), "application/json", "", "x"},
		{"msg 键不敏感不脱敏", []byte(`{"status":"200","msg":"token=abc"}`), "application/json", "200", "token=abc"},
		{"msg 超长截断", []byte(`{"status":"200","msg":"` + strings.Repeat("a", 300) + `"}`), "application/json", "200", strings.Repeat("a", 256) + "..."},
		{"非 JSON content-type", []byte(`{"status":"200"}`), "text/plain", "", ""},
		{"NDJSON content-type", []byte(`{"status":"200"}`), "application/x-ndjson", "", ""},
		{"content-type 大小写不敏感", []byte(`{"status":"200","msg":"ok"}`), "APPLICATION/JSON", "200", "ok"},
		{"content-type 含参数", []byte(`{"status":"200","msg":"ok"}`), "Application/JSON; charset=utf-8", "200", "ok"},
		{"畸形 JSON", []byte(`{"status":`), "application/json", "", ""},
		{"尾随内容视为非法", []byte(`{"status":"200"} x`), "application/json", "", ""},
		{"尾随右括号视为非法", []byte(`{"status":"200"}}`), "application/json", "", ""},
		{"数组非对象", []byte(`[1,2]`), "application/json", "", ""},
		{"字符串非对象", []byte(`"hi"`), "application/json", "", ""},
		{"null 非对象", []byte(`null`), "application/json", "", ""},
		{"空体", []byte(``), "application/json", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotStatus, gotMsg := SafeResponseMeta(tc.body, tc.contentType)
			if gotStatus != tc.wantStatus || gotMsg != tc.wantMsg {
				t.Errorf("SafeResponseMeta(%q, %q) = (%q, %q), want (%q, %q)",
					tc.body, tc.contentType, gotStatus, gotMsg, tc.wantStatus, tc.wantMsg)
			}
		})
	}

	t.Run("体长恰为 65536 上限可解析", func(t *testing.T) {
		prefix := []byte(`{"msg":"`)
		suffix := []byte(`"}`)
		body := append(append(prefix, bytes.Repeat([]byte("a"), maxMetaBodyBytes-len(prefix)-len(suffix))...), suffix...)
		if len(body) != maxMetaBodyBytes {
			t.Fatalf("构造体长应恰为 %d, got %d", maxMetaBodyBytes, len(body))
		}
		status, msg := SafeResponseMeta(body, "application/json")
		if status != "" || msg != strings.Repeat("a", 256)+"..." {
			t.Errorf("上限内应解析出摘要: status=%q msg(len)=%d", status, len(msg))
		}
	})

	t.Run("体长 65537 超限拒绝", func(t *testing.T) {
		prefix := []byte(`{"msg":"`)
		suffix := []byte(`"}`)
		body := append(append(prefix, bytes.Repeat([]byte("a"), maxMetaBodyBytes-len(prefix)-len(suffix)+1)...), suffix...)
		if len(body) != maxMetaBodyBytes+1 {
			t.Fatalf("构造体长应恰为 %d, got %d", maxMetaBodyBytes+1, len(body))
		}
		status, msg := SafeResponseMeta(body, "application/json")
		if status != "" || msg != "" {
			t.Errorf("超限应返回空摘要: (%q, %q)", status, msg)
		}
	})
}

func TestVizRequestLogRequestID(t *testing.T) {
	ping := func(r *gin.Engine) {
		r.GET("/ping", func(c *gin.Context) { c.Status(http.StatusOK) })
	}

	t.Run("复用非空 X-Request-Id 并回写响应头", func(t *testing.T) {
		logBuf := captureLogs(t)
		w := serve(t, VizRequestLog(), ping, http.MethodGet, "/ping", map[string]string{"X-Request-Id": "req-echo-1"})
		if got := w.Header().Get("X-Request-Id"); got != "req-echo-1" {
			t.Fatalf("响应头应回显请求 id, got %q", got)
		}
		if !strings.Contains(logBuf.String(), "request_id=req-echo-1") {
			t.Errorf("日志应含 request_id=req-echo-1:\n%s", logBuf.String())
		}
	})

	t.Run("缺失时生成 32 位 hex 并回写", func(t *testing.T) {
		logBuf := captureLogs(t)
		w := serve(t, VizRequestLog(), ping, http.MethodGet, "/ping", nil)
		id := w.Header().Get("X-Request-Id")
		if !isHex32(id) {
			t.Fatalf("应生成 32 位 hex 请求 id, got %q", id)
		}
		if !strings.Contains(logBuf.String(), "request_id="+id) {
			t.Errorf("日志应含生成的 request_id=%s:\n%s", id, logBuf.String())
		}
	})

	t.Run("空串头部等同缺失", func(t *testing.T) {
		w := serve(t, VizRequestLog(), ping, http.MethodGet, "/ping", map[string]string{"X-Request-Id": ""})
		if !isHex32(w.Header().Get("X-Request-Id")) {
			t.Fatalf("空串头部应触发生成, got %q", w.Header().Get("X-Request-Id"))
		}
	})
}

func TestVizRequestLogRedaction(t *testing.T) {
	logBuf := captureLogs(t)
	agentRoute := func(r *gin.Engine) {
		r.GET("/api/v2/agent/:token/collect", func(c *gin.Context) {
			c.String(http.StatusOK, "accepted")
		})
	}
	w := serve(t, VizRequestLog(), agentRoute, http.MethodGet,
		"/api/v2/agent/abc123secret/collect?token=supersecret&password=hunter2&job=42", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("响应应正常完成, got %d", w.Code)
	}
	log := logBuf.String()
	for _, want := range []string{
		"/api/v2/agent/***/collect",
		"token=%5BREDACTED%5D",
		"password=%5BREDACTED%5D",
		"job=42",
		"status_code=200",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("日志应包含 %q:\n%s", want, log)
		}
	}
	for _, banned := range []string{"abc123secret", "supersecret", "hunter2"} {
		if strings.Contains(log, banned) {
			t.Errorf("日志不应包含敏感值 %q:\n%s", banned, log)
		}
	}
}

func TestVizRequestLogStatusAndLevel(t *testing.T) {
	logBuf := captureLogs(t)
	notFound := func(r *gin.Engine) {
		r.GET("/missing", func(c *gin.Context) { c.Status(http.StatusNotFound) })
	}
	w := serve(t, VizRequestLog(), notFound, http.MethodGet, "/missing", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("应为 404, got %d", w.Code)
	}
	log := logBuf.String()
	if !strings.Contains(log, "status_code=404") {
		t.Errorf("日志应含 status_code=404:\n%s", log)
	}
	// 对齐 Python：HTTP ≥400 升 Warn
	if !strings.Contains(log, "level=WARN") {
		t.Errorf("404 应升为 Warn 级别:\n%s", log)
	}
}

func TestVizRequestLogJSONMeta(t *testing.T) {
	logBuf := captureLogs(t)
	route := func(r *gin.Engine) {
		r.GET("/api/v2/joblens/is_recorded", func(c *gin.Context) {
			c.JSON(http.StatusOK, map[string]any{"status": "J06", "msg": "no record for job", "data": nil})
		})
	}
	w := serve(t, VizRequestLog(), route, http.MethodGet, "/api/v2/joblens/is_recorded?job_id=1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("应为 200, got %d", w.Code)
	}
	log := logBuf.String()
	for _, want := range []string{"app_status=J06", "no record for job", "status_code=200"} {
		if !strings.Contains(log, want) {
			t.Errorf("日志应包含 %q:\n%s", want, log)
		}
	}
	// 对齐 Python：app_status 异常（非 200/S00/PluginStatus.SUCCESS）升 Warn
	if !strings.Contains(log, "level=WARN") {
		t.Errorf("J06 应升为 Warn 级别:\n%s", log)
	}
}

func TestVizRequestLogUserResolver(t *testing.T) {
	route := func(r *gin.Engine) {
		r.GET("/ping", func(c *gin.Context) { c.Status(http.StatusOK) })
	}

	t.Run("resolver 提供用户态", func(t *testing.T) {
		logBuf := captureLogs(t)
		opts := VizLogOptions{UserResolver: func(*gin.Context) (string, string, string) {
			return "passwd", "alice", "session"
		}}
		serve(t, VizRequestLogWith(opts), route, http.MethodGet, "/ping", nil)
		log := logBuf.String()
		for _, want := range []string{"auth_mode=passwd", "username=alice", "auth_state=session"} {
			if !strings.Contains(log, want) {
				t.Errorf("日志应包含 %q:\n%s", want, log)
			}
		}
	})

	t.Run("nil resolver 不记录用户态", func(t *testing.T) {
		logBuf := captureLogs(t)
		serve(t, VizRequestLog(), route, http.MethodGet, "/ping", nil)
		if strings.Contains(logBuf.String(), "auth_mode") {
			t.Errorf("未设置 resolver 时不应记录用户态:\n%s", logBuf.String())
		}
	})
}

func TestVizRequestLogSensitiveKeysOverride(t *testing.T) {
	logBuf := captureLogs(t)
	opts := VizLogOptions{SensitiveKeys: []string{"cluster"}}
	route := func(r *gin.Engine) {
		r.GET("/api/v2/joblens/query_job", func(c *gin.Context) { c.Status(http.StatusOK) })
	}
	serve(t, VizRequestLogWith(opts), route, http.MethodGet,
		"/api/v2/joblens/query_job?cluster_name=ihep&token=abc", nil)
	log := logBuf.String()
	// 覆盖词表：cluster* 命中脱敏，默认词表不再生效（token 不脱敏）
	if !strings.Contains(log, "cluster_name=%5BREDACTED%5D") {
		t.Errorf("自定义词表应命中 cluster_name:\n%s", log)
	}
	if !strings.Contains(log, "token=abc") {
		t.Errorf("覆盖后默认词表不应再生效:\n%s", log)
	}
}

func TestVizRequestLogStreaming(t *testing.T) {
	logBuf := captureLogs(t)
	lines := []string{
		"{\"type\":\"meta\",\"job\":\"123\"}\n",
		"{\"type\":\"records\",\"n\":2}\n",
		"{\"type\":\"done\"}\n",
	}
	route := func(r *gin.Engine) {
		r.GET("/api/v2/share/:token/stream", func(c *gin.Context) {
			c.Header("Content-Type", "application/x-ndjson")
			for _, line := range lines {
				if _, err := c.Writer.Write([]byte(line)); err != nil {
					t.Errorf("流式写入失败: %v", err)
					return
				}
				c.Writer.Flush()
			}
		})
	}
	w := serve(t, VizRequestLog(), route, http.MethodGet, "/api/v2/share/tok123secret/stream?fields=cpu", nil)

	// 流式响应体必须逐字节原样透传
	if got, want := w.Body.String(), strings.Join(lines, ""); got != want {
		t.Fatalf("流式响应体被破坏:\ngot  %q\nwant %q", got, want)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/x-ndjson") {
		t.Fatalf("Content-Type 应保持 NDJSON: %q", ct)
	}
	if w.Header().Get("X-Request-Id") == "" {
		t.Fatal("流式响应也应回写 x-request-id")
	}

	log := logBuf.String()
	if strings.Contains(log, "app_status") {
		t.Errorf("NDJSON 不应产生 app_status 摘要:\n%s", log)
	}
	if strings.Contains(log, "tok123secret") {
		t.Errorf("流式路径 token 未脱敏:\n%s", log)
	}
	if !strings.Contains(log, "path=/api/v2/share/***/stream") {
		t.Errorf("日志应含脱敏路径:\n%s", log)
	}
	if !strings.Contains(log, "fields=cpu") {
		t.Errorf("非敏感 query 应保留:\n%s", log)
	}
}

// profile 流只按精确路径豁免响应体捕获：前缀或子路径都不能命中，
// 否则相邻的控制端点会失去日志与摘要。
func TestIsProfileStreamPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{ProfileStreamPath, true},
		{"/api/v2/joblens/profiles/capture", true},
		{"/api/v2/joblens/profiles/capture/x", false},
		{"/api/v2/joblens/profiles", false},
		{"/api/v2/joblens/profiles/stream/x", false},
		{"/api/v2/joblens/profiles/collectors", false},
		{"/api/v2/joblens/profiles/streaming", false},
		{"/api/v2/joblens/mcp", false},
	}
	for _, tc := range cases {
		if got := IsProfileStreamPath(tc.path); got != tc.want {
			t.Errorf("IsProfileStreamPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
