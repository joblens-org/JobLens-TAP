package middleware

import (
	"log/slog"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// authSensitiveLogKeys 在通用敏感词表上补充认证回调专用参数 code/state。
// 仅对 /auth/ 路径生效，避免把业务查询里的 status_code 等字段一并脱敏。
var authSensitiveLogKeys = append(append([]string{}, sensitiveLogKeys...), "code", "state")

// Logger 请求日志中间件
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 就绪探针失败时会持续 503；详细原因由 ReadyHandler 按状态变化记录，
		// 这里跳过逐请求日志，避免探针刷屏。
		if path := c.Request.URL.Path; path == "/ready" || path == "/api/v2/joblens/ready" {
			c.Next()
			return
		}

		start := time.Now()
		// 与 VizRequestLog 使用同一套脱敏：agent/share token 位于路径首段，
		// ticket/state/token 等敏感 query 键必须替换后再写日志。
		path := RedactTokenPath(c.Request.URL.Path)
		raw := SafeQuery(c.Request.URL.RawQuery)
		if strings.HasPrefix(c.Request.URL.Path, "/auth/") {
			raw = safeQuery(c.Request.URL.RawQuery, authSensitiveLogKeys)
		}

		c.Next()

		latency := time.Since(start)
		status := c.Writer.Status()
		clientIP := c.ClientIP()
		method := c.Request.Method

		if raw != "" {
			path = path + "?" + raw
		}

		// 根据状态码设置日志级别
		attrs := []any{
			slog.Int("status", status),
			slog.Duration("latency", latency),
			slog.String("client_ip", clientIP),
			slog.String("method", method),
			slog.String("path", path),
		}

		if status >= 500 {
			if errKind, ok := c.Get("error_kind"); ok {
				attrs = append(attrs, slog.String("error_kind", errKind.(string)))
			}
			if errDetail, ok := c.Get("error_detail"); ok {
				attrs = append(attrs, slog.String("error_detail", errDetail.(string)))
			}
			slog.Error("server error", attrs...)
		} else if status >= 400 {
			slog.Warn("client error", attrs...)
		} else {
			slog.Info("request", attrs...)
		}
	}
}
