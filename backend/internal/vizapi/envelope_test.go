package vizapi

import (
	"encoding/json"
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

// performRoute 用给定 handler 注册路由并执行一次 GET 请求。
func performRoute(t *testing.T, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	r := gin.New()
	r.GET("/x", handler)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	return w
}

// decodeEnvelope 将响应体解析为 map。
func decodeEnvelope(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应体不是 JSON 对象: %v\nbody: %s", err, w.Body.String())
	}
	return env
}

func TestOK(t *testing.T) {
	t.Run("nil meta 落为空对象", func(t *testing.T) {
		env := OK(nil, nil)
		if len(env) != 2 {
			t.Fatalf("信封应只有 data/meta 两键, got %d: %v", len(env), env)
		}
		data, ok := env["data"]
		if !ok || data != nil {
			t.Fatalf("data 应为 nil: %v", env)
		}
		meta, ok := env["meta"].(map[string]any)
		if !ok || meta == nil || len(meta) != 0 {
			t.Fatalf("meta 应为非 nil 空对象: %v", env["meta"])
		}
	})

	t.Run("透传 data 与 meta", func(t *testing.T) {
		env := OK([]int{1, 2}, map[string]any{"pagination": map[string]any{"total": 3}})
		data, ok := env["data"].([]int)
		if !ok || len(data) != 2 {
			t.Fatalf("data 应原样透传: %v", env["data"])
		}
		meta, ok := env["meta"].(map[string]any)
		if !ok {
			t.Fatalf("meta 应为 map: %v", env["meta"])
		}
		pagination, ok := meta["pagination"].(map[string]any)
		if !ok || pagination["total"] != 3 {
			t.Fatalf("meta 内容应原样透传: %v", meta)
		}
	})

	t.Run("不含 error 键", func(t *testing.T) {
		b, err := json.Marshal(OK(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "error") {
			t.Fatalf("ok 信封不应含 error 键: %s", b)
		}
	})
}

func TestBiz(t *testing.T) {
	t.Run("meta 合并保留调用方键且 code 覆盖", func(t *testing.T) {
		caller := map[string]any{"pagination": "p1", "code": "OLD"}
		env := Biz("d", "J06", caller)
		meta, ok := env["meta"].(map[string]any)
		if !ok {
			t.Fatalf("meta 应为 map: %v", env["meta"])
		}
		if meta["code"] != "J06" {
			t.Fatalf("code 应为新值 J06: %v", meta)
		}
		if meta["pagination"] != "p1" {
			t.Fatalf("调用方已有键应保留: %v", meta)
		}
		if len(meta) != 2 {
			t.Fatalf("meta 应恰有两键: %v", meta)
		}
		// 调用方原 map 不被改动（Biz 在副本上合并）
		if caller["code"] != "OLD" || caller["pagination"] != "p1" || len(caller) != 2 {
			t.Fatalf("调用方原 meta 不应被改动: %v", caller)
		}
	})

	t.Run("nil meta 仅含 code", func(t *testing.T) {
		env := Biz(nil, "NO_MONITOR_DATA", nil)
		meta, ok := env["meta"].(map[string]any)
		if !ok || len(meta) != 1 || meta["code"] != "NO_MONITOR_DATA" {
			t.Fatalf("meta 应仅含 code: %v", env["meta"])
		}
	})

	t.Run("空 meta 等价 nil", func(t *testing.T) {
		env := Biz(nil, "X", map[string]any{})
		meta, ok := env["meta"].(map[string]any)
		if !ok || len(meta) != 1 || meta["code"] != "X" {
			t.Fatalf("空 meta 应等价 nil: %v", env["meta"])
		}
	})
}

func TestErr(t *testing.T) {
	env := Err("UPSTREAM_ERROR", "boom")
	if len(env) != 1 {
		t.Fatalf("err 信封应只有 error 一键: %v", env)
	}
	errObj, ok := env["error"].(map[string]any)
	if !ok {
		t.Fatalf("error 应为 map: %v", env["error"])
	}
	if errObj["code"] != "UPSTREAM_ERROR" || errObj["message"] != "boom" {
		t.Fatalf("error 内容不符: %v", errObj)
	}
	if len(errObj) != 2 {
		t.Fatalf("error 应恰有 code/message 两键: %v", errObj)
	}
}

func TestWriteOK(t *testing.T) {
	t.Run("带 data 与 meta", func(t *testing.T) {
		w := performRoute(t, func(c *gin.Context) {
			WriteOK(c, map[string]any{"list": []int{1, 2}}, map[string]any{"pagination": true})
		})
		if w.Code != http.StatusOK {
			t.Fatalf("应为 HTTP 200, got %d", w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("Content-Type 应为 JSON: %q", ct)
		}
		env := decodeEnvelope(t, w)
		if _, ok := env["error"]; ok {
			t.Fatalf("ok 响应不应含 error 键: %s", w.Body.String())
		}
		meta, _ := env["meta"].(map[string]any)
		if meta == nil || meta["pagination"] != true {
			t.Fatalf("meta.pagination 应写出: %s", w.Body.String())
		}
		data, _ := env["data"].(map[string]any)
		list, _ := data["list"].([]any)
		if list == nil || len(list) != 2 {
			t.Fatalf("data.list 应写出: %s", w.Body.String())
		}
	})

	t.Run("nil meta 写出空对象", func(t *testing.T) {
		w := performRoute(t, func(c *gin.Context) {
			WriteOK(c, nil, nil)
		})
		if w.Code != http.StatusOK {
			t.Fatalf("应为 HTTP 200, got %d", w.Code)
		}
		env := decodeEnvelope(t, w)
		meta, ok := env["meta"].(map[string]any)
		if !ok || len(meta) != 0 {
			t.Fatalf(`meta 应写出为 {} 而非 null: %s`, w.Body.String())
		}
	})
}

func TestWriteBiz(t *testing.T) {
	w := performRoute(t, func(c *gin.Context) {
		WriteBiz(c, nil, "STOP_BUT_RECORDED", map[string]any{"record": "r1"})
	})
	if w.Code != http.StatusOK {
		t.Fatalf("biz 应保持 HTTP 200, got %d", w.Code)
	}
	env := decodeEnvelope(t, w)
	if _, ok := env["error"]; ok {
		t.Fatalf("biz 响应不应含 error 键: %s", w.Body.String())
	}
	meta, _ := env["meta"].(map[string]any)
	if meta == nil || meta["code"] != "STOP_BUT_RECORDED" {
		t.Fatalf("meta.code 应写出: %s", w.Body.String())
	}
	if meta["record"] != "r1" {
		t.Fatalf("调用方 meta 键应保留: %s", w.Body.String())
	}
}

func TestWriteErr(t *testing.T) {
	// 状态码原样透传，不做改写
	for _, status := range []int{400, 401, 403, 404, 409, 422, 429, 500, 502} {
		w := performRoute(t, func(c *gin.Context) {
			WriteErr(c, status, "INVALID_REQUEST", "bad input")
		})
		if w.Code != status {
			t.Fatalf("状态码应原样透传 %d, got %d", status, w.Code)
		}
		env := decodeEnvelope(t, w)
		errObj, _ := env["error"].(map[string]any)
		if errObj == nil || errObj["code"] != "INVALID_REQUEST" || errObj["message"] != "bad input" {
			t.Fatalf("error 体不符 (status=%d): %s", status, w.Body.String())
		}
		if len(env) != 1 {
			t.Fatalf("err 响应应只有 error 一键: %s", w.Body.String())
		}
	}
}
