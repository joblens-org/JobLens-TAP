// viz_log.go — viz 请求日志中间件（带 token 脱敏）。
//
// 移植自 legacy/backend/app/main.py 的 RequestLoggingMiddleware 及其脱敏 helper
// （SENSITIVE_LOG_KEYS / _redact_value / _safe_query / _safe_response_meta / _redact_token_path）。
// 与 Python 版的差异：用户态解析（main.py _request_user_state 直接耦合 auth 配置）抽象为
// 可注入的 VizLogOptions.UserResolver，由后续任务接线 internal/auth，本包不依赖 auth/store。
package middleware

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

// sensitiveLogKeys 敏感词表（对齐 main.py SENSITIVE_LOG_KEYS 全量 9 词）：
// 键名（小写化后）包含任一子串即整值脱敏。
var sensitiveLogKeys = []string{
	"authorization",
	"cookie",
	"csrf",
	"jwt",
	"password",
	"secret",
	"session",
	"ticket",
	"token",
}

// tokenPathPrefixes token 出现在 URL 路径首段的端点前缀
// （对齐 main.py _TOKEN_PATH_PREFIXES）。
var tokenPathPrefixes = []string{"/api/v2/share/", "/api/v2/agent/"}

const (
	// redactedPlaceholder 敏感值统一替换文案（对齐 Python "[REDACTED]"）。
	redactedPlaceholder = "[REDACTED]"
	// maxLogValueRunes 单值日志长度上限（按字符/rune 计，对齐 Python len(value) > 256 截断）。
	maxLogValueRunes = 256
	// maxMetaBodyBytes 响应体摘要的体长上限（对齐 Python 65536 字节）。
	maxMetaBodyBytes = 65536
)

// ProfileStreamPath 是 Spectra 侧 job 只读 profile 流入口路径。
const ProfileStreamPath = "/api/v2/joblens/profiles/stream"

// IsProfileStreamPath 报告该请求是否为 profile 订阅或限时采集路径。
// 只有这个精确路径命中：不能用 /mcp 之类的前缀一概绕过日志与写期限。
func IsProfileStreamPath(path string) bool {
	return path == ProfileStreamPath || path == "/api/v2/joblens/profiles/capture"
}

// redactValue 对单对日志键值脱敏（对齐 main.py _redact_value）：
// 键（小写化后）包含任一敏感子串 → 整值替换 [REDACTED]；
// 否则值超过 256 字符时截断为前 256 字符 + "..."。
func redactValue(key, value string, sensitiveKeys []string) string {
	lowerKey := strings.ToLower(key)
	for _, sensitive := range sensitiveKeys {
		if strings.Contains(lowerKey, strings.ToLower(sensitive)) {
			return redactedPlaceholder
		}
	}
	if utf8.RuneCountInString(value) > maxLogValueRunes {
		return string([]rune(value)[:maxLogValueRunes]) + "..."
	}
	return value
}

// RedactTokenPath 对 token 位于 URL 路径的端点做日志脱敏（token 段替换为 ***）。
// 仅 /api/v2/share/ 与 /api/v2/agent/ 前缀命中：前缀后首个路径段替换为 "***"，其余段不动；
// 前缀后为空 remainder 或未命中前缀则原样返回。仅影响日志输出，不改变实际路由。
func RedactTokenPath(path string) string {
	for _, prefix := range tokenPathPrefixes {
		if strings.HasPrefix(path, prefix) {
			remainder := path[len(prefix):]
			if remainder == "" {
				return path
			}
			segments := strings.Split(remainder, "/")
			segments[0] = "***"
			return prefix + strings.Join(segments, "/")
		}
	}
	return path
}

// SafeQuery 将原始 query 串解析-脱敏-重编码后返回（用于日志）：
// 值的键名（percent 解码后、小写化）包含任一敏感子串 → 值替换 [REDACTED]；
// 值超 256 字符截断；空片段与无 '=' 的片段跳过
// （对齐 parse_qsl(keep_blank_values=True, strict_parsing=False) 的取舍）；
// 键值判定在解码后进行（如 user%5Ftoken 命中 token）。空 query 返回空串。
func SafeQuery(rawQuery string) string {
	return safeQuery(rawQuery, sensitiveLogKeys)
}

func safeQuery(rawQuery string, sensitiveKeys []string) string {
	if rawQuery == "" {
		return ""
	}
	var sb strings.Builder
	for _, field := range strings.Split(rawQuery, "&") {
		if field == "" {
			continue // 空片段跳过
		}
		key, value, found := strings.Cut(field, "=")
		if !found {
			continue // 无 '=' 的片段跳过（对齐 strict_parsing=False）
		}
		// '+' → 空格 + percent 解码；非法转义保留原样兜底（Python 侧为 errors=replace 容错）
		if decoded, err := url.QueryUnescape(key); err == nil {
			key = decoded
		}
		if decoded, err := url.QueryUnescape(value); err == nil {
			value = decoded
		}
		value = redactValue(key, value, sensitiveKeys)
		if sb.Len() > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(url.QueryEscape(key))
		sb.WriteByte('=')
		sb.WriteString(url.QueryEscape(value))
	}
	return sb.String()
}

// SafeResponseMeta 从响应体提取日志安全的摘要（status 与 msg|detail），
// 对齐 main.py _safe_response_meta：
// 仅当 Content-Type 含 "application/json"（大小写不敏感）且体长 ≤ 65536 字节时解析；
// 体须为合法 JSON 对象；msg 取 "msg"，其缺失或为空真值时回退 "detail"；
// status/msg 均经脱敏（键 "msg" 不含敏感子串，实际仅截断生效）。
// 任何不满足（非 JSON、超长、解析失败、非对象）返回 ("","")。
func SafeResponseMeta(body []byte, contentType string) (status, msg string) {
	return safeResponseMeta(body, contentType, sensitiveLogKeys)
}

func safeResponseMeta(body []byte, contentType string, sensitiveKeys []string) (status, msg string) {
	if !strings.Contains(strings.ToLower(contentType), "application/json") || len(body) > maxMetaBodyBytes {
		return "", ""
	}
	if !json.Valid(body) {
		return "", "" // 非法 JSON（含尾随内容）直接放弃，对齐 json.loads 严格性
	}
	// UseNumber：数字保留原文（200 → "200"，对齐 Python str(int)）
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return "", ""
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return "", "" // 非对象（数组/标量/null）
	}
	// status：仅 None 缺失（Python: str(status) if status is not None）
	if rawStatus, present := obj["status"]; present && rawStatus != nil {
		status = jsonToString(rawStatus)
	}
	// msg：Python `payload.get("msg") or payload.get("detail")` 的真值回退语义
	msgVal := obj["msg"]
	if !jsonTruthy(msgVal) {
		msgVal = obj["detail"]
	}
	if msgVal != nil {
		msg = redactValue("msg", jsonToString(msgVal), sensitiveKeys)
	}
	return status, msg
}

// jsonTruthy 镜像 Python 真值语义（None/False/0/""/空列表/空字典 为假）。
func jsonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case json.Number:
		n, err := x.Float64()
		return err == nil && n != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// jsonToString 将解码后的 JSON 标量转为字符串（对齐 Python str()；
// 数字经 UseNumber 保留原文，如 200 → "200"）。
func jsonToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	case nil:
		return "None" // 调用方已过滤 nil，仅兜底对齐 str(None)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// VizLogOptions VizRequestLog 中间件选项。
type VizLogOptions struct {
	// SensitiveKeys 覆盖默认敏感词表（为零值/空时使用默认词表，
	// 默认对齐 main.py 的 SENSITIVE_LOG_KEYS）。
	SensitiveKeys []string
	// UserResolver 可选的用户态解析器（auth_mode/username/auth_state）；
	// nil 时不记录用户态（auth 耦合由后续任务接线，本包不依赖 internal/auth）。
	UserResolver func(*gin.Context) (mode, username, source string)
}

// VizRequestLog 返回默认选项的 viz 请求日志中间件（= VizRequestLogWith(VizLogOptions{})）。
func VizRequestLog() gin.HandlerFunc {
	return VizRequestLogWith(VizLogOptions{})
}

// VizRequestLogWith 返回带选项的 viz 请求日志中间件：
//
//   - x-request-id：复用请求头非空值，否则生成 16 字节 crypto/rand hex（32 位）；
//     两种情况都始终回写响应头；
//   - handler 执行后记录：request_id/method/token 脱敏 path/脱敏 query/status_code/latency，
//     捕获到 JSON 响应体摘要时附加 app_status/app_msg（SafeResponseMeta）；
//   - opts.UserResolver 非 nil 时附加 auth_mode/username/auth_state；
//   - 响应体经上限 64KiB 缓冲的 writer 包装捕获，写入完全透传、绝不阻塞
//     （NDJSON 流式响应原样透传，且因 Content-Type 非 JSON 不参与摘要）；
//   - 日志级别对齐 Python：HTTP ≥400 或 app_status ∉ {"200","S00","PluginStatus.SUCCESS"}
//     升为 Warn，否则 Info。
//
// profile 流（附件 GET）在这里整体跳过：它的 handler 必须拿到原始 writer 才能用
// http.NewResponseController 清掉服务器统一的写截止，并在 200 之前完成阻塞握手；
// 套一层捕获 writer 会同时丢掉 deadline 能力。传输事件由该 handler 自己记录。
func VizRequestLogWith(opts VizLogOptions) gin.HandlerFunc {
	sensitiveKeys := opts.SensitiveKeys
	if len(sensitiveKeys) == 0 {
		sensitiveKeys = sensitiveLogKeys
	}
	return func(c *gin.Context) {
		// 就绪探针失败时会持续返回 503；详细原因由 ReadyHandler 按状态变化记录，
		// 这里跳过逐请求日志，避免高频探针刷屏。
		if path := c.Request.URL.Path; path == "/ready" || path == "/api/v2/joblens/ready" {
			c.Next()
			return
		}
		if path := c.Request.URL.Path; IsProfileStreamPath(path) || path == "/api/v2/joblens/mcp" || path == "/api/v2/joblens/mcp-grants" {
			c.Next()
			return
		}

		start := time.Now()

		// x-request-id：非空复用（原样透传），否则生成；始终回写响应头。
		requestID := c.GetHeader("X-Request-Id")
		if requestID == "" {
			requestID = newRequestID()
		}
		c.Header("X-Request-Id", requestID)

		// 包装 writer 以捕获（上限内的）响应体用于摘要；写入行为完全透传。
		capture := &bodyCaptureWriter{ResponseWriter: c.Writer, limit: maxMetaBodyBytes}
		c.Writer = capture

		c.Next()

		status := capture.Status()
		appStatus, appMsg := safeResponseMeta(capture.buf, capture.Header().Get("Content-Type"), sensitiveKeys)

		attrs := []any{
			slog.String("request_id", requestID),
			slog.String("method", c.Request.Method),
			slog.String("path", RedactTokenPath(c.Request.URL.Path)),
			slog.String("query", safeQuery(c.Request.URL.RawQuery, sensitiveKeys)),
			slog.Int("status_code", status),
			slog.Duration("latency", time.Since(start)),
		}
		if appStatus != "" {
			attrs = append(attrs, slog.String("app_status", appStatus))
		}
		if appMsg != "" {
			attrs = append(attrs, slog.String("app_msg", appMsg))
		}
		if opts.UserResolver != nil {
			mode, username, source := opts.UserResolver(c)
			attrs = append(attrs,
				slog.String("auth_mode", mode),
				slog.String("username", username),
				slog.String("auth_state", source),
			)
		}

		if status >= 400 || (appStatus != "" && appStatus != "200" && appStatus != "S00" && appStatus != "PluginStatus.SUCCESS") {
			slog.Warn("viz request finished", attrs...)
		} else {
			slog.Info("viz request finished", attrs...)
		}
	}
}

// newRequestID 生成 32 位 hex 请求 id（crypto/rand 16 字节，对齐 uuid4().hex 长度）。
func newRequestID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败极罕见：退化为纳秒时钟 hex，尽力保证 id 非空
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

// bodyCaptureWriter 带上限缓冲的 gin ResponseWriter 包装：
// 仅缓存写入的前 limit 字节供响应体摘要使用，所有写入原样透传；
// Flush/Hijack 等流式能力经内嵌接口保持不变，绝不破坏流式响应。
type bodyCaptureWriter struct {
	gin.ResponseWriter
	buf   []byte
	limit int
}

// capture 记录写入的前 limit 字节（超出部分静默丢弃，不影响透传）。
func (w *bodyCaptureWriter) capture(p []byte) {
	if remain := w.limit - len(w.buf); remain > 0 {
		if len(p) > remain {
			p = p[:remain]
		}
		w.buf = append(w.buf, p...)
	}
}

// Write 透传写入并按上限捕获副本。
func (w *bodyCaptureWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	if n > 0 {
		w.capture(b[:n])
	}
	return n, err
}

// WriteString 透传写入并按上限捕获副本（gin 渲染路径可能走此方法）。
func (w *bodyCaptureWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	if n > 0 {
		w.capture([]byte(s[:n]))
	}
	return n, err
}
