package monitor

import (
	"context"
	"testing"
	"time"

	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/viz/jobs"
)

func TestAuthorizedCursorRejectsSignedWindowOutsideCurrentScope(t *testing.T) {
	// Given：有效签名不意味着窗口仍在当前授权内。
	jobService := jobs.NewService(nil, nil, nil)
	jobService.ResolveFunc = func(string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{Name: "c", Type: "condor", Tags: []string{"mine"}}, nil
	}
	jobService.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: "j", Owner: "alice", QueueTime: "2026-01-01T00:00:00Z"}, nil
	}
	scope, err := jobService.AuthorizeJob(context.Background(), jobs.JobAccessRequest{ClusterName: "c", Username: "alice", JobID: "j"})
	if err != nil {
		t.Fatal(err)
	}
	from, to, err := scope.ClampWindow("", "")
	if err != nil {
		t.Fatal(err)
	}
	p := Params{Authorization: scope, JobID: "j", ClusterName: "c", RequestedStart: from, StartTime: from, EndTime: to}
	for _, scenario := range []string{"broader-end", "broader-start", "legacy", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			svc := NewService(nil, nil, nil)
			cursor := monitorCursor{Version: 1, Scope: "signed", Collector: "cpumem", Expires: time.Now().Add(time.Minute).Unix(), Window: &monitorCursorWindow{From: from, To: to, Authorization: authorizationFingerprint(scope), Request: requestFingerprint(p)}}
			switch scenario {
			case "broader-end":
				cursor.Window.To = "2099-01-01T00:00:00Z"
			case "broader-start":
				cursor.Window.From = "2000-01-01T00:00:00Z"
			case "legacy":
				cursor.Window = nil
			case "expired":
				cursor.Expires = time.Now().Add(-time.Minute).Unix()
			}
			cursor.Scope = rawScope("c:mine", "j", from, to, registryCollectors())
			if cursor.Window != nil {
				cursor.Scope = rawScope("c:mine", "j", cursor.Window.From, cursor.Window.To, registryCollectors())
			}
			token, err := svc.signer.encode(cursor)
			if err != nil {
				t.Fatal(err)
			}
			params := p
			params.Cursor = token
			// When：提交真实签名的过宽、旧格式或过期游标。
			result := svc.GetMonitorData(context.Background(), scope.ResolvedCluster(), params)
			// Then：数据源未装配也能安全拒绝，不进入查询路径。
			data, ok := result.Data.(map[string]any)
			if !ok || data["require_full_refresh"] != true {
				t.Fatalf("result=%+v", result)
			}
		})
	}
}
