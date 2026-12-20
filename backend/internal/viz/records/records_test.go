package records

// records_test.go 移植 legacy/backend/tests/test_record_service.py 的断言：
// 幂等添加、admin 代记归属、是否已记录、用户记录列表，并补充可空序列化与
// user_groups 过滤（这两点在本服务的 Python 契约中真实生效）。

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/joblens/tap/internal/store"
)

// newTestService 打开临时 SQLite 库并返回记录服务。
func newTestService(t *testing.T) *Service {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "records.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewService(st)
}

// jobInfo 构造作业信息（对齐 test_record_service.py 的 _job_info）。
func jobInfo(overrides map[string]any) map[string]any {
	base := map[string]any{
		"jobId":            "1.0",
		"owner":            "alice",
		"nodeIp":           "node01",
		"startTime":        "2026-08-23 10:00:00",
		"monitorStartTime": "2026-08-23 10:05:00",
	}
	for key, value := range overrides {
		base[key] = value
	}
	return base
}

func TestAddRecordCreatesThenIdempotent(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	first, err := svc.AddRecord(ctx, AddParams{
		Username: "alice", JobInfo: jobInfo(nil), ClusterName: "c",
	})
	if err != nil {
		t.Fatalf("first AddRecord: %v", err)
	}
	if !first.Created || first.RecordID == 0 {
		t.Fatalf("first=%+v want created with id", first)
	}

	second, err := svc.AddRecord(ctx, AddParams{
		Username: "alice", JobInfo: jobInfo(nil), ClusterName: "c",
	})
	if err != nil {
		t.Fatalf("second AddRecord: %v", err)
	}
	if second.Created {
		t.Fatalf("second.Created=true，幂等失败: %+v", second)
	}

	records, err := svc.GetUserRecords(ctx, "alice", false, "", nil)
	if err != nil {
		t.Fatalf("GetUserRecords: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records=%d want 1（重复调用不得新增）", len(records))
	}
}

func TestAddRecordAdminUsesTgtUsername(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	_, err := svc.AddRecord(ctx, AddParams{
		Username: "admin", IsAdmin: true, TgtUsername: "bob",
		JobInfo: jobInfo(map[string]any{"owner": "bob"}), ClusterName: "c",
	})
	if err != nil {
		t.Fatalf("AddRecord: %v", err)
	}

	bobRecorded, err := svc.IsJobRecorded(ctx, "bob", "1.0", "c", nil)
	if err != nil {
		t.Fatalf("IsJobRecorded(bob): %v", err)
	}
	if !bobRecorded {
		t.Fatal("bob 应可见该记录")
	}
	adminRecorded, err := svc.IsJobRecorded(ctx, "admin", "1.0", "c", nil)
	if err != nil {
		t.Fatalf("IsJobRecorded(admin): %v", err)
	}
	if adminRecorded {
		t.Fatal("admin 不应以自身身份查到该记录")
	}
}

func TestIsJobRecordedFalseWhenAbsent(t *testing.T) {
	svc := newTestService(t)
	recorded, err := svc.IsJobRecorded(context.Background(), "alice", "999.0", "c", nil)
	if err != nil {
		t.Fatalf("IsJobRecorded: %v", err)
	}
	if recorded {
		t.Fatal("不存在的作业应为 false")
	}
}

func TestGetUserRecordsReturnsList(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	if _, err := svc.AddRecord(ctx, AddParams{
		Username: "alice", JobInfo: jobInfo(map[string]any{"jobId": "2.0"}), ClusterName: "c",
	}); err != nil {
		t.Fatalf("AddRecord: %v", err)
	}

	records, err := svc.GetUserRecords(ctx, "alice", false, "", nil)
	if err != nil {
		t.Fatalf("GetUserRecords: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("len=%d want 1", len(records))
	}
	if records[0]["jobId"] != "2.0" {
		t.Fatalf("jobId=%v want 2.0", records[0]["jobId"])
	}
	// 逐键对齐 Python dict(row)：9 列齐全。
	for _, key := range []string{"id", "owner", "jobId", "cluster_name", "nodeIp",
		"startTime", "monitorStartTime", "created_at", "user_groups"} {
		if _, ok := records[0][key]; !ok {
			t.Fatalf("缺少键 %q: %#v", key, records[0])
		}
	}
	if records[0]["created_at"] == nil {
		t.Fatal("created_at 应非空")
	}
}

func TestGetUserRecordsOrdersByMonitorStartTimeDesc(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	if _, err := svc.AddRecord(ctx, AddParams{
		Username:    "alice",
		JobInfo:     jobInfo(map[string]any{"jobId": "old", "monitorStartTime": "2026-08-23 10:05:00"}),
		ClusterName: "c",
	}); err != nil {
		t.Fatalf("AddRecord(old): %v", err)
	}
	if _, err := svc.AddRecord(ctx, AddParams{
		Username:    "alice",
		JobInfo:     jobInfo(map[string]any{"jobId": "new", "monitorStartTime": "2026-08-23 12:00:00"}),
		ClusterName: "c",
	}); err != nil {
		t.Fatalf("AddRecord(new): %v", err)
	}

	records, err := svc.GetUserRecords(ctx, "alice", false, "", nil)
	if err != nil {
		t.Fatalf("GetUserRecords: %v", err)
	}
	if len(records) != 2 || records[0]["jobId"] != "new" || records[1]["jobId"] != "old" {
		t.Fatalf("排序错误: %#v", records)
	}
}

func TestGetUserRecordsFiltersByUserGroups(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	if _, err := svc.AddRecord(ctx, AddParams{
		Username: "alice", JobInfo: jobInfo(map[string]any{"jobId": "1.0"}),
		ClusterName: "c", UserGroupsList: []string{"juno"},
	}); err != nil {
		t.Fatalf("AddRecord(juno): %v", err)
	}
	if _, err := svc.AddRecord(ctx, AddParams{
		Username: "alice", JobInfo: jobInfo(map[string]any{"jobId": "2.0"}),
		ClusterName: "c", UserGroupsList: []string{"lhaaso"},
	}); err != nil {
		t.Fatalf("AddRecord(lhaaso): %v", err)
	}

	group := "juno"
	records, err := svc.GetUserRecords(ctx, "alice", false, "", &group)
	if err != nil {
		t.Fatalf("GetUserRecords: %v", err)
	}
	if len(records) != 1 || records[0]["jobId"] != "1.0" {
		t.Fatalf("user_groups 过滤错误: %#v", records)
	}
}

func TestGetUserRecordsAdminUsesTarget(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	if _, err := svc.AddRecord(ctx, AddParams{
		Username: "bob", JobInfo: jobInfo(map[string]any{"owner": "bob", "jobId": "3.0"}),
		ClusterName: "c",
	}); err != nil {
		t.Fatalf("AddRecord: %v", err)
	}

	// admin 代查 bob → 命中；非 admin 传 tgt_username 被忽略（越权防护）。
	adminRecords, err := svc.GetUserRecords(ctx, "admin", true, "bob", nil)
	if err != nil {
		t.Fatalf("GetUserRecords(admin): %v", err)
	}
	if len(adminRecords) != 1 {
		t.Fatalf("admin 代查应命中 bob 的 1 条记录: %#v", adminRecords)
	}
	nonAdmin, err := svc.GetUserRecords(ctx, "alice", false, "bob", nil)
	if err != nil {
		t.Fatalf("GetUserRecords(alice): %v", err)
	}
	if len(nonAdmin) != 0 {
		t.Fatalf("非 admin 不得代查他人记录: %#v", nonAdmin)
	}
}

func TestAddRecordNullableSerialization(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	// nodeIp 显式 null：键存在故通过必填校验，落库为 NULL，序列化为 JSON null。
	if _, err := svc.AddRecord(ctx, AddParams{
		Username:    "alice",
		JobInfo:     jobInfo(map[string]any{"nodeIp": nil}),
		ClusterName: "c",
	}); err != nil {
		t.Fatalf("AddRecord: %v", err)
	}
	records, err := svc.GetUserRecords(ctx, "alice", false, "", nil)
	if err != nil {
		t.Fatalf("GetUserRecords: %v", err)
	}
	if records[0]["nodeIp"] != nil {
		t.Fatalf("nodeIp=%#v want nil", records[0]["nodeIp"])
	}
	if records[0]["user_groups"] != "" {
		t.Fatalf("user_groups=%#v want 空串", records[0]["user_groups"])
	}
}

func TestAddRecordMissingRequiredField(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	_, err := svc.AddRecord(ctx, AddParams{
		Username:    "alice",
		JobInfo:     jobInfo(map[string]any{"startTime": nil, "monitorStartTime": nil}),
		ClusterName: "c",
	})
	_ = err // 键存在但值为 null → 仍落库（见可空序列化测试）
	if err != nil {
		t.Fatalf("键存在值为 null 不应报错: %v", err)
	}

	deleteInfo := jobInfo(nil)
	delete(deleteInfo, "monitorStartTime")
	if _, err := svc.AddRecord(ctx, AddParams{
		Username: "bob", JobInfo: deleteInfo, ClusterName: "c",
	}); err == nil {
		t.Fatal("缺少 monitorStartTime 应报错")
	}
}

func TestFindRecordReturnsNilWhenAbsent(t *testing.T) {
	svc := newTestService(t)
	record, err := svc.FindRecord(context.Background(), "alice", "999.0", "c", nil)
	if err != nil {
		t.Fatalf("FindRecord: %v", err)
	}
	if record != nil {
		t.Fatalf("不存在应返回 nil: %#v", record)
	}
}
