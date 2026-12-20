package vizapi

// group_dimensions_test.go group_dimensions 与 scheduler_groups 的 API wire 契约测试。
// 权威：docs/superpowers/specs/2026-11-04-scheduler-group-dimensions-design.md。
// 覆盖 self / admin-all / admin-proxy 三范围与 running_jobs_live 行透传；
// admin-all 走真实 scheduler→AdminJob→adminJobRow 编排；旧 by_group / group
// 字段语义保持不变。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/joblens/tap/internal/config"
)

// overviewGroupClassad 带 RealGroup/AcctGroup 的 RUNNING classad（restd 小写键形态）。
func overviewGroupClassad(clusterID int, owner, jobType, realGroup, acctGroup, remotehost string, qdate int) map[string]any {
	return map[string]any{
		"clusterid": clusterID, "procid": 0, "owner": owner, "qdate": qdate,
		"jobstatus": 2, "hepjob_jobtype": jobType, "hepjob_realgroup": realGroup,
		"acctgroup": acctGroup, "remotehost": remotehost,
	}
}

// self 范围（用户路径）：wire 暴露三新键，RealGroup 默认、两维独立计数、
// 缺行不跨字段补值；旧 by_group 语义不变。
func TestClusterOverviewSelfCarriesGroupDimensions(t *testing.T) {
	rows := overviewJobRows()
	// 行 0/1/2：juno/juno/cms；行 3（IDLE）/行 4（HOLDING）不进分布。
	// 给 RUNNING 行补 scheduler_groups：juno 双源，cms 仅 AcctGroup。
	rows[0]["scheduler_groups"] = map[string]any{"scheduler": "condor", "condor_real_group": "juno", "condor_acct_group": "BES.juno.default"}
	rows[1]["scheduler_groups"] = map[string]any{"scheduler": "condor", "condor_real_group": "juno", "condor_acct_group": "BES.juno.default"}
	rows[2]["scheduler_groups"] = map[string]any{"scheduler": "condor", "condor_acct_group": "cms.prod"}
	r := newTestRouter(t, nil, func(h *jobHandler) { withOverviewJobs(h, rows) })
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c1")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["scheduler_type"] != "condor" {
		t.Fatalf("scheduler_type=%v want condor", data["scheduler_type"])
	}
	if data["default_group_dimension"] != "condor_real_group" {
		t.Fatalf("default_group_dimension=%v want condor_real_group", data["default_group_dimension"])
	}
	dims, ok := data["group_dimensions"].([]any)
	if !ok || len(dims) != 2 {
		t.Fatalf("condor 应有两个维度：%#v", data["group_dimensions"])
	}
	// real 维：covered=2（两行 juno）、cms 行缺失不补 → missing=1。
	real := dims[0].(map[string]any)
	if real["id"] != "condor_real_group" || real["source"] != "HepJob_RealGroup" || real["label"] == "" {
		t.Fatalf("real 维=%v", real)
	}
	if real["total"] != float64(3) || real["covered_count"] != float64(2) || real["missing_count"] != float64(1) || real["other_count"] != float64(0) {
		t.Fatalf("real 维计数=%v", real)
	}
	// acct 维：三行全有 → covered=3。
	acct := dims[1].(map[string]any)
	if acct["id"] != "condor_acct_group" || acct["source"] != "AcctGroup" {
		t.Fatalf("acct 维=%v", acct)
	}
	if acct["total"] != float64(3) || acct["covered_count"] != float64(3) || acct["missing_count"] != float64(0) {
		t.Fatalf("acct 维计数=%v", acct)
	}
	// 旧 by_group 仍按历史 HepJob_RealGroup 直读：juno×2 / cms×1 不变。
	byGroup := nameCountItems(t, data["by_group"])
	assertNameCount(t, "by_group", byGroup, 0, "juno", 2)
	assertNameCount(t, "by_group", byGroup, 1, "cms", 1)
}

// admin-all 范围走真实链路（scheduler mapper → AdminJob → adminJobRow → 聚合）：
// 仅 AcctGroup 有值的行计入 acct 维、real 维 honest missing。
func TestClusterOverviewAdminAllCarriesGroupDimensions(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := overviewRESTDServer(t, map[string][]map[string]any{
		"tagA": {
			overviewGroupClassad(1, "alice", "jupyter", "juno", "BES.juno.default", "slot1@nodeA.example.com", 1000),
			overviewGroupClassad(2, "bob", "simulation", "", "cms.prod", "slot1@nodeA.example.com", 1001),
		},
	})
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := overviewAdminRouter(t, cfg, map[string]string{"dev-group": "tagA"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["scheduler_type"] != "condor" {
		t.Fatalf("scheduler_type=%v want condor", data["scheduler_type"])
	}
	dims, ok := data["group_dimensions"].([]any)
	if !ok || len(dims) != 2 {
		t.Fatalf("condor 应有两个维度：%#v", data["group_dimensions"])
	}
	real := dims[0].(map[string]any)
	if real["id"] != "condor_real_group" || real["covered_count"] != float64(1) || real["missing_count"] != float64(1) {
		t.Fatalf("real 维应只计 juno（bob 不从 AcctGroup 补值）：%v", real)
	}
	acct := dims[1].(map[string]any)
	if acct["id"] != "condor_acct_group" || acct["covered_count"] != float64(2) {
		t.Fatalf("acct 维应覆盖两行：%v", acct)
	}
	// 旧 by_group：bob 行无 HepJob_RealGroup → 不产生空桶也不补值。
	byGroup := nameCountItems(t, data["by_group"])
	if len(byGroup) != 1 || byGroup[0]["name"] != "juno" {
		t.Fatalf("by_group 应只含 juno：%#v", byGroup)
	}
}

// admin 代查（proxy）：同一 wire 三新键随目标用户范围收窄。
func TestClusterOverviewAdminProxyCarriesGroupDimensions(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := overviewRESTDServer(t, map[string][]map[string]any{
		"tagA": {overviewGroupClassad(1, "alice", "jupyter", "juno", "BES.juno.default", "slot1@nodeA.example.com", 1000)},
		"tagB": {overviewGroupClassad(3, "bob", "simulation", "", "cms.prod", "slot1@nodeB.example.com", 1002)},
	})
	defer srv.Close()
	groupsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "S00", "data": map[string]any{"groups": []any{"g-b"}}})
	}))
	defer groupsSrv.Close()

	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	cfg.Viz.UserGroupsURL = groupsSrv.URL
	cfg.Viz.AuthServiceSecret = "sec"
	r := overviewAdminRouter(t, cfg, map[string]string{"g-a": "tagA", "g-b": "tagB"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c&target_username=bob")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["total"] != float64(1) {
		t.Fatalf("代查应只含 bob：total=%v", data["total"])
	}
	if data["scheduler_type"] != "condor" {
		t.Fatalf("scheduler_type=%v", data["scheduler_type"])
	}
	dims, ok := data["group_dimensions"].([]any)
	if !ok || len(dims) != 2 {
		t.Fatalf("代查响应应含两个维度：%#v", data["group_dimensions"])
	}
	acct := dims[1].(map[string]any)
	if acct["covered_count"] != float64(1) {
		t.Fatalf("acct 维=%v", acct)
	}
}

// 来源截断（partial）与新维度并存：partial 如实透出，维度只计已获得行。
func TestClusterOverviewGroupDimensionsPreservePartial(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "10000")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if r.URL.Path == "/v1/jobs/tagB" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		payload := []any{map[string]any{"classad": overviewGroupClassad(1, "alice", "jupyter", "juno", "BES.juno.default", "slot1@nodeA.example.com", 1000)}}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "dev"
	r := overviewAdminRouter(t, cfg, map[string]string{"dev-group": "tagA"}, srv.URL)
	code, body := doGet(t, r, "/api/v2/joblens/cluster_overview?cluster_name=c")
	if code != http.StatusOK {
		t.Fatalf("部分失败应 200：code=%d body=%v", code, body)
	}
	data := dataObject(t, body)
	if data["partial"] != true {
		t.Fatalf("partial=%v want true", data["partial"])
	}
	dims, ok := data["group_dimensions"].([]any)
	if !ok || len(dims) != 2 {
		t.Fatalf("partial 响应应含两个维度：%#v", data["group_dimensions"])
	}
	if dims[0].(map[string]any)["total"] != float64(1) {
		t.Fatalf("维度 total 只计已获得行：%v", dims[0])
	}
}

// running_jobs_live 行携带 scheduler_groups；无 metadata 行键缺席且旧 group 值不变。
func TestRunningJobsLiveCarriesSchedulerGroups(t *testing.T) {
	rows := liveJobRows()
	rows[0]["scheduler_groups"] = map[string]any{"scheduler": "condor", "condor_real_group": "juno", "condor_acct_group": "BES.juno.default"}
	fake := &fakeLive{}
	r := newLiveRouter(t, rows, fake)
	code, body := doGet(t, r, "/api/v2/joblens/running_jobs_live?cluster_name=c1")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	got := liveResponseRows(t, body)
	if len(got) != 2 {
		t.Fatalf("RUNNING 行应 2 条：%d", len(got))
	}
	groups, ok := got[0]["scheduler_groups"].(map[string]any)
	if !ok {
		t.Fatalf("行 0 缺少 scheduler_groups：%v", got[0]["scheduler_groups"])
	}
	if groups["scheduler"] != "condor" || groups["condor_real_group"] != "juno" {
		t.Fatalf("行 0 scheduler_groups=%v", groups)
	}
	if _, ok := got[1]["scheduler_groups"]; ok {
		t.Fatalf("无 metadata 行不应出现 scheduler_groups：%v", got[1])
	}
	if got[0]["group"] != "juno" || got[1]["group"] != "cms" {
		t.Fatalf("旧 group 字段语义不变：%v / %v", got[0]["group"], got[1]["group"])
	}
}
