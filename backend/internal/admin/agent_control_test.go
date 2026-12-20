package admin

import (
	"context"
	"testing"

	"github.com/joblens/tap/internal/viz/jobs"
)

// A34：管理员批次必须发送原生选择器（含命名空间与原生字符串），
// 且请求体中不出现任何由 Spectra 伪造的内部 JobID。
func TestAdminDispatchSendsNativeSelectorWithoutFabricatedID(t *testing.T) {
	tests := []struct {
		name         string
		job          func(base jobs.AdminJob) jobs.AdminJob
		wantSelector map[string]any
		wantScope    string
	}{
		{
			name: "condor cluster.proc stays verbatim",
			job: func(base jobs.AdminJob) jobs.AdminJob {
				base.JobID = "12.34"
				return base
			},
			wantSelector: map[string]any{
				"scheduler_type": "condor",
				"clusterName":    "c",
				"clusterTag":     "t",
				"JobNativeID":    "12.34",
			},
			wantScope: "instance",
		},
		{
			name: "slurm logical job with explicit step",
			job: func(base jobs.AdminJob) jobs.AdminJob {
				base.ClusterType = "slurm"
				base.JobID = "67890"
				return base
			},
			wantSelector: map[string]any{
				"scheduler_type": "slurm",
				"clusterName":    "c",
				"clusterTag":     "t",
				"JobNativeID":    "67890",
				"step_id":        "0",
			},
			wantScope: "instance",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newBatchHarness(t)
			h.mu.Lock()
			h.job = tt.job(h.job)
			h.clusterType = h.job.ClusterType
			request := h.requestFor(h.job)
			h.mu.Unlock()
			p, err := h.svc.Preview(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Items) == 0 || p.Items[0].Status != "ready" {
				t.Fatalf("fixture is not dispatchable: %+v", p.Items)
			}
			item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])

			h.mu.Lock()
			defer h.mu.Unlock()
			if item.Status != "waiting_samples" {
				t.Fatalf("dispatch rejected: %+v", item)
			}
			if h.adds["node1"] != 1 || h.legacyAdds["node1"] != 0 {
				t.Fatalf("wrong contract used: native=%v legacy=%v", h.adds, h.legacyAdds)
			}
			body := h.lastBody
			if h.lastToken != "tok-admin" {
				t.Fatalf("collection request X-JobLens-Token = %q, want tok-admin", h.lastToken)
			}
			selector, _ := body["selector"].(map[string]any)
			for key, want := range tt.wantSelector {
				if selector[key] != want {
					t.Fatalf("selector[%s] = %v, want %v (body %+v)", key, selector[key], want, body)
				}
			}
			if body["scope"] != tt.wantScope {
				t.Fatalf("scope = %v, want %s", body["scope"], tt.wantScope)
			}
			if body["operation"] != "set" || body["ensure_registered"] != true {
				t.Fatalf("control flags lost: %+v", body)
			}
			collectors, _ := body["collectors"].([]any)
			if len(collectors) != 1 || collectors[0] != "cpumem_collector" {
				t.Fatalf("collector alias mapping lost: %+v", body["collectors"])
			}
			if keys := fieldKeys(body); keys["JobID"] {
				t.Fatalf("fabricated internal JobID in payload: %+v", body)
			}
		})
	}
}

// A35：Agent 明确缺少原生身份控制能力时才允许旧载荷，且只发一次。
func TestAdminDispatchFallsBackToLegacyOnlyForOldAgent(t *testing.T) {
	h := newBatchHarness(t)
	h.mu.Lock()
	h.capabilities = "old"
	h.job.JobID = "12.34"
	request := h.requestFor(h.job)
	h.mu.Unlock()
	p, err := h.svc.Preview(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])
	h.mu.Lock()
	defer h.mu.Unlock()
	if item.Status != "waiting_samples" {
		t.Fatalf("legacy fallback rejected: %+v", item)
	}
	if h.adds["node1"] != 0 || h.legacyAdds["node1"] != 1 {
		t.Fatalf("legacy fallback count wrong: native=%v legacy=%v", h.adds, h.legacyAdds)
	}
	body := h.lastBody
	if h.lastLegacyToken != "tok-admin" {
		t.Fatalf("legacy request X-JobLens-Token = %q, want tok-admin", h.lastLegacyToken)
	}
	if body["JobID"] != float64(1234) {
		t.Fatalf("legacy baseline JobID (frozen TAP digit concat) lost: %+v", body)
	}
	if keys := fieldKeys(body); keys["job_id_internal"] || keys["internal_job_id"] {
		t.Fatalf("fabricated internal ID field in legacy payload: %+v", body)
	}
	if body["opt"] != "add" {
		t.Fatalf("legacy payload lost opt=add: %+v", body)
	}
	attr, _ := body["sub_attr"].(map[string]any)
	if attr["cluster_id"] != float64(12) || attr["proc_id"] != float64(34) {
		t.Fatalf("legacy typed identity lost: %+v", attr)
	}
	lens, _ := body["Lens"].([]any)
	if len(lens) != 1 || lens[0] != "cpumem_collector" {
		t.Fatalf("legacy collector alias mapping lost: %+v", body["Lens"])
	}
}

// A35：服务端错误与瞬时失败不得降级到旧载荷，后续调用继续走新契约。
func TestAdminDispatchNeverDowngradesOnServiceError(t *testing.T) {
	h := newBatchHarness(t)
	h.mu.Lock()
	h.response = "uncertain"
	h.job.JobID = "12.34"
	request := h.requestFor(h.job)
	h.mu.Unlock()
	p, err := h.svc.Preview(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])
	h.mu.Lock()
	if item.Status != "waiting_samples" {
		h.mu.Unlock()
		t.Fatalf("uncertain response must be rechecked, got %+v", item)
	}
	if h.adds["node1"] != 1 || h.legacyAdds["node1"] != 0 {
		h.mu.Unlock()
		t.Fatalf("503 downgraded to legacy: native=%v legacy=%v", h.adds, h.legacyAdds)
	}
	if h.lastToken != "tok-admin" {
		h.mu.Unlock()
		t.Fatalf("dispatch request X-JobLens-Token = %q, want tok-admin", h.lastToken)
	}
	h.response = "ok"
	delete(h.registrations, "node1")
	h.mu.Unlock()

	p, err = h.svc.Preview(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	item = h.svc.dispatchItem(context.Background(), "c", p.Items[0])
	h.mu.Lock()
	defer h.mu.Unlock()
	if item.Status != "waiting_samples" {
		t.Fatalf("retry after service error failed: %+v", item)
	}
	if h.adds["node1"] != 2 || h.legacyAdds["node1"] != 0 {
		t.Fatalf("retry did not use the new contract: native=%v legacy=%v", h.adds, h.legacyAdds)
	}
	// 能力缓存仍在有效期，重复下发不应每次重新探测。
	if h.capProbes["node1"] != 1 {
		t.Fatalf("capability probe not reused: %v", h.capProbes)
	}
}

// A35：能力探测本身失败时既不降级也不下发。
func TestAdminDispatchDoesNotDowngradeWhenCapabilityProbeFails(t *testing.T) {
	h := newBatchHarness(t)
	h.mu.Lock()
	h.capabilities = "broken"
	h.job.JobID = "12.34"
	request := h.requestFor(h.job)
	h.mu.Unlock()
	p, err := h.svc.Preview(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	item := h.svc.dispatchItem(context.Background(), "c", p.Items[0])
	h.mu.Lock()
	defer h.mu.Unlock()
	if item.Status == "waiting_samples" {
		t.Fatalf("unverified agent accepted as collected: %+v", item)
	}
	if h.adds["node1"] != 0 || h.legacyAdds["node1"] != 0 {
		t.Fatalf("probe failure dispatched anyway: native=%v legacy=%v", h.adds, h.legacyAdds)
	}
}

// fieldKeys 深度收集请求体中的字段名，用于确认不存在伪造的内部 ID 字段。
func fieldKeys(value any) map[string]bool {
	keys := map[string]bool{}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			keys[key] = true
			for nested := range fieldKeys(child) {
				keys[nested] = true
			}
		}
	case []any:
		for _, child := range typed {
			for nested := range fieldKeys(child) {
				keys[nested] = true
			}
		}
	}
	return keys
}
