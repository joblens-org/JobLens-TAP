package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"sync"
	"time"
)

type captureIdentity struct {
	ID        string `json:"id"`
	JobID     string `json:"JobID"`
	Execution string `json:"execution_id"`
	Preset    string `json:"preset"`
}

var captureIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// 关闭下游时只停止这次新建的采集。正常结束后 DELETE 幂等，保留节点回执。
type captureBody struct {
	io.Reader
	close func() error
}

func (b *captureBody) Close() error { return b.close() }

func (r *ProfileRelay) stopCapture(target, token string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return err
	}
	applyProfileToken(req, token)
	res, err := r.control.Do(req)
	if err == nil {
		defer res.Body.Close()
		if res.StatusCode == http.StatusOK {
			return nil
		}
	}
	slog.Warn("profile capture: stop not confirmed; node deadline still applies")
	return profileErr(503, "stop_unconfirmed", "stop not confirmed", false)
}

// StopCapture 只由本进程持有的操作回执调用，不接受前端给出的节点 ID。
func (r *ProfileRelay) StopCapture(base, token, id string) error {
	addr, err := agentBaseURL(base)
	if err != nil || !captureIDPattern.MatchString(id) {
		return profileErr(503, "stop_unconfirmed", "invalid capture route", false)
	}
	return r.stopCapture(addr+"/joblens/v2/captures/"+id, token)
}

func (r *ProfileRelay) CapturePresets(ctx context.Context, base, token string) ([]string, error) {
	addr, err := agentBaseURL(base)
	if err != nil {
		return nil, err
	}
	var response struct {
		Status  string   `json:"status"`
		Presets []string `json:"presets"`
	}
	if err = r.getJSON(ctx, r.control, addr+"/joblens/v2/captures/presets", token, &response); err != nil {
		return nil, err
	}
	if response.Status != "ok" || response.Presets == nil {
		return nil, profileErr(502, "invalid_upstream", "invalid preset list", false)
	}
	return response.Presets, nil
}

// CaptureCapabilities is the versioned node contract used by the Agent
// surface.  It is separate from the legacy preset-name probe so a node that
// cannot describe its limits is rejected explicitly instead of being given
// Spectra's generic defaults.
type CaptureCapabilities struct {
	Status                 string `json:"status"`
	ProtocolVersion       int    `json:"protocol_version"`
	CaptureProtocolVersion int    `json:"capture_protocol_version"`
	Limits                 struct {
		MaxActive      int `json:"max_active"`
		MaxSlots       int `json:"max_slots"`
		MaxRecords     int `json:"max_records"`
		MaxRecordBytes int `json:"max_record_bytes"`
		RetentionSecs  int `json:"retention_seconds"`
	} `json:"limits"`
	FollowSupported bool `json:"follow_supported"`
	FollowMaxReaders int `json:"follow_max_readers"`
}

func (r *ProfileRelay) CaptureCapabilities(ctx context.Context, base, token string) (CaptureCapabilities, error) {
	addr, err := agentBaseURL(base)
	if err != nil {
		return CaptureCapabilities{}, err
	}
	var response CaptureCapabilities
	if err = r.getJSON(ctx, r.control, addr+"/joblens/v2/captures/capabilities", token, &response); err != nil {
		return CaptureCapabilities{}, err
	}
	if response.Status != "ok" || response.ProtocolVersion != 1 || response.CaptureProtocolVersion != 1 ||
		response.Limits.MaxActive < 1 || response.Limits.MaxSlots < 1 || response.Limits.MaxRecords < 1 ||
		response.Limits.MaxRecordBytes < 1 || response.Limits.RetentionSecs < 1 ||
		!response.FollowSupported || response.FollowMaxReaders < 1 {
		return CaptureCapabilities{}, profileErr(502, "protocol_incompatible", "capture capability contract is unavailable or incompatible", false)
	}
	return response, nil
}

// OpenCapture 将限时采集的创建和 follow 绑定为一个请求，按本次回执核对首帧再交付。
// 创建结果不确定时禁止重试或猜测采集 ID，节点自身仍有 60 秒硬上限。
func (r *ProfileRelay) OpenCapture(ctx context.Context, base, token string, ref ProfileJobRef, preset string, ms int) (*http.Response, error) {
	return r.openCapture(ctx, base, token, ref, preset, ms, "")
}

// OpenCaptureWithRequestID lets the control plane preserve Core's idempotency
// key across a retry of the same Agent operation.  The legacy wrapper above
// keeps the raw HTTP capture endpoint's old random-key behavior.
func (r *ProfileRelay) OpenCaptureWithRequestID(ctx context.Context, base, token string, ref ProfileJobRef, preset string, ms int, requestID string) (*http.Response, error) {
	return r.openCapture(ctx, base, token, ref, preset, ms, requestID)
}

func (r *ProfileRelay) openCapture(ctx context.Context, base, token string, ref ProfileJobRef, preset string, ms int, requestID string) (*http.Response, error) {
	base, err := agentBaseURL(base)
	if err != nil {
		return nil, profileErr(503, "profile_agent_unconfigured", "invalid node endpoint", false)
	}
	if ctx.Err() != nil {
		return nil, streamTransportError(ctx.Err())
	}
	if requestID == "" {
		key := make([]byte, 16)
		if _, err = rand.Read(key); err != nil {
			return nil, profileErr(500, "internal_error", "could not allocate request id", false)
		}
		requestID = hex.EncodeToString(key)
	}
	params, _ := json.Marshal(map[string]any{"JobID": ref.JobID, "execution_id": ref.ExecutionID, "preset": preset, "duration_ms": ms, "request_id": requestID})
	endpoint := base + "/joblens/v2/captures"
	// 即使客户端在创建期间断开，也给节点一个有界的回执窗口，以便按 ID 撤销。
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(startCtx, http.MethodPost, endpoint, bytes.NewReader(params))
	if err != nil {
		return nil, profileErr(503, "profile_agent_unconfigured", "invalid node endpoint", false)
	}
	req.Header.Set("Content-Type", "application/json")
	applyProfileToken(req, token)
	res, err := r.control.Do(req)
	if err != nil {
		return nil, streamTransportError(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return nil, upstreamFailureError(res)
	}
	var started struct {
		Status  string          `json:"status"`
		Capture captureIdentity `json:"capture"`
	}
	invalid := profileErr(502, "invalid_upstream", "invalid capture receipt or handshake", false)
	payload, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil || json.Unmarshal(payload, &started) != nil || started.Status != "ok" {
		return nil, invalid
	}
	id := started.Capture.ID
	if !captureIDPattern.MatchString(id) || started.Capture != (captureIdentity{id, ref.JobID, ref.ExecutionID, preset}) {
		return nil, invalid
	}
	target := endpoint + "/" + id
	cleanup := sync.OnceFunc(func() { r.stopCapture(target, token) })
	handedOff := false
	defer func() {
		if !handedOff {
			cleanup()
		}
	}()
	follow, err := http.NewRequestWithContext(ctx, http.MethodGet, target+"/stream?after_seq=0", nil)
	if err != nil {
		return nil, invalid
	}
	applyProfileToken(follow, token)
	follow.Header.Set("Accept", "application/x-ndjson")
	response, err := r.stream.Do(follow)
	if err != nil {
		return nil, streamTransportError(err)
	}
	body := response.Body
	defer func() {
		if !handedOff {
			body.Close()
		}
	}()
	if response.StatusCode != http.StatusOK {
		return nil, upstreamFailureError(response)
	}
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || media != "application/x-ndjson" {
		return nil, invalid
	}
	reader := bufio.NewReaderSize(body, 16<<10)
	line, err := reader.ReadSlice('\n')
	var meta struct {
		Type    string          `json:"type"`
		Version int             `json:"version"`
		ID      string          `json:"capture_id"`
		After   string          `json:"after_seq"`
		Capture captureIdentity `json:"capture"`
	}
	if err != nil || json.Unmarshal(line, &meta) != nil || meta.Type != "meta" || meta.Version != 1 || meta.ID != id || meta.After != "0" || meta.Capture != started.Capture {
		return nil, invalid
	}
	response.Header.Set("X-JobLens-Capture-Id", id)
	response.Body = &captureBody{Reader: io.MultiReader(bytes.NewReader(line), reader), close: func() error { err := body.Close(); cleanup(); return err }}
	handedOff = true
	return response, nil
}
