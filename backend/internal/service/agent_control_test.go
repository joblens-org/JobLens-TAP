package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
)

const nativeCapabilities = `{"inventory_version":1,"collection_control_version":1,"native_identity_selectors":true,"job_scope":"current_local_instances","schema_version":"3"}`

type mockAgent struct {
	mu         sync.Mutex
	server     *httptest.Server
	capsStatus int
	capsBody   string
	capsProbes int

	collectionStatus       int
	collectionBody         string
	collectionDelay        time.Duration
	collectionBodies       []map[string]any
	collectionTokenHeaders []string

	legacyStatus       int
	legacyBody         string
	legacyBodies       []map[string]any
	legacyTokenHeaders []string

	capsTokenHeaders []string
}

func newMockAgent(t *testing.T) *mockAgent {
	t.Helper()
	m := &mockAgent{
		capsStatus:       http.StatusOK,
		capsBody:         nativeCapabilities,
		collectionStatus: http.StatusOK,
		collectionBody:   `{"status":"accepted","targets":[]}`,
		legacyStatus:     http.StatusOK,
		legacyBody:       `{"status":"ok"}`,
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockAgent) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case AgentCapabilitiesPath:
		m.mu.Lock()
		m.capsProbes++
		m.capsTokenHeaders = append(m.capsTokenHeaders, r.Header.Get(AgentTokenHeader))
		status, body := m.capsStatus, m.capsBody
		m.mu.Unlock()
		writeAgentResponse(w, status, body)
	case AgentCollectionPath:
		m.mu.Lock()
		m.collectionBodies = append(m.collectionBodies, readAgentBody(r))
		m.collectionTokenHeaders = append(m.collectionTokenHeaders, r.Header.Get(AgentTokenHeader))
		status, body, delay := m.collectionStatus, m.collectionBody, m.collectionDelay
		m.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		writeAgentResponse(w, status, body)
	case "/joblens/condor_job", "/joblens/slurm_job":
		m.mu.Lock()
		m.legacyBodies = append(m.legacyBodies, readAgentBody(r))
		m.legacyTokenHeaders = append(m.legacyTokenHeaders, r.Header.Get(AgentTokenHeader))
		status, body := m.legacyStatus, m.legacyBody
		m.mu.Unlock()
		writeAgentResponse(w, status, body)
	default:
		http.NotFound(w, r)
	}
}

func writeAgentResponse(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func readAgentBody(r *http.Request) map[string]any {
	decoded := map[string]any{}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return decoded
	}
	_ = json.Unmarshal(raw, &decoded)
	return decoded
}

func (m *mockAgent) collections() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.collectionBodies...)
}

func (m *mockAgent) legacies() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.legacyBodies...)
}

func (m *mockAgent) capabilityTokens() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.capsTokenHeaders...)
}

func (m *mockAgent) collectionTokens() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.collectionTokenHeaders...)
}

func (m *mockAgent) legacyTokens() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.legacyTokenHeaders...)
}

func (m *mockAgent) probes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.capsProbes
}

func (m *mockAgent) requireCollectionBodies(t *testing.T, want int) []map[string]any {
	t.Helper()
	bodies := m.collections()
	if len(bodies) != want {
		t.Fatalf("native control calls = %d, want %d", len(bodies), want)
	}
	return bodies
}

func newTestDispatcher(t *testing.T, m *mockAgent, timeout time.Duration) *ControlDispatcher {
	t.Helper()
	client := &http.Client{}
	if timeout > 0 {
		client.Timeout = timeout
	}
	return NewControlDispatcher(ControlOptions{
		Client:       client,
		Capabilities: NewCapabilityCache(time.Minute, 16, time.Now),
	})
}

// A34：普通触发必须发送原生选择器（原生字符串原样保留、带命名空间），
// 且不出现任何由 Spectra 拼接/哈希出来的内部 ID。
func TestTriggerAgentCollectionSendsNativeSelector(t *testing.T) {
	tests := []struct {
		name        string
		clusterType string
		jobID       string
		wantNative  string
		wantStep    string
		wantScope   string
	}{
		{name: "condor cluster.proc", clusterType: "condor", jobID: "12.34", wantNative: "12.34", wantScope: CollectionScopeInstance},
		{name: "condor distinct digits", clusterType: "condor", jobID: "123.4", wantNative: "123.4", wantScope: CollectionScopeInstance},
		{name: "slurm logical job", clusterType: "slurm", jobID: "67890", wantNative: "67890", wantScope: CollectionScopeJob},
		{name: "slurm job with step", clusterType: "slurm", jobID: "67890.3", wantNative: "67890", wantStep: "3", wantScope: CollectionScopeInstance},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMockAgent(t)
			client := NewAgentClient(0, 1, 1)
			body, err := client.TriggerAgentCollection(context.Background(), m.server.URL, "htcondor01", tt.clusterType, "schedd-a", tt.jobID, "slot1_2", []string{"cpumem_collector"}, "tok-test")
			if err != nil {
				t.Fatalf("dispatch failed: %v", err)
			}
			if got := body["status"]; got != "accepted" {
				t.Fatalf("agent response not surfaced: %+v", body)
			}
			sent := m.requireCollectionBodies(t, 1)[0]
			if got := m.capabilityTokens(); len(got) != 1 || got[0] != "tok-test" {
				t.Fatalf("capabilities X-JobLens-Token = %v, want [tok-test]", got)
			}
			if got := m.collectionTokens(); len(got) != 1 || got[0] != "tok-test" {
				t.Fatalf("collection X-JobLens-Token = %v, want [tok-test]", got)
			}
			if len(m.legacies()) != 0 {
				t.Fatalf("capable agent received legacy payload: %+v", m.legacies()[0])
			}
			selector, _ := sent["selector"].(map[string]any)
			if selector["scheduler_type"] != tt.clusterType || selector["clusterName"] != "htcondor01" || selector["clusterTag"] != "schedd-a" {
				t.Fatalf("namespace lost: %+v", selector)
			}
			if selector["JobNativeID"] != tt.wantNative {
				t.Fatalf("JobNativeID = %v, want %q", selector["JobNativeID"], tt.wantNative)
			}
			if tt.wantStep == "" {
				if _, ok := selector["step_id"]; ok {
					t.Fatalf("unexpected step_id: %+v", selector)
				}
			} else if selector["step_id"] != tt.wantStep {
				t.Fatalf("step_id = %v, want %q", selector["step_id"], tt.wantStep)
			}
			if sent["scope"] != tt.wantScope || sent["operation"] != CollectionOperationSet || sent["ensure_registered"] != true {
				t.Fatalf("control fields lost: %+v", sent)
			}
			if want := []any{"cpumem_collector"}; !reflect.DeepEqual(sent["collectors"], want) {
				t.Fatalf("collectors = %v, want %v", sent["collectors"], want)
			}
			assertNoFabricatedInternalID(t, sent)
		})
	}
}

// 旧数字拼接/哈希构造必须彻底消失：请求体里既无 JobID 字段，也无拼接后的数字。
func TestNativeControlPayloadHasNoFabricatedInternalID(t *testing.T) {
	m := newMockAgent(t)
	client := NewAgentClient(0, 1, 1)
	if _, err := client.TriggerAgentCollection(context.Background(), m.server.URL, "c", "condor", "t", "172.0", "slot1_2", []string{"cpumem_collector"}, "tok-test"); err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}
	sent := m.requireCollectionBodies(t, 1)[0]
	if got := m.capabilityTokens(); len(got) != 1 || got[0] != "tok-test" {
		t.Fatalf("capabilities X-JobLens-Token = %v, want [tok-test]", got)
	}
	if got := m.collectionTokens(); len(got) != 1 || got[0] != "tok-test" {
		t.Fatalf("collection X-JobLens-Token = %v, want [tok-test]", got)
	}
	assertNoFabricatedInternalID(t, sent)
	for _, banned := range []string{"opt", "Lens", "sub_attr", "slot"} {
		if _, ok := sent[banned]; ok {
			t.Fatalf("legacy field %q leaked into native payload: %+v", banned, sent)
		}
	}
	encoded, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "1720") {
		t.Fatalf("digit concatenation reappeared: %s", encoded)
	}
	selector := sent["selector"].(map[string]any)
	if selector["JobNativeID"] != "172.0" {
		t.Fatalf("native identity rewritten: %s", encoded)
	}
}

// Trigger 统一鉴权：token 为空串时不注入 X-JobLens-Token 头，请求仍正常受理。
func TestTriggerAgentCollectionOmitsTokenWhenEmpty(t *testing.T) {
	m := newMockAgent(t)
	client := NewAgentClient(0, 1, 1)
	body, err := client.TriggerAgentCollection(context.Background(), m.server.URL, "c", "condor", "t", "12.34", "slot1_2", []string{"cpumem_collector"}, "")
	if err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}
	if body["status"] != "accepted" {
		t.Fatalf("agent response not surfaced: %+v", body)
	}
	m.requireCollectionBodies(t, 1)
	if got := m.capabilityTokens(); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty token injected into capabilities request: %q", got)
	}
	if got := m.collectionTokens(); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty token injected into collection request: %q", got)
	}
}

// A35：只有旧 Agent（能力路由缺失/未声明能力）才允许旧载荷，且只发一次。
func TestControlDispatchFallsBackToLegacyOnlyForOldAgent(t *testing.T) {
	for _, caps := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "route missing", status: http.StatusNotFound, body: `{"status":"error","message":"not found"}`},
		{name: "capability absent", status: http.StatusOK, body: `{"status":"ok"}`},
		{name: "older version", status: http.StatusOK, body: `{"collection_control_version":0,"native_identity_selectors":false}`},
		{name: "not implemented", status: http.StatusNotImplemented, body: `{}`},
	} {
		t.Run(caps.name, func(t *testing.T) {
			m := newMockAgent(t)
			m.capsStatus, m.capsBody = caps.status, caps.body
			dispatcher := newTestDispatcher(t, m, 0)
			target := ControlTarget{Endpoint: m.server.URL, SchedulerType: "condor", ClusterName: "c", ClusterTag: "t", NativeJobID: "12.34", Slot: "slot1_2", Owner: "alice", Collectors: []string{"cpumem_collector"}}
			for call := 1; call <= 2; call++ {
				result, err := dispatcher.Dispatch(context.Background(), target)
				if err != nil {
					t.Fatalf("legacy dispatch failed: %v", err)
				}
				if result.Contract != ControlContractLegacy || !result.Accepted() {
					t.Fatalf("call %d: unexpected result %+v", call, result)
				}
			}
			if got := len(m.collections()); got != 0 {
				t.Fatalf("native route used for old agent: %d", got)
			}
			legacies := m.legacies()
			if len(legacies) != 2 {
				t.Fatalf("legacy payloads = %d, want 2", len(legacies))
			}
			for _, sent := range legacies {
				assertNoInternalIDFields(t, sent)
				if sent["JobID"] != float64(1234) {
					t.Fatalf("legacy baseline JobID (frozen TAP digit concat) lost: %+v", sent)
				}
				if sent["opt"] != "add" {
					t.Fatalf("legacy opt lost: %+v", sent)
				}
				if want := []any{"cpumem_collector"}; !reflect.DeepEqual(sent["Lens"], want) {
					t.Fatalf("legacy collector mapping lost: %v", sent["Lens"])
				}
				attr, _ := sent["sub_attr"].(map[string]any)
				if attr["cluster_id"] != float64(12) || attr["proc_id"] != float64(34) || attr["owner"] != "alice" {
					t.Fatalf("legacy typed identity lost: %+v", attr)
				}
			}
			if probes := m.probes(); probes != 1 {
				t.Fatalf("capability probe repeated for old agent: %d", probes)
			}
		})
	}
}

// A35：409/503/超时/鉴权失败都不得降级；后续调用继续走新契约。
func TestControlDispatchDoesNotDowngradeOnOperationalErrors(t *testing.T) {
	tests := []struct {
		name           string
		prepare        func(m *mockAgent, dispatcher **ControlDispatcher)
		recoverPrepare func(m *mockAgent)
	}{
		{
			name: "stale revision 409",
			prepare: func(m *mockAgent, _ **ControlDispatcher) {
				m.collectionStatus = http.StatusConflict
				m.collectionBody = `{"status":"error","code":"stale_revision"}`
			},
			recoverPrepare: func(m *mockAgent) {
				m.collectionStatus = http.StatusOK
				m.collectionBody = `{"status":"accepted"}`
			},
		},
		{
			name: "service unavailable 503",
			prepare: func(m *mockAgent, _ **ControlDispatcher) {
				m.collectionStatus = http.StatusServiceUnavailable
				m.collectionBody = `{"status":"error"}`
			},
			recoverPrepare: func(m *mockAgent) {
				m.collectionStatus = http.StatusOK
				m.collectionBody = `{"status":"accepted"}`
			},
		},
		{
			name: "timeout",
			prepare: func(m *mockAgent, dispatcher **ControlDispatcher) {
				m.collectionDelay = 200 * time.Millisecond
				*dispatcher = newTestDispatcher(t, m, 30*time.Millisecond)
			},
			recoverPrepare: func(m *mockAgent) {
				m.collectionDelay = 0
			},
		},
		{
			name: "capability probe fails",
			prepare: func(m *mockAgent, _ **ControlDispatcher) {
				m.capsStatus = http.StatusInternalServerError
				m.capsBody = `{"status":"error"}`
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMockAgent(t)
			dispatcher := newTestDispatcher(t, m, 0)
			tt.prepare(m, &dispatcher)
			target := ControlTarget{Endpoint: m.server.URL, SchedulerType: "condor", ClusterName: "c", ClusterTag: "t", NativeJobID: "12.34", Slot: "slot1_2", Collectors: []string{"cpumem_collector"}}
			if _, err := dispatcher.Dispatch(context.Background(), target); err == nil {
				t.Fatal("operational failure was silently accepted")
			}
			if got := len(m.legacies()); got != 0 {
				t.Fatalf("downgraded to legacy on %s: %d payloads", tt.name, got)
			}
			if tt.recoverPrepare == nil {
				return
			}
			tt.recoverPrepare(m)
			result, err := dispatcher.Dispatch(context.Background(), target)
			if err != nil {
				t.Fatalf("retry did not use the new contract: %v", err)
			}
			if result.Contract != ControlContractNative {
				t.Fatalf("retry contract = %s, want native", result.Contract)
			}
			if got := len(m.legacies()); got != 0 {
				t.Fatalf("retry downgraded to legacy: %d", got)
			}
		})
	}
}

// 能力缓存必须在“显式不支持路由”响应后失效，否则升级后的 Agent 永远拿不到新契约。
func TestCapabilityCacheInvalidatesAfterUnsupportedRoute(t *testing.T) {
	m := newMockAgent(t)
	m.collectionStatus = http.StatusNotFound
	m.collectionBody = `{"status":"error","message":"no such route"}`
	dispatcher := newTestDispatcher(t, m, 0)
	target := ControlTarget{Endpoint: m.server.URL, SchedulerType: "slurm", ClusterName: "c", ClusterTag: "t", NativeJobID: "67890", StepID: "0", Collectors: []string{"cpumem_collector"}}
	for call := 1; call <= 2; call++ {
		result, err := dispatcher.Dispatch(context.Background(), target)
		if err != nil {
			t.Fatalf("call %d failed: %v", call, err)
		}
		if result.Contract != ControlContractLegacy {
			t.Fatalf("call %d contract = %s, want legacy", call, result.Contract)
		}
	}
	if got := len(m.collections()); got != 2 {
		t.Fatalf("native attempts = %d, want 2 (cache must be invalidated)", got)
	}
	if got := len(m.legacies()); got != 2 {
		t.Fatalf("legacy payloads = %d, want 2", got)
	}
	if got := m.probes(); got != 2 {
		t.Fatalf("capability probes = %d, want 2 after invalidation", got)
	}
	// 失效后重新探测到“不支持”时不再尝试新路由。
	m.mu.Lock()
	m.collectionStatus = http.StatusOK
	m.capsStatus = http.StatusNotFound
	m.mu.Unlock()
	if _, err := dispatcher.Dispatch(context.Background(), target); err != nil {
		t.Fatalf("third call failed: %v", err)
	}
	if got := len(m.collections()); got != 2 {
		t.Fatalf("unsupported agent still probed the new route: %d", got)
	}
	if got := len(m.legacies()); got != 3 {
		t.Fatalf("legacy payloads = %d, want 3", got)
	}
}

// 业务 not_found（Core 没有该实例，Trigger 归一化为 404）不是“路由缺失”：
// 请求带 ensure_registered 时补发一次旧载荷，且不得失效能力缓存——Agent 仍
// 支持原生契约，只是这条作业还没登记。
func TestNativeBusinessNotFoundFallsBackWithoutInvalidatingCapabilities(t *testing.T) {
	m := newMockAgent(t)
	m.collectionStatus = http.StatusNotFound
	m.collectionBody = `{"code":"not_found","message":"no active instance for native job"}`
	dispatcher := newTestDispatcher(t, m, 0)
	target := ControlTarget{Endpoint: m.server.URL, SchedulerType: "condor", ClusterName: "c", ClusterTag: "t", NativeJobID: "12.34", Slot: "slot1_2", Collectors: []string{"cpumem_collector"}}
	for call := 1; call <= 2; call++ {
		result, err := dispatcher.Dispatch(context.Background(), target)
		if err != nil {
			t.Fatalf("call %d failed: %v", call, err)
		}
		if result.Contract != ControlContractLegacy {
			t.Fatalf("call %d contract = %s, want legacy", call, result.Contract)
		}
	}
	if got := len(m.collections()); got != 2 {
		t.Fatalf("native attempts = %d, want 2", got)
	}
	if got := len(m.legacies()); got != 2 {
		t.Fatalf("legacy payloads = %d, want 2", got)
	}
	if got := m.probes(); got != 1 {
		t.Fatalf("business not_found must not invalidate capabilities: probes = %d, want 1", got)
	}
}

// 若原生路由返回 200 + 结构化业务错误（不同 Trigger/代理形态），同样按
// not_found + ensure_registered 规则补发一次旧载荷。
func TestNativeNotFoundBodyFallsBackToLegacy(t *testing.T) {
	m := newMockAgent(t)
	m.collectionStatus = http.StatusOK
	m.collectionBody = `{"status":"error","code":"not_found","message":"no active instance"}`
	dispatcher := newTestDispatcher(t, m, 0)
	target := ControlTarget{Endpoint: m.server.URL, SchedulerType: "condor", ClusterName: "c", ClusterTag: "t", NativeJobID: "12.34", Slot: "slot1_2", Collectors: []string{"cpumem_collector"}}
	result, err := dispatcher.Dispatch(context.Background(), target)
	if err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}
	if result.Contract != ControlContractLegacy {
		t.Fatalf("contract = %s, want legacy after not_found body", result.Contract)
	}
	if got := len(m.legacies()); got != 1 {
		t.Fatalf("legacy payloads = %d, want 1", got)
	}
}

// 旧协议无法表达 reset_auto：不得用 opt=add + 空 Lens 假装成功。
func TestLegacyFallbackRejectsOperationsItCannotExpress(t *testing.T) {
	m := newMockAgent(t)
	m.capsStatus = http.StatusNotFound
	dispatcher := newTestDispatcher(t, m, 0)
	target := ControlTarget{Endpoint: m.server.URL, SchedulerType: "condor", ClusterName: "c", ClusterTag: "t", NativeJobID: "12.34", Slot: "slot1_2", Operation: CollectionOperationResetAuto}
	if _, err := dispatcher.Dispatch(context.Background(), target); err == nil {
		t.Fatal("legacy fallback claimed to express reset_auto")
	}
	if got := len(m.legacies()); got != 0 {
		t.Fatalf("reset_auto was rewritten as an add request: %d", got)
	}
}

func TestCapabilityCacheIsBoundedAndExpires(t *testing.T) {
	clock := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	cache := NewCapabilityCache(time.Minute, 3, func() time.Time { return clock })
	for _, endpoint := range []string{"http://node1:7592", "http://node2:7592", "http://node3:7592", "http://node4:7592"} {
		cache.Put(endpoint, AgentCapabilities{CollectionControlVersion: 1, NativeIdentitySelectors: true})
		clock = clock.Add(time.Second)
	}
	if got := cache.Len(); got != 3 {
		t.Fatalf("cache not bounded: %d entries", got)
	}
	cache.Put("http://node5:7592", AgentCapabilities{})
	if got := cache.Len(); got != 3 {
		t.Fatalf("cache grew past limit: %d entries", got)
	}
	cache.Put("http://node6:7592", AgentCapabilities{CollectionControlVersion: 1, NativeIdentitySelectors: true})
	if _, ok := cache.Get("http://node6:7592"); !ok {
		t.Fatal("fresh entry missing")
	}
	clock = clock.Add(2 * time.Minute)
	if _, ok := cache.Get("http://node6:7592"); ok {
		t.Fatal("expired entry still cached")
	}
	cache.Put("http://node7:7592", AgentCapabilities{})
	if got := cache.Len(); got != 1 {
		t.Fatalf("expired entries not purged on write: %d", got)
	}
	cache.Invalidate("http://node7:7592")
	if _, ok := cache.Get("http://node7:7592"); ok {
		t.Fatal("invalidate left the entry behind")
	}
}

func TestNativeJobIdentityKeepsNativeStrings(t *testing.T) {
	tests := []struct {
		name      string
		scheduler string
		jobID     string
		stepID    string
		wantID    string
		wantStep  string
		wantErr   bool
	}{
		{name: "condor verbatim", scheduler: "condor", jobID: "12.34", wantID: "12.34"},
		{name: "condor other split", scheduler: "condor", jobID: "123.4", wantID: "123.4"},
		{name: "condor missing proc", scheduler: "condor", jobID: "12", wantErr: true},
		{name: "condor empty proc", scheduler: "condor", jobID: "12.", wantErr: true},
		{name: "condor three parts", scheduler: "condor", jobID: "1.2.3", wantErr: true},
		{name: "condor with step", scheduler: "condor", jobID: "12.34", stepID: "1", wantErr: true},
		{name: "slurm logical", scheduler: "slurm", jobID: "67890", wantID: "67890"},
		{name: "slurm with zero step", scheduler: "slurm", jobID: "67890.0", wantID: "67890", wantStep: "0"},
		{name: "slurm explicit step", scheduler: "slurm", jobID: "67890", stepID: "batch", wantErr: true},
		{name: "slurm step conflict", scheduler: "slurm", jobID: "67890.3", stepID: "4", wantErr: true},
		{name: "slurm empty", scheduler: "slurm", jobID: "", wantErr: true},
		{name: "unsupported type", scheduler: "k8s", jobID: "1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotID, gotStep, err := NativeJobIdentity(tt.scheduler, tt.jobID, tt.stepID)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("accepted invalid identity %q: %q/%q", tt.jobID, gotID, gotStep)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotID != tt.wantID || gotStep != tt.wantStep {
				t.Fatalf("identity = (%q,%q), want (%q,%q)", gotID, gotStep, tt.wantID, tt.wantStep)
			}
		})
	}
}

func TestBuildCollectionControlRequestValidatesOperation(t *testing.T) {
	base := ControlTarget{Endpoint: "http://node:7592", SchedulerType: "condor", ClusterName: "c", NativeJobID: "12.34", Slot: "slot1_2"}
	tests := []struct {
		name    string
		target  ControlTarget
		wantErr bool
	}{
		{name: "set with collectors", target: func() ControlTarget {
			target := base
			target.Collectors = []string{"cpumem_collector"}
			return target
		}()},
		{name: "set without collectors", target: base, wantErr: true},
		{name: "missing cluster", target: func() ControlTarget {
			target := base
			target.Collectors = []string{"cpumem_collector"}
			target.ClusterName = ""
			return target
		}(), wantErr: true},
		{name: "reset_auto omits collectors", target: func() ControlTarget {
			target := base
			target.Operation = CollectionOperationResetAuto
			return target
		}()},
		{name: "reset_auto rejects collectors", target: func() ControlTarget {
			target := base
			target.Operation = CollectionOperationResetAuto
			target.Collectors = []string{"cpumem_collector"}
			return target
		}(), wantErr: true},
		{name: "blank collector", target: func() ControlTarget {
			target := base
			target.Collectors = []string{""}
			return target
		}(), wantErr: true},
		{name: "bad endpoint", target: func() ControlTarget {
			target := base
			target.Collectors = []string{"cpumem_collector"}
			target.Endpoint = "ftp://node"
			return target
		}(), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request, err := BuildCollectionControlRequest(tt.target)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("invalid target accepted: %+v", request)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.target.Operation == CollectionOperationResetAuto {
				if request.Collectors != nil {
					t.Fatalf("reset_auto must omit collectors: %+v", request.Collectors)
				}
				return
			}
			if request.Collectors == nil || len(*request.Collectors) != 1 {
				t.Fatalf("collectors lost: %+v", request.Collectors)
			}
			if !request.EnsureRegistered || request.Scope != CollectionScopeInstance {
				t.Fatalf("request defaults wrong: %+v", request)
			}
		})
	}
}

// A34：普通触发的完整链路（注册中心 -> Agent）同样发送原生选择器，
// 采集器仍按注册中心别名映射为节点侧实例名。
func TestTriggerDirectCollectionPreservesAliasesAndNativeIdentity(t *testing.T) {
	agent := newMockAgent(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{{"service_id": "node1", "host": "node1", "base_url": agent.server.URL, "status": "healthy"}})
	}))
	defer registry.Close()
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"clusters": []any{map[string]any{"cluster_name": "c", "cluster_type": "condor", "tags": []string{"t"}, "enabled": true, "extra": map[string]any{"es_url": "http://es.invalid"}}}, "total": 1})
	}))
	defer management.Close()
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"collectors":[{"name":"cpumem","agent_name":"cpumem_collector","aliases":[{"alias":"cpu","es_field":"data.summary.cpuPercent"}]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	collectors, err := model.LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Registry: collectors, ServiceRegistryURL: registry.URL, ServiceRegistryTimeout: time.Second}
	manager := cluster.NewManager(management.URL, time.Minute)
	if err := manager.InitialFetch(context.Background()); err != nil {
		t.Fatalf("cluster metadata fetch failed: %v", err)
	}
	svc := NewCollectionService(cfg, manager)
	response, err := svc.TriggerDirectCollection(context.Background(), &model.DirectTriggerCollectionRequest{
		ClusterName: "c", ClusterTag: "t", JobID: "12.34", Collector: "cpumem", Node: "node1", Slot: "slot1_2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != "success" {
		t.Fatalf("trigger failed: %+v", response)
	}
	sent := agent.requireCollectionBodies(t, 1)[0]
	selector, _ := sent["selector"].(map[string]any)
	if selector["JobNativeID"] != "12.34" || selector["clusterName"] != "c" || selector["clusterTag"] != "t" || selector["scheduler_type"] != "condor" {
		t.Fatalf("native selector lost: %+v", sent)
	}
	if want := []any{"cpumem_collector"}; !reflect.DeepEqual(sent["collectors"], want) {
		t.Fatalf("collector alias mapping lost: %v", sent["collectors"])
	}
	assertNoFabricatedInternalID(t, sent)
}

// Slurm 多节点直连：每个节点各下发一次，JobInfo 携带完整 NodeList，
// 与单节点 Condor 共用同一入口但按节点数聚合响应。
func TestTriggerDirectCollectionSlurmMultiNode(t *testing.T) {
	agent := newMockAgent(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			{"service_id": "node1", "host": "node1", "base_url": agent.server.URL, "status": "healthy"},
			{"service_id": "node2", "host": "node2", "base_url": agent.server.URL, "status": "healthy"},
		})
	}))
	defer registry.Close()
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"clusters": []any{map[string]any{"cluster_name": "IHEPSlurm", "cluster_type": "slurm", "tags": []string{"slurm_cluster_2"}, "enabled": true, "extra": map[string]any{"es_url": "http://es.invalid"}}}, "total": 1})
	}))
	defer management.Close()
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"collectors":[{"name":"cpumem","agent_name":"cpumem_collector"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	collectors, err := model.LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Registry: collectors, ServiceRegistryURL: registry.URL, ServiceRegistryTimeout: time.Second}
	manager := cluster.NewManager(management.URL, time.Minute)
	if err := manager.InitialFetch(context.Background()); err != nil {
		t.Fatalf("cluster metadata fetch failed: %v", err)
	}
	svc := NewCollectionService(cfg, manager)

	response, err := svc.TriggerDirectCollection(context.Background(), &model.DirectTriggerCollectionRequest{
		ClusterName: "IHEPSlurm", ClusterTag: "slurm_cluster_2", JobID: "711508", Collector: "cpumem",
		Node: "node1", Nodes: []string{"node1", "node2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != "success" || response.NodeName != "node1" {
		t.Fatalf("response=%+v", response)
	}
	info, ok := response.JobInfo.(*model.SlurmJobInfo)
	if !ok {
		t.Fatalf("job info type=%T", response.JobInfo)
	}
	if info.NodeName != "node1" || info.NodeList != "node1,node2" {
		t.Fatalf("job info=%+v", info)
	}
	bodies := agent.requireCollectionBodies(t, 2)
	for _, sent := range bodies {
		selector, _ := sent["selector"].(map[string]any)
		if selector["scheduler_type"] != "slurm" || selector["JobNativeID"] != "711508" {
			t.Fatalf("native selector lost: %+v", sent)
		}
		if want := []any{"cpumem_collector"}; !reflect.DeepEqual(sent["collectors"], want) {
			t.Fatalf("collector alias mapping lost: %v", sent["collectors"])
		}
	}
}

// TestTriggerDirectCollectionClassifiesAgentReply 验证 Spectra 不再把
// Agent 的 accepted 一律当成“已触发”：durable binding 未变化时返回
// already_monitoring，Agent 的失败原因原样进入 message。
func TestTriggerDirectCollectionClassifiesAgentReply(t *testing.T) {
	t.Run("native unchanged", func(t *testing.T) {
		agent := newMockAgent(t)
		agent.collectionBody = `{"status":"accepted","targets":[{"changed":false,"errors":[]}]}`
		svc := newDirectCollectionService(t, agent, "c", "condor", "t", "node1")
		response, err := svc.TriggerDirectCollection(context.Background(), &model.DirectTriggerCollectionRequest{
			ClusterName: "c", ClusterTag: "t", JobID: "12.34", Collector: "cpumem", Node: "node1", Slot: "slot1_2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !response.AlreadyMonitoring || response.Changed || response.Status != "success" {
			t.Fatalf("response=%+v", response)
		}
		if !strings.Contains(response.Message, "already monitoring") {
			t.Fatalf("message=%q", response.Message)
		}
	})

	t.Run("legacy duplicate", func(t *testing.T) {
		agent := newMockAgent(t)
		agent.capsBody = `{"inventory_version":1}`
		agent.legacyBody = `{"status":"success","duplicate_observation":true}`
		svc := newDirectCollectionService(t, agent, "c", "condor", "t", "node1")
		response, err := svc.TriggerDirectCollection(context.Background(), &model.DirectTriggerCollectionRequest{
			ClusterName: "c", ClusterTag: "t", JobID: "12.34", Collector: "cpumem", Node: "node1", Slot: "slot1_2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !response.AlreadyMonitoring || response.Changed || response.Status != "success" {
			t.Fatalf("response=%+v", response)
		}
	})

	t.Run("native not converged warning", func(t *testing.T) {
		agent := newMockAgent(t)
		agent.collectionBody = `{"status":"accepted","targets":[{"changed":false,"errors":[{"code":"not_converged","message":"runtime has not applied the desired set yet"}]}]}`
		svc := newDirectCollectionService(t, agent, "c", "condor", "t", "node1")
		response, err := svc.TriggerDirectCollection(context.Background(), &model.DirectTriggerCollectionRequest{
			ClusterName: "c", ClusterTag: "t", JobID: "12.34", Collector: "cpumem", Node: "node1", Slot: "slot1_2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if response.AlreadyMonitoring || response.Status != "success" {
			t.Fatalf("response=%+v", response)
		}
		if len(response.Warnings) != 1 || !strings.Contains(response.Warnings[0], "not_converged") {
			t.Fatalf("warnings=%v", response.Warnings)
		}
	})

	t.Run("native error reason", func(t *testing.T) {
		agent := newMockAgent(t)
		agent.collectionBody = `{"status":"error","code":"invalid_request","message":"collectors must not be empty"}`
		svc := newDirectCollectionService(t, agent, "c", "condor", "t", "node1")
		response, err := svc.TriggerDirectCollection(context.Background(), &model.DirectTriggerCollectionRequest{
			ClusterName: "c", ClusterTag: "t", JobID: "12.34", Collector: "cpumem", Node: "node1", Slot: "slot1_2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if response.Status != "failed" || !strings.Contains(response.Message, "collectors must not be empty") {
			t.Fatalf("response=%+v", response)
		}
	})
}

func newDirectCollectionService(t *testing.T, agent *mockAgent, clusterName, clusterType, tag, node string) *CollectionService {
	t.Helper()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{{
			"service_id": node, "host": node, "base_url": agent.server.URL, "status": "healthy",
		}})
	}))
	t.Cleanup(registry.Close)
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"clusters": []any{map[string]any{
				"cluster_name": clusterName, "cluster_type": clusterType,
				"tags": []string{tag}, "enabled": true,
				"extra": map[string]any{"es_url": "http://es.invalid"},
			}},
			"total": 1,
		})
	}))
	t.Cleanup(management.Close)
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"collectors":[{"name":"cpumem","agent_name":"cpumem_collector"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	collectors, err := model.LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Registry: collectors, ServiceRegistryURL: registry.URL, ServiceRegistryTimeout: time.Second}
	manager := cluster.NewManager(management.URL, time.Minute)
	if err := manager.InitialFetch(context.Background()); err != nil {
		t.Fatalf("cluster metadata fetch failed: %v", err)
	}
	return NewCollectionService(cfg, manager)
}

func assertNoFabricatedInternalID(t *testing.T, body map[string]any) {
	t.Helper()
	for key := range collectFieldNames(body) {
		switch key {
		case "JobID", "job_id_internal", "internal_job_id":
			t.Fatalf("fabricated internal ID field %q in payload: %+v", key, body)
		}
	}
}

// assertNoInternalIDFields 旧载荷允许携带冻结 TAP 基线语义的 JobID（旧 Agent
// 注册键），但仍不得出现 Spectra 自造的内部 ID 字段。
func assertNoInternalIDFields(t *testing.T, body map[string]any) {
	t.Helper()
	for key := range collectFieldNames(body) {
		switch key {
		case "job_id_internal", "internal_job_id":
			t.Fatalf("fabricated internal ID field %q in payload: %+v", key, body)
		}
	}
}

func collectFieldNames(value any) map[string]bool {
	names := map[string]bool{}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			names[key] = true
			for nested := range collectFieldNames(child) {
				names[nested] = true
			}
		}
	case []any:
		for _, child := range typed {
			for nested := range collectFieldNames(child) {
				names[nested] = true
			}
		}
	}
	return names
}

func TestParseAgentCapabilitiesPrefersDBSchemaVersion(t *testing.T) {
	caps := parseAgentCapabilities(map[string]any{
		"inventory_version":          1,
		"collection_control_version": 1,
		"native_identity_selectors":  true,
		"db_schema_version":          "3",
		"schema_version":             "legacy",
	})
	if caps.SchemaVersion != "3" {
		t.Fatalf("expected primary db_schema_version, got %q", caps.SchemaVersion)
	}
	legacy := parseAgentCapabilities(map[string]any{"schema_version": "2"})
	if legacy.SchemaVersion != "2" {
		t.Fatalf("expected legacy schema_version alias to work, got %q", legacy.SchemaVersion)
	}
}
