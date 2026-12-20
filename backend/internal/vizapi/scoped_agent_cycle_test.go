package vizapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/share"
)

func TestAgentProductionCollectTriggerIsWired(t *testing.T) {
	// Given：集群没有采集脚本，真实协调器应在本地报告脚本错误。
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"mine"})})
	token := env.createAgentToken([]string{"ops"}, 168)
	// When：通过真实采集组合调用生产默认回调，不替换 agentCollect。
	response := env.do(http.MethodPost, "/api/v2/agent/"+token+"/collect", map[string]string{"cluster_name": "c", "job_id": "j"}, nil)
	// Then：到达协调器，而不是因未装配回调而失败。
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "script execution failed") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestScopedRelayPreservesActualClusterType(t *testing.T) {
	// Given：Slurm 授权只包含一个 tag。
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmTagged("c")})
	scope, err := env.agent.jobs.AuthorizeJob(context.Background(), jobs.JobAccessRequest{ClusterName: "c", Username: "alice", JobID: "j"})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(context.Background(), authorizedScopeKey{}, scope))
	// When：构造 relay 输入。
	input, err := env.share.relayInput(c, "", "")
	// Then：类型保持 Slurm，查询仍保留授权 tag。
	if err != nil || input.ClusterType != "slurm" {
		t.Fatalf("input=%+v err=%v", input, err)
	}
	refs := share.ClusterRefs(input)
	if len(refs) != 1 || refs[0] != "c:tag" {
		t.Fatalf("refs=%v", refs)
	}
}

type scopedCycleSource struct {
	mu    sync.Mutex
	refs  []string
	specs []service.BranchSpec
}

func (s *scopedCycleSource) Consume(_ context.Context, ref string, specs []service.BranchSpec, _ func([]model.Record) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs = append(s.refs, ref)
	s.specs = append(s.specs, specs...)
	return nil
}

func TestAgentHTTPAuthorizationLifecycle(t *testing.T) {
	// Given：临时 SQLite、双 tag 调度器及仅底层采集触发替身。
	env := newShareFaceEnv(t, "dev", []map[string]any{condorCluster("c", []string{"mine", "foreign"})})
	token := env.createAgentToken([]string{"ops"}, 168)
	var mu sync.Mutex
	live := true
	var triggers []string
	env.agent.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, tag, id string) (*scheduler.Job, error) {
		mu.Lock()
		defer mu.Unlock()
		if id == "legacy" || !live {
			return nil, nil
		}
		owner := "bob"
		if id == "owned" && tag == "mine" {
			owner = "alice"
		}
		return &scheduler.Job{JobID: id, Owner: owner, QueueTime: "2026-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": owner}}, nil
	}
	env.agent.monitor.SetCollectTrigger(func(_ context.Context, cluster, tag, id, collectors string) (*model.TriggerCollectionResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		triggers = append(triggers, cluster+":"+tag+":"+id)
		return &model.TriggerCollectionResponse{Status: "success"}, nil
	})
	source := &scopedCycleSource{}
	env.share.relaySource = source
	if _, err := env.st.AddRecord(context.Background(), store.Record{Owner: "alice", JobID: "legacy", ClusterName: sql.NullString{String: "c", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(env.engine)
	defer server.Close()
	request := func(method, path, body string, want int) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		payload, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want || !json.Valid(payload) {
			t.Fatalf("status=%d body=%s", resp.StatusCode, payload)
		}
	}
	base := "/api/v2/agent/" + token
	// When：实际 HTTP 采集建立可信归属，随后调度器中作业消失。
	request(http.MethodPost, base+"/collect", `{"cluster_name":"c","job_id":"owned","user_groups":["forged"]}`, http.StatusOK)
	grant, err := env.st.GetJobOwnershipGrant(context.Background(), store.JobGrantKey{ClusterName: "c", Tag: "mine", JobID: "owned"})
	if err != nil || grant == nil {
		t.Fatalf("grant=%v err=%v", grant, err)
	}
	request(http.MethodPost, base+"/collect", `{"cluster_name":"c","job_id":"other"}`, http.StatusForbidden)
	mu.Lock()
	live = false
	mu.Unlock()
	request(http.MethodGet, base+"/jobs/c/owned", "", http.StatusOK)
	request(http.MethodGet, base+"/jobs/c/legacy", "", http.StatusForbidden)
	request(http.MethodGet, base+"/jobs/c/other", "", http.StatusForbidden)
	request(http.MethodPost, base+"/collect", `{"cluster_name":"c","job_id":"owned"}`, http.StatusForbidden)
	// Then：历史数据与触发都只限本人 tag，普通记录无法授予权限。
	mu.Lock()
	defer mu.Unlock()
	if len(triggers) != 1 || triggers[0] != "c:mine:owned" {
		t.Fatalf("triggers=%v", triggers)
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	if len(source.refs) != 1 || source.refs[0] != "c:mine" {
		t.Fatalf("refs=%v", source.refs)
	}
	advanced, err := env.st.GetJobOwnershipGrant(context.Background(), store.JobGrantKey{ClusterName: "c", Tag: "mine", JobID: "owned"})
	if err != nil || advanced == nil {
		t.Fatalf("grant=%+v err=%v", advanced, err)
	}
	for _, spec := range source.specs {
		if spec.FullRange || spec.From != advanced.SubmittedAt.Format("2006-01-02T15:04:05.999999999Z07:00") || spec.To != advanced.VerifiedUntil.Format("2006-01-02T15:04:05.999999999Z07:00") {
			t.Fatalf("spec=%+v grant=%+v", spec, advanced)
		}
	}
}
