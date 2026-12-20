package vizapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/joblens/tap/internal/service"
)

type captureArgs struct {
	AttachID    string `json:"attach_id"`
	OperationID string `json:"operation_id" jsonschema:"本次操作唯一键，1 到 64 个字母、数字、下划线或短横线"`
	Preset      string `json:"preset" jsonschema:"从 list_profile_capabilities 选择一个预设"`
	Duration    int    `json:"duration_ms" jsonschema:"100 到 60000 毫秒"`
	Background  bool   `json:"background,omitempty"`
	Predecessor string `json:"predecessor_operation_id,omitempty"`
	Reason      string `json:"followup_reason,omitempty"`
}
type stopArgs struct {
	AttachID    string `json:"attach_id"`
	OperationID string `json:"operation_id"`
}

var operationPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ready 发布已验证的节点回执，done 发布最终汇总。操作记录保留到 绑定失效，
// 同键重放永不重复触发。节点 ID 不交给调用方，也不接受外部提供的停止目标。
type profileRun struct {
	args        captureArgs
	ready, done chan struct{}
	nodeID      string
	result      map[string]any
	err         error
}

func (a *profileAgent) captureProfile(ctx context.Context, g *profileAttachment, args captureArgs) (map[string]any, error) {
	if !knownPreset(args.Preset) || !operationPattern.MatchString(args.OperationID) ||
		(args.Predecessor != "" && !operationPattern.MatchString(args.Predecessor)) ||
		len(args.Reason) > 256 || args.Duration < 100 || args.Duration > 60000 {
		return nil, errors.New("invalid_request")
	}
	g.mu.Lock()
	run := g.runs[args.OperationID]
	if run == nil {
		if len(g.runs) >= 64 {
			g.mu.Unlock()
			return nil, errors.New("rate_limited")
		}
		run = &profileRun{args: args, ready: make(chan struct{}), done: make(chan struct{})}
		g.runs[args.OperationID] = run
		go a.observe(g, run)
	}
	g.mu.Unlock()
	if args.Preset != run.args.Preset || args.Duration != run.args.Duration ||
		args.Predecessor != run.args.Predecessor || args.Reason != run.args.Reason {
		return nil, errors.New("operation_conflict")
	}
	if args.Background {
		select {
		case <-run.ready:
			select {
			case <-run.done:
				return run.result, run.err
			default:
			}
			if run.nodeID != "" {
				return map[string]any{"status": "running", "operation_id": args.OperationID, "preset": args.Preset}, nil
			}
		case <-ctx.Done():
			return nil, errors.New("request_cancelled")
		}
	}
	return run.wait(ctx)
}

func (run *profileRun) wait(ctx context.Context) (map[string]any, error) {
	select {
	case <-run.done:
		return run.result, run.err
	case <-ctx.Done():
		return nil, errors.New("request_cancelled")
	}
}

func (a *profileAgent) observe(g *profileAttachment, run *profileRun) {
	defer close(run.done)
	defer func() {
		if run.nodeID == "" {
			close(run.ready)
		}
	}()
	release, ok := a.gate.acquire(g.owner)
	if !ok {
		run.err = errors.New("rate_limited")
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(g.ctx, 90*time.Second)
	defer cancel()
	presets, err := a.presets(ctx, g)
	if err != nil {
		run.err = err
		return
	}
	if !slices.Contains(presets, run.args.Preset) {
		run.err = errors.New("profile_unavailable")
		return
	}
	if time.Until(g.expires) < time.Duration(run.args.Duration)*time.Millisecond+time.Second {
		run.err = errors.New("insufficient_attachment_time")
		return
	}
	// The operation key is stable for this attachment and operation.  Core can
	// therefore replay an accepted start instead of creating a second probe if
	// the HTTP response was lost between Trigger and Spectra.
	digest := sha256.Sum256([]byte("joblens-profile:" + g.attachment + ":" + run.args.OperationID))
	requestID := hex.EncodeToString(digest[:])
	resp, err := a.relay.OpenCaptureWithRequestID(ctx, g.ref.Endpoint, a.triggerToken(g.cluster), g.ref, run.args.Preset, run.args.Duration, requestID)
	if err != nil {
		run.err = errors.New(asRelayError(err).Code)
		return
	}
	defer resp.Body.Close()
	if a.deps.Store != nil {
		go a.watchToken(ctx, g, cancel)
	}
	run.nodeID = resp.Header.Get("X-JobLens-Capture-Id")
	close(run.ready)
	data, err := service.SummarizeCapture(resp.Body, run.nodeID, run.args.Preset, g.ref.JobID, g.ref.ExecutionID)
	if err != nil {
		run.err = errors.New("capture_incomplete")
		return
	}
	data["operation_id"] = run.args.OperationID
	if run.args.Predecessor != "" || run.args.Reason != "" {
		data["workflow"] = map[string]any{
			"predecessor_operation_id": run.args.Predecessor,
			"reason": run.args.Reason,
		}
	}
	run.result = data
}

func (a *profileAgent) stopProfile(ctx context.Context, g *profileAttachment, args stopArgs) (map[string]any, error) {
	g.mu.Lock()
	run := g.runs[args.OperationID]
	g.mu.Unlock()
	if run == nil {
		return nil, errors.New("operation_not_found")
	}
	select {
	case <-ctx.Done():
		return nil, errors.New("request_cancelled")
	case <-run.ready:
	}
	select {
	case <-run.done:
		return run.result, run.err
	default:
	}
	if run.nodeID != "" {
		// 关探针而不关跟读流：只有读到 end 才能确认 released 和最后序号。
		if err := a.relay.StopCapture(g.ref.Endpoint, a.triggerToken(g.cluster), run.nodeID); err != nil {
			return nil, errors.New("stop_unconfirmed")
		}
	}
	return run.wait(ctx)
}
