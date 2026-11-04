// job_groups_test.go scheduler_groups 字段归一契约测试（Condor/Slurm 差异组字段）。
// 权威：docs/superpowers/specs/2026-11-04-scheduler-group-dimensions-design.md。
// 源字段原值保留；仅判断空白时 TrimSpace；GID 可选非负整数、0 有效、缺失/非法
// 不折叠为 0；不从旧 HepJob_RealGroup 猜调度器；普通 Slurm account 兼容映射不变。
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

// rawWire 把 mapper Raw 序列化回 JSON 对象，对齐前端面实际收到的 wire 形态。
func rawWire(t *testing.T, raw map[string]any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

// groupWire 取行内 scheduler_groups 对象（缺失即失败）。
func groupWire(t *testing.T, wire map[string]any) map[string]any {
	t.Helper()
	value, ok := wire["scheduler_groups"].(map[string]any)
	if !ok {
		t.Fatalf("missing explicit source groups: scheduler_groups=%v", wire["scheduler_groups"])
	}
	return value
}

// slurmGroupFixture 构造最小 Slurm 作业（状态显式标注：生产 620004 为 PENDING，
// 此处状态为合成，仅供 mapper 断言）。
func slurmGroupFixture(groupID any) map[string]any {
	raw := map[string]any{
		"job_id": float64(620004), "user_name": "wzycc", "job_state": []any{"RUNNING"},
		"submit_time": float64(1789600000), "account": "gpupwa",
		"group_name": "physics", "group_id": groupID,
	}
	if groupID == nil {
		delete(raw, "group_id")
	}
	return raw
}

// 普通 Condor：双源同时有值时 AcctGroup 不应丢，也不能覆盖旧 HepJob_RealGroup。
func TestCondorClassadCarriesBothGroupSources(t *testing.T) {
	j := mapCondorClassad(map[string]any{"clusterid": float64(1), "procid": float64(0), "hepjob_realgroup": "physics", "acctgroup": "BES.physics.default"}, "schedd")
	wire := rawWire(t, j.Raw)
	groups := groupWire(t, wire)
	if groups["scheduler"] != "condor" {
		t.Fatalf("scheduler=%v want condor", groups["scheduler"])
	}
	if groups["condor_real_group"] != "physics" {
		t.Fatalf("condor_real_group=%v want physics", groups["condor_real_group"])
	}
	if groups["condor_acct_group"] != "BES.physics.default" {
		t.Fatalf("AcctGroup 应保留完整原值（不截层级）：%v", groups["condor_acct_group"])
	}
	if wire["HepJob_RealGroup"] != "physics" {
		t.Fatal("legacy group changed")
	}
}

// 仅单源有值：另一维 omitempty 缺席；空白值视为缺失且不改写原值。
func TestCondorClassadGroupSourcesOmittedWhenBlankOrMissing(t *testing.T) {
	j := mapCondorClassad(map[string]any{"clusterid": float64(1), "procid": float64(0), "acctgroup": "   "}, "schedd")
	groups := groupWire(t, rawWire(t, j.Raw))
	if _, ok := groups["condor_acct_group"]; ok {
		t.Fatalf("空白 AcctGroup 应视为缺失：%v", groups["condor_acct_group"])
	}
	if _, ok := groups["condor_real_group"]; ok {
		t.Fatalf("缺失 RealGroup 不应有键：%v", groups["condor_real_group"])
	}
	if groups["scheduler"] != "condor" {
		t.Fatalf("scheduler=%v want condor", groups["scheduler"])
	}
	j = mapCondorClassad(map[string]any{"clusterid": float64(1), "procid": float64(0), "acctgroup": " BES.physics.default "}, "schedd")
	groups = groupWire(t, rawWire(t, j.Raw))
	if groups["condor_acct_group"] != " BES.physics.default " {
		t.Fatalf("非空值必须原样保留（不 TrimSpace 改写）：%v", groups["condor_acct_group"])
	}
}

// Slurm：account/group_name/group_id 三源分立；旧 HepJob_RealGroup 仍为 account
// 兼容值，不被新字段覆盖。
func TestSlurmJobCarriesThreeGroupSources(t *testing.T) {
	j := mapSlurmJob(slurmGroupFixture(float64(290)))
	groups := groupWire(t, rawWire(t, j.Raw))
	if groups["scheduler"] != "slurm" {
		t.Fatalf("scheduler=%v want slurm", groups["scheduler"])
	}
	if groups["slurm_account"] != "gpupwa" || groups["slurm_group_name"] != "physics" || groups["slurm_group_id"] != float64(290) {
		t.Fatalf("slurm groups=%v", groups)
	}
	if wire := rawWire(t, j.Raw); wire["HepJob_RealGroup"] != "gpupwa" {
		t.Fatalf("普通 Slurm 旧 account 兼容映射不变：%v", wire["HepJob_RealGroup"])
	}
}

// GID 0 是有效值：wire 必须出现数字 0（指针非 nil），不是 null / 缺席。
func TestSlurmJobGroupIDZeroIsValid(t *testing.T) {
	j := mapSlurmJob(slurmGroupFixture(float64(0)))
	groups := groupWire(t, rawWire(t, j.Raw))
	if got, ok := groups["slurm_group_id"].(float64); !ok || got != 0 {
		t.Fatalf("GID 0 应为有效 0：%v", groups["slurm_group_id"])
	}
}

// 非法 GID 一律缺失：null/负数/小数/bool/非法字符串不得折叠成 0；整数字符串接受。
func TestSlurmJobIllegalGIDNeverBecomesZero(t *testing.T) {
	cases := []struct {
		name string
		gid  any
	}{
		{"null", nil}, {"negative", float64(-5)}, {"fraction", float64(29.5)},
		{"bool", true}, {"text", "abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := mapSlurmJob(slurmGroupFixture(tc.gid))
			groups := groupWire(t, rawWire(t, j.Raw))
			if _, ok := groups["slurm_group_id"]; ok {
				t.Fatalf("非法 GID %v 不得出现在 wire：%v", tc.gid, groups["slurm_group_id"])
			}
		})
	}
	// group_id 键整体缺失同样无键。
	j := mapSlurmJob(slurmGroupFixture(nil))
	if _, ok := groupWire(t, rawWire(t, j.Raw))["slurm_group_id"]; ok {
		t.Fatal("缺失 GID 不应有键")
	}
	// 整数字符串接受（与 safeInt 容忍字符串形态的既有语义一致）。
	j = mapSlurmJob(slurmGroupFixture("290"))
	if got := groupWire(t, rawWire(t, j.Raw))["slurm_group_id"]; got != float64(290) {
		t.Fatalf("整数字符串 GID 应接受为 290：%v", got)
	}
}

// CLI 数据路由复用同一 mapper：condor_q -json（CamelCase）小写化后 AcctGroup
// 同样进入 metadata，不复制 fallback 逻辑。
func TestCondorCLIUserJobsCarrySchedulerGroups(t *testing.T) {
	original := execCommand
	t.Cleanup(func() { execCommand = original })
	execCommand = func(_ context.Context, _ []string, name string, _ ...string) ([]byte, error) {
		if name != "condor_q" {
			return nil, errors.New("unexpected command")
		}
		return []byte(`[{"ClusterId":1,"ProcId":0,"Owner":"wzycc","JobStatus":2,"QDate":1789600000,"HepJob_RealGroup":"physics","AcctGroup":"BES.physics.default"}]`), nil
	}
	p := NewCondorCLIProvider()
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs=%+v err=%v", jobs, err)
	}
	groups := groupWire(t, rawWire(t, jobs[0].Raw))
	if groups["condor_real_group"] != "physics" || groups["condor_acct_group"] != "BES.physics.default" {
		t.Fatalf("CLI 路由应复用同一 mapper：%v", groups)
	}
}

// 普通 RESTD projection 增加 AcctGroup（不增加 AccountingGroup）。
func TestCondorUserProjectionIncludesAcctGroup(t *testing.T) {
	if !strings.Contains(condorUserProjection, "AcctGroup") {
		t.Fatalf("普通 projection 缺少 AcctGroup：%s", condorUserProjection)
	}
	if strings.Contains(condorUserProjection, "AccountingGroup") {
		t.Fatalf("不得新增 AccountingGroup 投影：%s", condorUserProjection)
	}
}

// admin RESTD projection 增加 AcctGroup（不增加 AccountingGroup）。
func TestCondorAdminProjectionIncludesAcctGroup(t *testing.T) {
	if !strings.Contains(adminCondorProjection, "AcctGroup") {
		t.Fatalf("admin projection 缺少 AcctGroup：%s", adminCondorProjection)
	}
	if strings.Contains(adminCondorProjection, "AccountingGroup") {
		t.Fatalf("不得新增 AccountingGroup 投影：%s", adminCondorProjection)
	}
}

// ---- GREEN：typed AdminJob / GroupMetadataFromRow / 筛选独立性 ----

// admin mapper 填充 Groups：Condor 双源 / Slurm 三源分立，证据校验不受影响。
func TestAdminJobsCarrySchedulerGroups(t *testing.T) {
	condorRaw := map[string]any{"clusterid": float64(7), "procid": float64(0), "owner": "alice", "qdate": float64(1700000000), "jobstatus": float64(2), "hepjob_realgroup": "physics", "acctgroup": "BES.physics.default"}
	job, err := adminCondorJob(condorRaw)
	if err != nil {
		t.Fatal(err)
	}
	if job.Groups.Scheduler != "condor" || job.Groups.CondorRealGroup != "physics" || job.Groups.CondorAcctGroup != "BES.physics.default" {
		t.Fatalf("condor admin Groups=%+v", job.Groups)
	}
	// 双源缺失：scheduler 仍为 condor，两维 omitempty 缺席（零值字符串）。
	job, err = adminCondorJob(map[string]any{"clusterid": float64(7), "procid": float64(0), "owner": "alice", "qdate": float64(1700000000), "jobstatus": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	if job.Groups.Scheduler != "condor" || job.Groups.CondorRealGroup != "" || job.Groups.CondorAcctGroup != "" {
		t.Fatalf("缺源 admin Groups=%+v", job.Groups)
	}

	slurmRaw := map[string]any{"job_id": float64(620004), "user_name": "wzycc", "submit_time": float64(1700000000), "job_state": []any{"PENDING"}, "nodes": "", "account": "gpupwa", "group_name": "physics", "group_id": float64(290)}
	job, err = adminSlurmJob(slurmRaw)
	if err != nil {
		t.Fatal(err)
	}
	if job.Groups.Scheduler != "slurm" || job.Groups.SlurmAccount != "gpupwa" || job.Groups.SlurmGroupName != "physics" || job.Groups.SlurmGroupID == nil || *job.Groups.SlurmGroupID != 290 {
		t.Fatalf("slurm admin Groups=%+v", job.Groups)
	}
	// GID 0 指针非 nil；非法 GID 为 nil。
	job, err = adminSlurmJob(map[string]any{"job_id": float64(7), "user_name": "bob", "submit_time": float64(1700000000), "job_state": []any{"RUNNING"}, "nodes": "", "group_id": float64(0)})
	if err != nil {
		t.Fatal(err)
	}
	if job.Groups.SlurmGroupID == nil || *job.Groups.SlurmGroupID != 0 {
		t.Fatalf("GID 0 应为非 nil 指针：%+v", job.Groups.SlurmGroupID)
	}
	job, err = adminSlurmJob(map[string]any{"job_id": float64(7), "user_name": "bob", "submit_time": float64(1700000000), "job_state": []any{"RUNNING"}, "nodes": "", "group_id": true})
	if err != nil {
		t.Fatal(err)
	}
	if job.Groups.SlurmGroupID != nil {
		t.Fatalf("bool GID 应为 nil：%+v", job.Groups.SlurmGroupID)
	}
}

// GroupMetadataFromRow：typed 值与 JSON roundtrip 值均可读取；缺失/未知调度器/
// 仅旧 HepJob_RealGroup 的行返回零值（不从旧兼容字段猜调度器）。
func TestGroupMetadataFromRowReadsTypedAndRoundtrip(t *testing.T) {
	typed := JobGroupMetadata{Scheduler: "condor", CondorRealGroup: "physics", CondorAcctGroup: "BES.physics.default"}
	row := map[string]any{"jobId": "1.0", "scheduler_groups": typed}
	if got := GroupMetadataFromRow(row); got != typed {
		t.Fatalf("typed=%+v want %+v", got, typed)
	}
	// JSON roundtrip：经 Marshal/Unmarshal 后为 map[string]any。
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var roundtripped map[string]any
	if err := json.Unmarshal(encoded, &roundtripped); err != nil {
		t.Fatal(err)
	}
	if got := GroupMetadataFromRow(roundtripped); got != typed {
		t.Fatalf("roundtrip=%+v want %+v", got, typed)
	}
	// slurm roundtrip 含 GID 数字还原。
	slurmRow := map[string]any{"scheduler_groups": map[string]any{"scheduler": "slurm", "slurm_account": "gpupwa", "slurm_group_name": "physics", "slurm_group_id": json.Number("290")}}
	got := GroupMetadataFromRow(slurmRow)
	if got.Scheduler != "slurm" || got.SlurmAccount != "gpupwa" || got.SlurmGroupID == nil || *got.SlurmGroupID != 290 {
		t.Fatalf("slurm roundtrip=%+v", got)
	}
	// 零值形态：无键 / scheduler 缺失 / 仅旧 HepJob_RealGroup。
	for name, r := range map[string]map[string]any{
		"no_key":        {"jobId": "1.0"},
		"no_scheduler":  {"scheduler_groups": map[string]any{"condor_real_group": "physics"}},
		"legacy_only":   {"jobId": "1.0", "HepJob_RealGroup": "physics"},
		"empty_pointer": {"scheduler_groups": (*JobGroupMetadata)(nil)},
	} {
		if got := GroupMetadataFromRow(r); got != (JobGroupMetadata{}) {
			t.Fatalf("%s 应返回零值：%+v", name, got)
		}
	}
}

// GID 解析补充分支：json.Number 非法 / 巨大 float64 溢出拒绝。
func TestSlurmGroupIDValueEdgeCases(t *testing.T) {
	for name, value := range map[string]any{
		"json_number_fraction": json.Number("29.5"),
		"json_number_text":     json.Number("abc"),
		"overflow":             float64(1) * 1e30,
		"nan":                  math.NaN(),
	} {
		if got := slurmGroupIDValue(value); got != nil {
			t.Fatalf("%s 应为 nil：%v", name, *got)
		}
	}
}

// 旧 RealGroup 筛选不受 metadata 影响：仍按 HepRealGroup 精确匹配，
// scheduler_groups 不参与筛选（Spec：不用于可见性、tag 路由或筛选）。
func TestAdminFilterIgnoresGroupMetadata(t *testing.T) {
	snapshot := AdminSnapshot{Jobs: []AdminJob{
		{JobID: "1.0", HepRealGroup: "juno", Groups: JobGroupMetadata{Scheduler: "condor", CondorRealGroup: "juno", CondorAcctGroup: "BES.juno.default"}},
		{JobID: "2.0", HepRealGroup: "", Groups: JobGroupMetadata{Scheduler: "condor", CondorAcctGroup: "BES.cms.default"}},
	}}
	filtered := filterAdminSnapshot(snapshot, AdminJobFilter{RealGroup: "juno"})
	if len(filtered.Jobs) != 1 || filtered.Jobs[0].JobID != "1.0" {
		t.Fatalf("筛选仍按 HepRealGroup：%+v", filtered.Jobs)
	}
}
