package vizapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/service"
)

func TestProfileRunSingleStartAndStop(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	exec := strings.Repeat("a", 64)
	ident := fmt.Sprintf(`"id":"%s","JobID":"1","execution_id":"%s","preset":"point-getrusage","clock":"CLOCK_MONOTONIC"`, id, exec)
	var starts atomic.Int32
	stop := make(chan struct{})
	var once sync.Once
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /joblens/v2/captures/presets":
			fmt.Fprint(w, `{"status":"ok","presets":["point-getrusage"]}`)
		case "POST /joblens/v2/captures":
			starts.Add(1)
			fmt.Fprintf(w, `{"status":"ok","capture":{%s}}`, ident)
		case "GET /joblens/v2/captures/" + id + "/stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			fmt.Fprintf(w, `{"type":"meta","version":1,"after_seq":"0","capture_id":"%s","capture":{%s,"phase":"running","last_seq":"0"}}`+"\n", id, ident)
			w.(http.Flusher).Flush()
			select {
			case <-stop:
			case <-r.Context().Done():
				return
			}
			fmt.Fprintf(w, `{"type":"end","capture_id":"%s","capture":{%s,"phase":"ended","last_seq":"0","reason":"stopped","coverage_state":"observed","tail_complete":true,"released":true,"kernel_quality_flags":"0","begin_earliest_ns":"100","begin_latest_ns":"101","deadline_ns":"60000000100","stop_bound_ns":"10000100"}}`+"\n", id, ident)
		case "DELETE /joblens/v2/captures/" + id:
			once.Do(func() { close(stop) })
		default:
			http.NotFound(w, r)
		}
	}))
	defer node.Close()
	cfg := &config.Config{}
	cfg.Viz.ProfileAgentURL = node.URL
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a := profileAgent{profileStreamHandler: &profileStreamHandler{deps: ProfileStreamDeps{Config: cfg}, relay: service.NewProfileRelay(), gate: newProfileStreamGate(8, 2)}}
	g := &profileAttachment{ctx: ctx, expires: time.Now().Add(10 * time.Minute), attachment: "a", ref: service.ProfileJobRef{Endpoint: node.URL, JobID: "1", ExecutionID: exec}, runs: make(map[string]*profileRun)}
	args := captureArgs{AttachID: "a", OperationID: "one", Preset: "point-getrusage", Duration: 60000, Background: true}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := a.captureProfile(ctx, g, args)
			if err != nil || result["status"] != "running" {
				t.Errorf("unexpected receipt: %v %v", result, err)
			}
		}()
	}
	wg.Wait()
	args.Duration--
	if _, err := a.captureProfile(ctx, g, args); err == nil {
		t.Fatal("same key with different duration accepted")
	}
	result, err := a.stopProfile(ctx, g, stopArgs{"a", "one"})
	if err != nil || result["released"] != true || result["reason"] != "stopped" {
		t.Fatalf("stop: %v %v", result, err)
	}
	args.Duration++
	replay, err := a.captureProfile(ctx, g, args)
	if err != nil || replay["released"] != true || starts.Load() != 1 {
		t.Fatalf("replay: %v %v starts=%d", replay, err, starts.Load())
	}
}
