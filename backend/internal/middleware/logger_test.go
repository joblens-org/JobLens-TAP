package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestLoggerRedactsTokenPathAndSensitiveQuery：通用请求日志必须复用
// RedactTokenPath/SafeQuery，不能把 agent token 或 ticket/state 写进日志。
func TestLoggerRedactsTokenPathAndSensitiveQuery(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Logger())
	engine.GET("/api/v2/agent/:token/guide", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet,
		"/api/v2/agent/secret-token-123/guide?ticket=ticket-abc&token=query-secret&foo=bar", nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	out := buf.String()
	if out == "" {
		t.Fatal("expected request log output")
	}
	if strings.Contains(out, "secret-token-123") {
		t.Fatalf("agent token leaked into log: %s", out)
	}
	if strings.Contains(out, "ticket-abc") || strings.Contains(out, "query-secret") {
		t.Fatalf("sensitive query value leaked into log: %s", out)
	}
	if !strings.Contains(out, "***") {
		t.Fatalf("token path segment not redacted: %s", out)
	}

	buf.Reset()
	authReq := httptest.NewRequest(http.MethodGet,
		"/auth/oidc/callback?code=auth-code-123&state=state-xyz", nil)
	engine.ServeHTTP(httptest.NewRecorder(), authReq)
	authOut := buf.String()
	if strings.Contains(authOut, "auth-code-123") || strings.Contains(authOut, "state-xyz") {
		t.Fatalf("auth callback code/state leaked into log: %s", authOut)
	}
}
