// Package vizapi 提供 viz HTTP API 的响应信封（envelope）构造与写出 helper。
//
// 移植自 legacy/backend/api/envelope.py（D6 响应构造 helper），三形态契约见
// docs/contracts/http-api.md §2：
//
//   - OK  → HTTP 200 成功，体 {"data": ..., "meta": {...}}（meta 可带 pagination 等）
//   - Biz → HTTP 200 业务分支，体 {"data": ..., "meta": {"code": ..., ...}}；
//     前端 adapter 据 meta.code 映射回旧业务分支语义（NO_MONITOR_DATA/STOP_BUT_RECORDED/
//     NO_RECORD_FOR_JOB 等业务分支用 Biz 保持 HTTP 200）
//   - Err → 错误体 {"error": {"code": ..., "message": ...}}，配合调用方选择的 4xx/5xx 状态码
package vizapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// OK 构造成功信封 {"data": data, "meta": meta or {}}（HTTP 200 专用）。
// meta 为 nil 时落为空对象，保证前端恒可读取 meta 字段（对齐 Python ok() 的 `meta or {}`）。
func OK(data any, meta map[string]any) map[string]any {
	if meta == nil {
		meta = map[string]any{}
	}
	return map[string]any{"data": data, "meta": meta}
}

// Biz 构造业务分支信封 {"data": data, "meta": meta + {"code": code}}。
// code 合并进 meta 的副本：不丢弃调用方已有键，调用方原 meta map 不被改动；
// 同名 "code" 键以本次 code 为准（对齐 Python m["code"] = code 的覆盖语义）。
func Biz(data any, code string, meta map[string]any) map[string]any {
	m := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		m[k] = v
	}
	m["code"] = code
	return map[string]any{"data": data, "meta": m}
}

// Err 构造错误信封 {"error": {"code": code, "message": message}}，
// 与调用方选择的 HTTP 4xx/5xx 状态码配合使用（状态码由 WriteErr 的调用方决定）。
func Err(code, message string) map[string]any {
	return map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
}

// WriteOK 以 HTTP 200 写出成功信封（ok 形态）。
func WriteOK(c *gin.Context, data any, meta map[string]any) {
	c.JSON(http.StatusOK, OK(data, meta))
}

// WriteBiz 以 HTTP 200 写出业务分支信封（biz 形态，meta.code 已设置，
// 前端 adapter 依 meta.code 区分业务分支）。
func WriteBiz(c *gin.Context, data any, code string, meta map[string]any) {
	c.JSON(http.StatusOK, Biz(data, code, meta))
}

// WriteErr 以调用方给定的 HTTP 状态码原样写出错误信封（err 形态）。
// 状态码不做任何改写（400/401/403/404/409/422/429/500/502 等按需透传）。
func WriteErr(c *gin.Context, status int, code, message string) {
	c.JSON(status, Err(code, message))
}
