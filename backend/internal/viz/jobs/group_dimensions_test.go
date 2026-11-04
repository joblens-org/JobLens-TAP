package jobs

// group_dimensions_test.go cluster_overview 组维度聚合与 wire 契约测试。
// 权威：docs/superpowers/specs/2026-11-04-scheduler-group-dimensions-design.md。
// 维度对象：id/label/source/items/total/covered_count/missing_count/other_count；
// items 仅 RUNNING、count 降序 / name 升序、Top20；covered 为全桶非空行数；
// sum(items)+other_count+missing_count=total；default 看整张授权快照、不是逐行
// fallback；旧 by_group 语义保持不变。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/scheduler"
)

// condorGroupClassad 构造带可选 RealGroup/AcctGroup 的 condor classad
// （status 2=RUNNING、1=IDLE，与 restd 语义一致）。
func condorGroupClassad(clusterID int, owner, realGroup, acctGroup string, qdate int, status int64) map[string]any {
	classad := map[string]any{
		"clusterid": clusterID, "procid": 0, "owner": owner, "qdate": qdate,
		"jobstatus": status, "hepjob_jobtype": "t",
	}
	if realGroup != "" {
		classad["hepjob_realgroup"] = realGroup
	}
	if acctGroup != "" {
		classad["acctgroup"] = acctGroup
	}
	return classad
}

// Overview wire 新增 scheduler_type / default_group_dimension / group_dimensions
// （RED 阶段以序列化键断言，避免只看到编译错；GREEN 后由维度断言细化）。
func TestOverviewWireAddsSchedulerGroupDimensions(t *testing.T) {
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{
		"s1": {condorGroupClassad(1, "alice", "physics", "BES.physics.default", 1000, 2)},
	})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	got, err := svc.Overview(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["scheduler_type"] == nil {
		t.Fatal("cluster_overview wire 缺少 scheduler_type")
	}
	if wire["default_group_dimension"] == nil {
		t.Fatal("cluster_overview wire 缺少 default_group_dimension")
	}
	if wire["group_dimensions"] == nil {
		t.Fatal("cluster_overview wire 缺少 group_dimensions")
	}
	// wire 深断言：RealGroup 默认、两维独立。
	if got.SchedulerType != "condor" {
		t.Fatalf("SchedulerType=%q want condor", got.SchedulerType)
	}
	if got.DefaultGroupDimension != "condor_real_group" {
		t.Fatalf("DefaultGroupDimension=%q", got.DefaultGroupDimension)
	}
	if len(got.GroupDimensions) != 2 {
		t.Fatalf("condor 应有两个维度：%+v", got.GroupDimensions)
	}
}

// groupDim 断言辅助：按 id 取维度。
func groupDimByID(t *testing.T, dims []GroupDistribution, id string) GroupDistribution {
	t.Helper()
	for _, dim := range dims {
		if dim.ID == id {
			return dim
		}
	}
	t.Fatalf("缺少维度 %s：%+v", id, dims)
	return GroupDistribution{}
}

// 计数等式（brief Step 3 场景 1）：24 个单作业 AcctGroup + 1 个缺失 RUNNING
// => total 25 / covered 24 / items 20 / other 4 / missing 1；sum+other+missing=total。
func TestBuildGroupDimensionsCondorCountEquation(t *testing.T) {
	rows := make([]map[string]any, 0, 25)
	for i := 1; i <= 24; i++ {
		rows = append(rows, map[string]any{
			"jobId": fmt.Sprintf("%d.0", i), "jobStatus": "RUNNING",
			"scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "condor", CondorAcctGroup: fmt.Sprintf("acct-%02d", i)},
		})
	}
	rows = append(rows, map[string]any{"jobId": "25.0", "jobStatus": "RUNNING"})
	_, _, dims := BuildGroupDimensions("condor", rows)
	acct := groupDimByID(t, dims, GroupDimensionCondorAcctGroup)
	if acct.Total != 25 || acct.CoveredCount != 24 || acct.MissingCount != 1 || acct.OtherCount != 4 {
		t.Fatalf("计数等式失败：total=%d covered=%d missing=%d other=%d", acct.Total, acct.CoveredCount, acct.MissingCount, acct.OtherCount)
	}
	if len(acct.Items) != 20 {
		t.Fatalf("items 应 Top20：%d", len(acct.Items))
	}
	summed := 0
	for _, item := range acct.Items {
		summed += item.Count
	}
	if summed+acct.OtherCount+acct.MissingCount != acct.Total {
		t.Fatalf("sum(items)+other+missing != total：%d+%d+%d != %d", summed, acct.OtherCount, acct.MissingCount, acct.Total)
	}
	// 缺失行不应产生空名桶。
	for _, item := range acct.Items {
		if item.Name == "" {
			t.Fatalf("空名桶必须跳过：%+v", acct.Items)
		}
	}
}

// 默认维度看整张授权快照、不是逐行 fallback（brief Step 3 场景 2）：
// RealGroup 某行有值 → 默认 condor_real_group；另一些行仅有 AcctGroup 时在
// RealGroup 维 honest missing，不跨字段补值。仅 AcctGroup 有值 → 默认
// condor_acct_group；全缺 → 回退 condor_real_group。非 RUNNING 行也参与默认选择。
func TestBuildGroupDimensionsCondorDefaultSelection(t *testing.T) {
	rows := []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "condor", CondorAcctGroup: "BES.a.default"}},
		{"jobId": "2.0", "jobStatus": "RUNNING", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "condor", CondorRealGroup: "physics"}},
		{"jobId": "3.0", "jobStatus": "IDLE", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "condor", CondorAcctGroup: "BES.b.default"}},
	}
	_, def, dims := BuildGroupDimensions("condor", rows)
	if def != GroupDimensionCondorRealGroup {
		t.Fatalf("任一行 RealGroup 非空即默认 real 维：%q", def)
	}
	real := groupDimByID(t, dims, GroupDimensionCondorRealGroup)
	if real.Total != 2 || real.CoveredCount != 1 || real.MissingCount != 1 {
		t.Fatalf("real 维不跨字段补值：total=%d covered=%d missing=%d", real.Total, real.CoveredCount, real.MissingCount)
	}
	// 仅 AcctGroup 有值 → 默认 acct 维；RealGroup 维全缺回退 real。
	_, def, _ = BuildGroupDimensions("condor", []map[string]any{
		{"jobId": "1.0", "jobStatus": "RUNNING", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "condor", CondorAcctGroup: "BES.a.default"}},
	})
	if def != GroupDimensionCondorAcctGroup {
		t.Fatalf("仅 AcctGroup 有值应默认 acct 维：%q", def)
	}
	// 全缺（含空快照）→ 回退 condor_real_group；空队列仍返回两维。
	_, def, dims = BuildGroupDimensions("condor", nil)
	if def != GroupDimensionCondorRealGroup || len(dims) != 2 {
		t.Fatalf("空快照应回退 real 维且仍返回两维：%q %+v", def, dims)
	}
	for _, dim := range dims {
		if dim.Total != 0 || dim.CoveredCount != 0 || dim.MissingCount != 0 || dim.OtherCount != 0 || dim.Items == nil {
			t.Fatalf("空快照维度应为零计数且 items 非 nil：%+v", dim)
		}
	}
}

// Slurm：恒默认 slurm_unix_group（brief Step 3 场景 3）——group_name 全缺时
// 默认维空、account 在另一维显示；GID 0 是有效桶 "0"，缺失 GID missing；
// 非 RUNNING 行不进任何维度。
func TestBuildGroupDimensionsSlurmDimsAndGID(t *testing.T) {
	rows := []map[string]any{
		{"jobId": "1", "jobStatus": "RUNNING", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "slurm", SlurmAccount: "gpupwa"}},
		{"jobId": "2", "jobStatus": "RUNNING", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "slurm", SlurmAccount: "gpupwa", SlurmGroupID: intPtr(0)}},
		{"jobId": "3", "jobStatus": "RUNNING", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "slurm", SlurmAccount: "other", SlurmGroupID: intPtr(290)}},
		{"jobId": "4", "jobStatus": "IDLE", "scheduler_groups": scheduler.JobGroupMetadata{Scheduler: "slurm", SlurmAccount: "idle-acct", SlurmGroupName: "not-counted"}},
	}
	_, def, dims := BuildGroupDimensions("slurm", rows)
	if def != GroupDimensionSlurmUnixGroup {
		t.Fatalf("slurm 恒默认 unix 组名：%q", def)
	}
	if len(dims) != 3 {
		t.Fatalf("slurm 应有三个维度：%+v", dims)
	}
	unix := groupDimByID(t, dims, GroupDimensionSlurmUnixGroup)
	if unix.Source != "group_name" || unix.Total != 3 || unix.CoveredCount != 0 || unix.MissingCount != 3 {
		t.Fatalf("group_name 全缺时默认维空：%+v", unix)
	}
	acct := groupDimByID(t, dims, GroupDimensionSlurmAccount)
	if acct.CoveredCount != 3 || len(acct.Items) != 2 || acct.Items[0] != (NameCount{"gpupwa", 2}) || acct.Items[1] != (NameCount{"other", 1}) {
		t.Fatalf("account 维独立计数：%+v", acct)
	}
	gid := groupDimByID(t, dims, GroupDimensionSlurmUnixGID)
	if gid.Source != "group_id" || gid.CoveredCount != 2 || gid.MissingCount != 1 {
		t.Fatalf("gid 维计数：%+v", gid)
	}
	if len(gid.Items) != 2 || gid.Items[0] != (NameCount{"0", 1}) || gid.Items[1] != (NameCount{"290", 1}) {
		t.Fatalf("GID 0 应为有效桶 \"0\"：%+v", gid.Items)
	}
	// legacy 行（无 metadata）在所有维 missing。
	_, _, dims = BuildGroupDimensions("slurm", []map[string]any{{"jobId": "9", "jobStatus": "RUNNING"}})
	for _, dim := range dims {
		if dim.CoveredCount != 0 || dim.MissingCount != 1 {
			t.Fatalf("legacy 行应全部 missing：%+v", dim)
		}
	}
	// 未知类型不产出伪维度。
	typed, def, dims := BuildGroupDimensions("unknown", rows)
	if typed != "unknown" || def != "" || len(dims) != 0 {
		t.Fatalf("未知类型应返回空维度：%q %q %+v", typed, def, dims)
	}
}

func intPtr(v int64) *int64 { return &v }

// slurm 集群（真实 Manager + restd admin 链）的 Overview：scheduler_type=slurm、
// 三个维度、adminJobRow 携带的 metadata 被聚合消费。
func TestOverviewSlurmClusterGroupDimensions(t *testing.T) {
	metas := []model.ClusterMeta{{Name: "first", Type: "slurm", Tags: []string{"a"}, Enabled: true, Extra: map[string]any{"es_url": "http://unused"}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/clusters/scheme":
			_ = json.NewEncoder(w).Encode(model.ManagementAPIResponse{Clusters: metas})
		case strings.HasSuffix(r.URL.Path, "/nodes"):
			_, _ = w.Write([]byte(`{"nodes":[],"errors":[]}`))
		default:
			_, _ = w.Write([]byte(`{"jobs":[{"job_id":7,"user_name":"alice","submit_time":1700000000,"job_state":["RUNNING"],"nodes":"","account":"gpupwa","group_name":"physics","group_id":290},{"job_id":8,"user_name":"bob","submit_time":1700000001,"job_state":["RUNNING"],"nodes":"","account":"gpupwa"}],"errors":[]}`))
		}
	}))
	defer server.Close()
	manager := cluster.NewManager(server.URL, time.Hour)
	if err := manager.InitialFetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	svc := NewService(&config.Config{Viz: config.VizConfig{SlurmBackend: "restd", SlurmRestdBaseURL: server.URL}}, manager, nil)
	got, err := svc.Overview(context.Background(), AllJobsParams{ClusterName: "first", Username: "alice", IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.SchedulerType != "slurm" || got.DefaultGroupDimension != GroupDimensionSlurmUnixGroup {
		t.Fatalf("type=%q default=%q", got.SchedulerType, got.DefaultGroupDimension)
	}
	if len(got.GroupDimensions) != 3 {
		t.Fatalf("slurm 应有三个维度：%+v", got.GroupDimensions)
	}
	unix := groupDimByID(t, got.GroupDimensions, GroupDimensionSlurmUnixGroup)
	if unix.Total != 2 || unix.CoveredCount != 1 || unix.MissingCount != 1 || unix.Items[0] != (NameCount{"physics", 1}) {
		t.Fatalf("unix 组维：%+v", unix)
	}
	acct := groupDimByID(t, got.GroupDimensions, GroupDimensionSlurmAccount)
	if acct.CoveredCount != 2 || acct.Items[0] != (NameCount{"gpupwa", 2}) {
		t.Fatalf("account 维：%+v", acct)
	}
	gid := groupDimByID(t, got.GroupDimensions, GroupDimensionSlurmUnixGID)
	if gid.CoveredCount != 1 || gid.Items[0] != (NameCount{"290", 1}) {
		t.Fatalf("gid 维：%+v", gid)
	}
	// 旧 by_group 读 HepJob_RealGroup：Slurm admin 行该字段本就为空
	//（adminSlurmJob 不做 account 兼容补值，Spec「不偷偷补成 account」），
	// 保持既有行为不变。
	if len(got.ByGroup) != 0 {
		t.Fatalf("by_group=%+v want 空（legacy 行为不变）", got.ByGroup)
	}
}

// 空队列（condor）：Overview 仍按已解析集群类型返回两维零计数维度。
func TestOverviewEmptyQueueStillReturnsDimensions(t *testing.T) {
	srv, _ := allJobsTestServer(t, map[string][]map[string]any{"s1": {}})
	svc := newAllJobsTestService(t, srv.URL, []string{"s1"})
	got, err := svc.Overview(context.Background(), AllJobsParams{ClusterName: "c", Username: "alice", Groups: []string{"g-a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.SchedulerType != "condor" || got.DefaultGroupDimension != GroupDimensionCondorRealGroup {
		t.Fatalf("type=%q default=%q", got.SchedulerType, got.DefaultGroupDimension)
	}
	if len(got.GroupDimensions) != 2 {
		t.Fatalf("condor 应有两个维度：%+v", got.GroupDimensions)
	}
	for _, dim := range got.GroupDimensions {
		if dim.Total != 0 || dim.CoveredCount != 0 || dim.MissingCount != 0 || dim.OtherCount != 0 || dim.Items == nil {
			t.Fatalf("空队列维度应为零计数：%+v", dim)
		}
	}
}

// adminJobRow / adminScopedJob 透传：scheduler_groups 同键同构写入行；
// legacy 构造值不写入该键。
func TestAdminJobRowCarriesSchedulerGroups(t *testing.T) {
	rc := condorRC([]string{"s1"})
	scoped := adminScopedJob(rc, "s1", scheduler.AdminJob{
		JobID: "7.0", Owner: "alice", Status: "RUNNING", HepRealGroup: "physics",
		Groups: scheduler.JobGroupMetadata{Scheduler: "condor", CondorRealGroup: "physics", CondorAcctGroup: "BES.physics.default"},
	})
	if scoped.Groups == nil || scoped.Groups.CondorAcctGroup != "BES.physics.default" {
		t.Fatalf("adminScopedJob 应透传 Groups：%+v", scoped.Groups)
	}
	row := adminJobRow(scoped)
	meta, ok := row["scheduler_groups"].(scheduler.JobGroupMetadata)
	if !ok || meta.CondorAcctGroup != "BES.physics.default" {
		t.Fatalf("adminJobRow 应写入 typed scheduler_groups：%v", row["scheduler_groups"])
	}
	// legacy 行（无 metadata）不写键。
	row = adminJobRow(adminScopedJob(rc, "s1", scheduler.AdminJob{JobID: "8.0", Owner: "bob", Status: "RUNNING"}))
	if _, ok := row["scheduler_groups"]; ok {
		t.Fatal("无 metadata 不应写 scheduler_groups 键")
	}
}

// jobs.AdminJob 的 admin API wire 序列化（admin/overview /jobs 行内嵌该结构）：
// 有 metadata 出现 scheduler_groups 对象，nil 缺席（不产生 {"scheduler":""} 噪声）。
func TestAdminJobJSONSchedulerGroupsWire(t *testing.T) {
	withGroups := AdminJob{JobID: "7.0", HepRealGroup: "physics", Groups: &scheduler.JobGroupMetadata{Scheduler: "condor", CondorRealGroup: "physics", CondorAcctGroup: "BES.physics.default"}}
	encoded, err := json.Marshal(withGroups)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	groups, ok := wire["scheduler_groups"].(map[string]any)
	if !ok || groups["condor_acct_group"] != "BES.physics.default" {
		t.Fatalf("admin wire 缺少 scheduler_groups：%v", wire["scheduler_groups"])
	}
	encoded, err = json.Marshal(AdminJob{JobID: "8.0"})
	if err != nil {
		t.Fatal(err)
	}
	var legacyWire map[string]any
	if err := json.Unmarshal(encoded, &legacyWire); err != nil {
		t.Fatal(err)
	}
	if _, ok := legacyWire["scheduler_groups"]; ok {
		t.Fatalf("nil Groups 不应出现在 admin wire：%v", legacyWire["scheduler_groups"])
	}
}
