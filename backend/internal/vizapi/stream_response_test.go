package vizapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestStreamErrorFrameExactBytes 钉死流中断 error 帧的逐字节形状：
// type/data 两级信封、固定 message、json.dumps 默认分隔符与换行
// （对齐 stream_response.py:39；与普通紧凑帧刻意不同）。
func TestStreamErrorFrameExactBytes(t *testing.T) {
	got := string(streamErrorFrame("logical_request_budget"))
	want := `{"type": "error", "data": {"kind": "logical_request_budget", "message": "stream incomplete"}}` + "\n"
	if got != want {
		t.Fatalf("error 帧形状不符:\n got=%q\nwant=%q", got, want)
	}
}

// newWriterContext 构造绑定 ResponseRecorder 的 gin 上下文。
func newWriterContext() (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	return c, w
}

// TestNDJSONStreamWriterLazyStartAndHeaders 验证 200 与响应头只在首帧写出时落盘，
// 且头部三件套逐字对齐 Python CheckedStreamResponse。
func TestNDJSONStreamWriterLazyStartAndHeaders(t *testing.T) {
	c, w := newWriterContext()
	writer := newNDJSONStreamWriter(c)

	if writer.started {
		t.Fatal("未写帧前不应标记为已开始")
	}
	if w.Code != 200 {
		t.Fatalf("未写帧前不应产生响应状态, got %d", w.Code)
	}

	if err := writer.write([]byte("{\"type\":\"meta\"}\n")); err != nil {
		t.Fatalf("写帧失败: %v", err)
	}
	if !writer.started {
		t.Fatal("写帧后应标记为已开始")
	}
	if w.Code != 200 {
		t.Fatalf("状态码应为 200, got %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("Content-Type 不符: %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control 不符: %q", cc)
	}
	if xab := w.Header().Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("X-Accel-Buffering 不符: %q", xab)
	}
	if !w.Flushed {
		t.Fatal("写帧后应 flush")
	}
	if body := w.Body.String(); body != "{\"type\":\"meta\"}\n" {
		t.Fatalf("帧内容不符: %q", body)
	}
}

// TestNDJSONStreamWriterErrorAfterStart 验证流开始后追加 error 帧、HTTP 状态不变。
func TestNDJSONStreamWriterErrorAfterStart(t *testing.T) {
	c, w := newWriterContext()
	writer := newNDJSONStreamWriter(c)
	if err := writer.write([]byte("{\"type\":\"meta\"}\n")); err != nil {
		t.Fatalf("写帧失败: %v", err)
	}
	writer.writeError("detail_outbound_budget")
	if w.Code != 200 {
		t.Fatalf("error 帧后状态应保持 200, got %d", w.Code)
	}
	want := "{\"type\":\"meta\"}\n" + string(streamErrorFrame("detail_outbound_budget"))
	if body := w.Body.String(); body != want {
		t.Fatalf("error 帧追加不符:\n got=%q\nwant=%q", body, want)
	}
}

// TestNDJSONStreamWriterErrorBeforeStartNoop 验证流未开始时 writeError 不写任何字节
// （调用方应改走流前错误体）。
func TestNDJSONStreamWriterErrorBeforeStartNoop(t *testing.T) {
	c, w := newWriterContext()
	writer := newNDJSONStreamWriter(c)
	writer.writeError("whatever")
	if w.Body.Len() != 0 {
		t.Fatalf("流前 writeError 应为 no-op, body=%q", w.Body.String())
	}
	if w.Code != 200 {
		t.Fatalf("流前 writeError 不应写状态, got %d", w.Code)
	}
}

// TestWriteStreamErrorBodies 钉死两种流前错误体形态：
// HTTPException → {"detail": ...}；CheckedStreamResponse → {"error": kind} + Retry-After。
func TestWriteStreamErrorBodies(t *testing.T) {
	c, w := newWriterContext()
	writeStreamPreStartError(c, 422, "invalid time window")
	if w.Code != 422 {
		t.Fatalf("状态码应为 422, got %d", w.Code)
	}
	if body := w.Body.String(); body != `{"detail":"invalid time window"}` {
		t.Fatalf("HTTPException 形状不符: %q", body)
	}

	c2, w2 := newWriterContext()
	writeStreamCheckedError(c2, 429, "AdmissionError")
	if w2.Code != 429 {
		t.Fatalf("状态码应为 429, got %d", w2.Code)
	}
	if ra := w2.Header().Get("Retry-After"); ra != "2" {
		t.Fatalf("Retry-After 应为 2, got %q", ra)
	}
	if body := w2.Body.String(); body != `{"error":"AdmissionError"}` {
		t.Fatalf("CheckedStreamResponse 形状不符: %q", body)
	}
}
