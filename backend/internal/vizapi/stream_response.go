// stream_response.go 详情流的「流响应写出」语义（移植 legacy/backend/services/
// stream_response.py 的 CheckedStreamResponse）。
//
// 关键契约（与 Python 逐条对齐）：
//   - 状态码 200 只在**第一帧真正写出前**才发送（延迟 start）；因此所有流前
//     校验失败都走普通 JSON 错误体，而不是先发 200 再断流。
//   - 成功响应头固定：Content-Type: application/x-ndjson、Cache-Control: no-store、
//     X-Accel-Buffering: no；每帧写出后立即 flush（对齐 StreamingResponse 逐 chunk 发送）。
//   - 流一旦开始（已发 200），后续失败不再改 HTTP 状态，而是追加一条 error 帧：
//     {"type": "error", "data": {"kind": <kind>, "message": "stream incomplete"}}
//     随后终止连接。
//
// 错误体形态说明（契约 docs/contracts/http-api.md §2 的 ⚠ 三形状并存）：
//   - 流前 FastAPI HTTPException → {"detail": message}（**不是** T1 envelope 的 err 形态）；
//   - 流前 CheckedStreamResponse 捕获的异常（AdmissionError/StreamProtocolError 等）
//     → {"error": kind}（+ Retry-After: 2），也不是 err 形态；
//   - 因此本端点刻意不复用 envelope.go 的 WriteErr（那会把错误体写成
//     {"error":{"code","message"}}，与 Python 基线不符）。
package vizapi

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
)

// streamIncompleteMessage 对齐 stream_response.py:39 的固定文案。
const streamIncompleteMessage = "stream incomplete"

// streamErrorFrame 构造流中断 error 帧。
//
// 注意：普通帧用 line()（紧凑分隔符、不转义非 ASCII），而该帧在 Python 用
// json.dumps 默认参数编码（", "/": " 分隔、ASCII 转义），二者刻意不同（契约 §3）。
// 这里按默认参数形状手工拼装，保证逐字节一致。
func streamErrorFrame(kind string) []byte {
	kindJSON, err := json.Marshal(kind)
	if err != nil {
		// kind 恒为 ASCII 标识符；Marshal 对 string 不会失败，兜底空串。
		kindJSON = []byte(`""`)
	}
	return []byte(fmt.Sprintf(
		`{"type": "error", "data": {"kind": %s, "message": %q}}`+"\n",
		kindJSON, streamIncompleteMessage,
	))
}

// writeStreamPreStartError 写出流开始前的 FastAPI HTTPException 形状错误体
// {"detail": message}。调用方负责传入正确状态码（401/403/422/404…）。
func writeStreamPreStartError(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"detail": message})
}

// writeStreamCheckedError 写出流开始前 CheckedStreamResponse 异常形状
// {"error": kind}。Python 对 429/502 均附 Retry-After: 2（stream_response.py:35），
// 这里同样固定附带。
func writeStreamCheckedError(c *gin.Context, status int, kind string) {
	c.Header("Retry-After", "2")
	c.JSON(status, gin.H{"error": kind})
}

// ndjsonStreamWriter 是 CheckedStreamResponse 的 gin 等价物：延迟发送 200，
// 逐帧写出并 flush；流开始后的失败改为 error 帧。
type ndjsonStreamWriter struct {
	c       *gin.Context
	started bool
}

// newNDJSONStreamWriter 构造流写出器；真正写第一帧时才落响应头与 200。
func newNDJSONStreamWriter(c *gin.Context) *ndjsonStreamWriter {
	return &ndjsonStreamWriter{c: c}
}

// start 幂等地发送响应头与 200（对齐 stream_response.py:26-28：
// 首帧到达前不发送 http.response.start）。
func (w *ndjsonStreamWriter) start() {
	if w.started {
		return
	}
	w.started = true
	h := w.c.Writer.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.c.Status(http.StatusOK)
}

// write 写出一个 NDJSON 帧并 flush；首次调用触发 200。写失败（客户端断连）
// 返回错误，供调用方终止管线。
func (w *ndjsonStreamWriter) write(frame []byte) error {
	w.start()
	if _, err := w.c.Writer.Write(frame); err != nil {
		return err
	}
	w.c.Writer.Flush()
	return nil
}

// writeError 在流已开始后追加 error 帧并终止（HTTP 状态保持 200）。
// 流未开始时为 no-op（调用方应改走 writeStreamCheckedError 写流前错误体）。
func (w *ndjsonStreamWriter) writeError(kind string) {
	if !w.started {
		return
	}
	_, _ = w.c.Writer.Write(streamErrorFrame(kind))
	w.c.Writer.Flush()
}
