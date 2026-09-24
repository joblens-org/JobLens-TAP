package store

// store 单元测试：方法语义逐一对照 legacy Python（monitor_db.py / state.py / passwd.py）。
// 时间相关行为通过注入时钟验证（Store.now 为测试接缝）。

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mustOpenTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// fakeClock 可推进的时钟，用于验证过期/锁定等时间语义
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Advance(d time.Duration) {
	c.now = c.now.Add(d)
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
}

func mustAddRecord(t *testing.T, s *Store, rec Record) int64 {
	t.Helper()
	id, err := s.AddRecord(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// ---------------------------------------------------------------- records

// pythonFixtureCopy 将 Python 生成的夹具 DB 拷贝到临时目录，
// 避免测试中的 schema 应用污染仓库内的权威快照。
func pythonFixtureCopy(t *testing.T) string {
	t.Helper()
	src := filepath.Join("testdata", "python-seeded.db")
	dst := filepath.Join(t.TempDir(), "python-seeded.db")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestOpenExistingPythonDB(t *testing.T) {
	// Given: legacy Python 环境生成的测试 DB（见 interop 夹具生成步骤）
	dbPath := pythonFixtureCopy(t)
	// When: Go 打开并查询
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recs, err := s.GetUserRecords(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Then: 能读到 Python 写入的记录
	if len(recs) != 1 || recs[0].JobID != "73992885.0" {
		t.Fatalf("records=%+v", recs)
	}
	if !recs[0].ClusterName.Valid || recs[0].ClusterName.String != "c1" {
		t.Fatalf("cluster_name=%+v", recs[0].ClusterName)
	}
	if recs[0].Note != "" || recs[0].Archived {
		t.Fatalf("旧库迁移默认值异常: %+v", recs[0])
	}
	if ok, err := s.UpdateRecordNote(context.Background(), recs[0].ID, "alice", "旧记录备注"); err != nil || !ok {
		t.Fatalf("迁移后写备注 ok=%v err=%v", ok, err)
	}
	if ok, err := s.UpdateRecordArchive(context.Background(), recs[0].ID, "alice", true); err != nil || !ok {
		t.Fatalf("迁移后归档 ok=%v err=%v", ok, err)
	}
	updated, err := s.GetRecordByID(context.Background(), recs[0].ID)
	if err != nil || updated.Note != "旧记录备注" || !updated.Archived {
		t.Fatalf("迁移后记录=%+v err=%v", updated, err)
	}
}

func TestAddRecordInsertsEachCall(t *testing.T) {
	// Given: 同一 (owner, jobId, cluster) 的两次写入，含 cluster NULL 的形态
	s := mustOpenTemp(t)
	ctx := context.Background()
	for _, rec := range []Record{
		{Owner: "alice", JobID: "1.0", ClusterName: sql.NullString{String: "c1", Valid: true}},
		{Owner: "alice", JobID: "2.0"},
	} {
		// When: 连续写入两次
		id1 := mustAddRecord(t, s, rec)
		id2 := mustAddRecord(t, s, rec)
		// Then: 两次都落库（库层不去重），幂等由上层的 user_groups 感知判定
		if id1 == id2 {
			t.Fatalf("库层不应合并: %d vs %d", id1, id2)
		}
	}
	recs, err := s.GetUserRecords(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 4 {
		t.Fatalf("want 4 records, got %d", len(recs))
	}
	sawNullCluster := false
	for _, rec := range recs {
		if !rec.ClusterName.Valid {
			sawNullCluster = true
		}
	}
	if !sawNullCluster {
		t.Fatal("cluster_name=NULL 的记录应可读回")
	}
}

func TestAddRecordKeepsRowsDifferingByUserGroups(t *testing.T) {
	// Given: 同一 (owner, jobId, cluster) 但 user_groups 不同的记录
	s := mustOpenTemp(t)
	ctx := context.Background()
	base := Record{Owner: "alice", JobID: "3.0", ClusterName: sql.NullString{String: "c1", Valid: true}}
	emptyGroups := base
	emptyGroups.UserGroups = sql.NullString{String: "", Valid: true}
	grouped := base
	grouped.UserGroups = sql.NullString{String: "juno", Valid: true}

	// When: 先写空组，再写 juno 组
	idEmpty := mustAddRecord(t, s, emptyGroups)
	idGrouped := mustAddRecord(t, s, grouped)

	// Then: 两条都在（否则按 juno 组查询可见性会永远落空）
	if idEmpty == idGrouped {
		t.Fatalf("user_groups 不同的记录不应合并: %d vs %d", idEmpty, idGrouped)
	}
	recs, err := s.GetUserRecords(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("want 2 records, got %d", len(recs))
	}
}

func TestAddRecord_thenReadableViaAllGetters(t *testing.T) {
	// Given: 两条不同 monitorStartTime 的记录
	s := mustOpenTemp(t)
	ctx := context.Background()
	older := Record{
		Owner: "alice", JobID: "1.0",
		ClusterName:      sql.NullString{String: "c1", Valid: true},
		NodeIP:           sql.NullString{String: "10.0.0.1", Valid: true},
		StartTime:        sql.NullString{String: "2026-09-18 08:00:00", Valid: true},
		MonitorStartTime: sql.NullString{String: "2026-09-18 08:05:00", Valid: true},
	}
	newer := Record{
		Owner: "alice", JobID: "2.0",
		ClusterName:      sql.NullString{String: "c1", Valid: true},
		NodeIP:           sql.NullString{String: "10.0.0.2", Valid: true},
		StartTime:        sql.NullString{String: "2026-09-18 09:00:00", Valid: true},
		MonitorStartTime: sql.NullString{String: "2026-09-18 09:05:00", Valid: true},
	}
	idOld := mustAddRecord(t, s, older)
	mustAddRecord(t, s, newer)

	// Then: GetRecordByID
	got, err := s.GetRecordByID(ctx, idOld)
	if err != nil || got == nil {
		t.Fatalf("GetRecordByID: %v %+v", err, got)
	}
	if got.Owner != "alice" || got.NodeIP.String != "10.0.0.1" {
		t.Fatalf("record=%+v", got)
	}

	// Then: GetRecordByJobID（无过滤 / owner 过滤 / 错误 owner）
	got, err = s.GetRecordByJobID(ctx, "1.0", RecordQuery{})
	if err != nil || got == nil || got.ID != idOld {
		t.Fatalf("GetRecordByJobID no-filter: %v %+v", err, got)
	}
	got, err = s.GetRecordByJobID(ctx, "1.0", RecordQuery{Owner: "alice"})
	if err != nil || got == nil || got.ID != idOld {
		t.Fatalf("GetRecordByJobID owner-filter: %v %+v", err, got)
	}
	got, err = s.GetRecordByJobID(ctx, "1.0", RecordQuery{Owner: "mallory"})
	if err != nil || got != nil {
		t.Fatalf("GetRecordByJobID wrong-owner should be nil: %v %+v", err, got)
	}

	// Then: GetUserRecords 按 monitorStartTime DESC（新的在前）
	recs, err := s.GetUserRecords(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].JobID != "2.0" || recs[1].JobID != "1.0" {
		t.Fatalf("order wrong: %+v", recs)
	}

	// Then: GetAllRecords
	all, err := s.GetAllRecords(ctx, 1000)
	if err != nil || len(all) != 2 {
		t.Fatalf("GetAllRecords: %v %d", err, len(all))
	}
}

// ---------------------------------------------------------------- canonical groups

// 期望值全部来自 legacy Python 实际输出（backend 环境运行）：
//
//	python3 -c "import json;print(repr(json.dumps(sorted(dict.fromkeys(<输入>)))))"
//
// json.dumps 默认 ensure_ascii=True、separators=(', ', ': ')。
// 该编码是 share_tokens/agent_tokens 跨端 user_groups 查重（字符串相等）的契约。
func TestCanonicalUserGroups_matchesPythonJSONDumps(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		// json.dumps(sorted(dict.fromkeys(['g0','g1','中文组'])))
		{[]string{"g0", "g1", "中文组"}, `["g0", "g1", "\u4e2d\u6587\u7ec4"]`},
		// json.dumps(sorted(dict.fromkeys(['g1','g0','g1'])))
		{[]string{"g1", "g0", "g1"}, `["g0", "g1"]`},
		// json.dumps(sorted(dict.fromkeys([])))
		{nil, `[]`},
		{[]string{}, `[]`},
		// json.dumps(sorted(dict.fromkeys(['中文组'])))
		{[]string{"中文组"}, `["\u4e2d\u6587\u7ec4"]`},
		// json.dumps(sorted(dict.fromkeys(['🎮','a\tb','del\x7f','q"u','x\\y'])))
		{[]string{"🎮", "a\tb", "del\x7f", `q"u`, `x\y`},
			`["a\tb", "del\u007f", "q\"u", "x\\y", "\ud83c\udfae"]`},
		{[]string{"g1"}, `["g1"]`},
	}
	for _, c := range cases {
		if got := canonicalUserGroups(c.in); got != c.want {
			t.Errorf("canonical(%q) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestAgentToken_multiGroupNonASCII_writtenAsPythonCanonical(t *testing.T) {
	// Given/When: 多元素 + 中文组名创建 agent token
	s := mustOpenTemp(t)
	ctx := context.Background()
	at, err := s.UpsertAgentToken(ctx, "alice", []string{"g1", "g0", "中文组"}, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	// Then: user_groups 与 Python json.dumps 逐字节一致（跨端复用查重契约）
	const pyCanonical = `["g0", "g1", "\u4e2d\u6587\u7ec4"]`
	if at.UserGroups != pyCanonical {
		t.Fatalf("agent user_groups=%s want=%s", at.UserGroups, pyCanonical)
	}
}

// ---------------------------------------------------------------- agent tokens

func TestUpsertAgentToken_rotatesTokenAndClearsRevoke(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	t1, err := s.UpsertAgentToken(ctx, "bob", []string{"g1", "g1"}, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	// Given: 已吊销
	if err := s.RevokeAgentToken(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	// When: 再次 upsert
	t2, err := s.UpsertAgentToken(ctx, "bob", []string{"g1"}, 48, false)
	if err != nil {
		t.Fatal(err)
	}
	// Then: token 轮换、revoked 重置、groups 更新
	if t1.Token == t2.Token {
		t.Fatal("token should rotate")
	}
	if t2.Revoked {
		t.Fatal("revoked should be cleared")
	}
	if t2.UserGroups != `["g1"]` {
		t.Fatalf("groups=%q", t2.UserGroups)
	}
	if t2.Username != "bob" {
		t.Fatalf("username=%q", t2.Username)
	}
}

func TestAgentToken_getTouchRevoke(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	created, err := s.UpsertAgentToken(ctx, "bob", []string{"g1"}, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	// When: touch + revoke
	if err := s.TouchAgentToken(ctx, created.Token); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAgentToken(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	// Then: 按 username / token 查询均反映状态
	byName, err := s.GetAgentToken(ctx, "bob")
	if err != nil || byName == nil || !byName.Revoked {
		t.Fatalf("byName: %v %+v", err, byName)
	}
	if !byName.LastUsedAt.Valid {
		t.Fatalf("last_used_at not set: %+v", byName)
	}
	byToken, err := s.GetAgentTokenByToken(ctx, created.Token)
	if err != nil || byToken == nil || byToken.Username != "bob" {
		t.Fatalf("byToken: %v %+v", err, byToken)
	}
	// Then: 不存在返回 nil
	got, err := s.GetAgentToken(ctx, "nobody")
	if err != nil || got != nil {
		t.Fatalf("expected nil: %v %+v", err, got)
	}
}

func TestUpsertAgentToken_persistsAdminSnapshot(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// 管理员快照写入后，按 username / token 两种途径均可读回。
	at, err := s.UpsertAgentToken(ctx, "root", []string{"g1"}, 24, true)
	if err != nil {
		t.Fatal(err)
	}
	if !at.IsAdmin {
		t.Fatal("at.IsAdmin want=true")
	}
	byToken, err := s.GetAgentTokenByToken(ctx, at.Token)
	if err != nil || byToken == nil || !byToken.IsAdmin {
		t.Fatalf("byToken: %v %+v", err, byToken)
	}
	// 轮换为普通用户后快照随之更新（旧 token 失效由唯一性保证）。
	at2, err := s.UpsertAgentToken(ctx, "root", []string{"g1"}, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	if at2.IsAdmin {
		t.Fatal("at2.IsAdmin want=false")
	}
	if at2.Token == at.Token {
		t.Fatal("token should rotate")
	}
}

func TestOpen_migratesAgentTokenAdminColumn(t *testing.T) {
	// Given: 旧库 agent_tokens 无 is_admin 列且已有数据。
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE agent_tokens (
		username TEXT PRIMARY KEY,
		token TEXT NOT NULL UNIQUE,
		user_groups TEXT NOT NULL DEFAULT '[]',
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		revoked INTEGER NOT NULL DEFAULT 0,
		last_used_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_tokens (username, token, user_groups, created_at, expires_at)
		VALUES ('legacy', 'tok', '[]', '2026-01-01T00:00:00Z', '2030-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// When: 重新 Open 触发列迁移。
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// Then: 旧令牌默认非管理员（安全默认），迁移后列可继续读写。
	legacy, err := s.GetAgentToken(context.Background(), "legacy")
	if err != nil || legacy == nil || legacy.Token != "tok" {
		t.Fatalf("legacy: %v %+v", err, legacy)
	}
	if legacy.IsAdmin {
		t.Fatal("旧令牌 is_admin 应默认 0")
	}
	if _, err := s.UpsertAgentToken(context.Background(), "legacy", []string{"g"}, 1, true); err != nil {
		t.Fatalf("迁移后 upsert: %v", err)
	}
}

// ---------------------------------------------------------------- dashboards

func TestDashboard_upsertGetListDelete(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// When: 首次 upsert
	d1, err := s.UpsertDashboard(ctx, "uid-1", "t1", `{"a":1}`, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Then: version=1
	if d1.Version != 1 || d1.Owner != "alice" || d1.Title != "t1" {
		t.Fatalf("d1=%+v", d1)
	}
	// When: 再次 upsert 同 uid
	d2, err := s.UpsertDashboard(ctx, "uid-1", "t2", `{"a":2}`, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Then: version 递增、内容更新、updated_at 写入
	if d2.Version != 2 || d2.Title != "t2" || d2.Config != `{"a":2}` {
		t.Fatalf("d2=%+v", d2)
	}
	if !d2.UpdatedAt.Valid {
		t.Fatal("updated_at should be set on update")
	}

	// Given: 另一个用户的 dashboard
	if _, err := s.UpsertDashboard(ctx, "uid-2", "t3", `{}`, "bob"); err != nil {
		t.Fatal(err)
	}
	// Then: Get / List（owner 过滤与全量）
	got, err := s.GetDashboard(ctx, "uid-1")
	if err != nil || got == nil || got.Version != 2 {
		t.Fatalf("get: %v %+v", err, got)
	}
	onlyAlice, err := s.ListDashboards(ctx, strPtr("alice"))
	if err != nil || len(onlyAlice) != 1 || onlyAlice[0].UID != "uid-1" {
		t.Fatalf("list alice: %v %+v", err, onlyAlice)
	}
	all, err := s.ListDashboards(ctx, nil)
	if err != nil || len(all) != 2 {
		t.Fatalf("list all: %v %d", err, len(all))
	}
	missing, err := s.GetDashboard(ctx, "nope")
	if err != nil || missing != nil {
		t.Fatalf("expected nil: %v %+v", err, missing)
	}

	// Then: delete 存在→true，再删→false
	ok, err := s.DeleteDashboard(ctx, "uid-1")
	if err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	ok, err = s.DeleteDashboard(ctx, "uid-1")
	if err != nil || ok {
		t.Fatalf("double delete should be false: %v %v", ok, err)
	}
}

// ---------------------------------------------------------------- sessions

func TestSession_lifecycle(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	user := SessionUser{
		Username: "bob", Permissions: []string{"joblens:read"},
		Groups: []string{"g1"}, Identity: []string{"user"}, IsAdmin: false,
	}
	// When: 创建 session
	sid, csrf1, err := s.CreateSession(ctx, user, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Then: 读回用户一致
	got, err := s.GetSession(ctx, sid)
	if err != nil || got == nil {
		t.Fatalf("get: %v %+v", err, got)
	}
	if got.User.Username != "bob" || len(got.User.Permissions) != 1 || got.User.Permissions[0] != "joblens:read" {
		t.Fatalf("user=%+v", got.User)
	}
	// Then: 初始 CSRF 可验证
	ok, err := s.ValidateCSRF(ctx, sid, csrf1)
	if err != nil || !ok {
		t.Fatalf("csrf1 should validate: %v %v", ok, err)
	}
	// When: 刷新 CSRF
	csrf2, err := s.GetCSRFToken(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	// Then: 新 token 有效、旧 token 失效（轮换语义）
	if csrf2 == "" || csrf2 == csrf1 {
		t.Fatalf("csrf rotate: %q vs %q", csrf1, csrf2)
	}
	ok, _ = s.ValidateCSRF(ctx, sid, csrf2)
	if !ok {
		t.Fatal("csrf2 should validate")
	}
	ok, _ = s.ValidateCSRF(ctx, sid, csrf1)
	if ok {
		t.Fatal("stale csrf should fail")
	}
	// When: 删除 session
	if err := s.DeleteSession(ctx, sid); err != nil {
		t.Fatal(err)
	}
	// Then: 查不到
	got, err = s.GetSession(ctx, sid)
	if err != nil || got != nil {
		t.Fatalf("expected nil after delete: %v %+v", err, got)
	}
}

func TestSession_expired(t *testing.T) {
	// Given: 1 小时 TTL 的 session
	s := mustOpenTemp(t)
	fc := newFakeClock()
	s.now = fc.Now
	ctx := context.Background()
	sid, csrf, err := s.CreateSession(ctx, SessionUser{Username: "bob"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// When: 推进 61 分钟
	fc.Advance(61 * time.Minute)
	// Then: session 失效、CSRF 亦不可用
	got, err := s.GetSession(ctx, sid)
	if err != nil || got != nil {
		t.Fatalf("expired session should be nil: %v %+v", err, got)
	}
	token, err := s.GetCSRFToken(ctx, sid)
	if err != nil || token != "" {
		t.Fatalf("expired csrf should be empty: %q %v", token, err)
	}
	ok, _ := s.ValidateCSRF(ctx, sid, csrf)
	if ok {
		t.Fatal("expired csrf should not validate")
	}
}

func TestCSRF_invalidSession(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// When: 不存在的 session
	token, err := s.GetCSRFToken(ctx, "nope")
	// Then: 返回空串
	if err != nil || token != "" {
		t.Fatalf("want empty: %q %v", token, err)
	}
	ok, err := s.ValidateCSRF(ctx, "nope", "x")
	if err != nil || ok {
		t.Fatalf("want false: %v %v", ok, err)
	}
}

// ---------------------------------------------------------------- login/oidc states

func TestLoginState_oneShot(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// When: 创建并消费
	state, err := s.CreateLoginState(ctx, "/jobs")
	if err != nil || state == "" {
		t.Fatalf("create: %q %v", state, err)
	}
	next, err := s.ConsumeLoginState(ctx, state)
	if err != nil || next != "/jobs" {
		t.Fatalf("consume: %q %v", next, err)
	}
	// Then: 二次消费返回空（一次性）
	next, err = s.ConsumeLoginState(ctx, state)
	if err != nil || next != "" {
		t.Fatalf("second consume should be empty: %q %v", next, err)
	}
}

func TestLoginState_expired(t *testing.T) {
	// Given: 5 分钟 TTL（对照 Python）
	s := mustOpenTemp(t)
	fc := newFakeClock()
	s.now = fc.Now
	ctx := context.Background()
	state, err := s.CreateLoginState(ctx, "/jobs")
	if err != nil {
		t.Fatal(err)
	}
	// When: 推进 6 分钟
	fc.Advance(6 * time.Minute)
	// Then: 消费返回空
	next, err := s.ConsumeLoginState(ctx, state)
	if err != nil || next != "" {
		t.Fatalf("expired consume: %q %v", next, err)
	}
}

func TestOIDCState_oneShot(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// When: 创建
	state, verifier, nonce, err := s.CreateOIDCState(ctx, "/cb")
	if err != nil || state == "" || verifier == "" || nonce == "" {
		t.Fatalf("create: %q %q %q %v", state, verifier, nonce, err)
	}
	// Then: 消费返回三元组
	got, err := s.ConsumeOIDCState(ctx, state)
	if err != nil || got == nil {
		t.Fatalf("consume: %v %+v", err, got)
	}
	if got.CodeVerifier != verifier || got.Nonce != nonce || got.NextPath != "/cb" {
		t.Fatalf("mismatch: %+v", got)
	}
	// Then: 二次消费 nil
	got, err = s.ConsumeOIDCState(ctx, state)
	if err != nil || got != nil {
		t.Fatalf("second consume: %v %+v", err, got)
	}
	// Then: 不存在的 state nil
	got, err = s.ConsumeOIDCState(ctx, "nope")
	if err != nil || got != nil {
		t.Fatalf("unknown state: %v %+v", err, got)
	}
}

func TestOIDCState_expired(t *testing.T) {
	// Given: 300 秒 TTL（对照 Python）
	s := mustOpenTemp(t)
	fc := newFakeClock()
	s.now = fc.Now
	ctx := context.Background()
	state, _, _, err := s.CreateOIDCState(ctx, "/cb")
	if err != nil {
		t.Fatal(err)
	}
	// When: 推进 301 秒
	fc.Advance(301 * time.Second)
	// Then: 消费 nil
	got, err := s.ConsumeOIDCState(ctx, state)
	if err != nil || got != nil {
		t.Fatalf("expired: %v %+v", err, got)
	}
}

// ---------------------------------------------------------------- users / access codes / throttle

func TestUser_upsertAndGet(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// When: 新建用户
	err := s.UpsertUser(ctx, "admin", "scrypt$h1", []string{"joblens:admin"})
	if err != nil {
		t.Fatal(err)
	}
	// Then: 读回一致
	u, err := s.GetUserByUsername(ctx, "admin")
	if err != nil || u == nil {
		t.Fatalf("get: %v %+v", err, u)
	}
	if u.PasswordHash != "scrypt$h1" || len(u.Permissions) != 1 || u.Permissions[0] != "joblens:admin" {
		t.Fatalf("user=%+v", u)
	}
	if u.CreatedAt == 0 || u.UpdatedAt == 0 {
		t.Fatalf("timestamps not set: %+v", u)
	}
	// When: 更新
	if err := s.UpsertUser(ctx, "admin", "scrypt$h2", []string{"joblens:admin", "joblens:user"}); err != nil {
		t.Fatal(err)
	}
	// Then: 反映更新
	u, err = s.GetUserByUsername(ctx, "admin")
	if err != nil || u == nil || u.PasswordHash != "scrypt$h2" || len(u.Permissions) != 2 {
		t.Fatalf("updated: %v %+v", err, u)
	}
	// Then: 不存在 nil
	u, err = s.GetUserByUsername(ctx, "nobody")
	if err != nil || u != nil {
		t.Fatalf("expected nil: %v %+v", err, u)
	}
}

func TestAccessCode_lifecycle(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	ttl := 24.0
	// When: 创建（code_hash 由调用方生成，store 不持有哈希策略）
	id, err := s.CreateAccessCode(ctx, "scrypt$hash", "label-1", []string{"joblens:read"}, strPtr("bob"), "admin", &ttl)
	if err != nil {
		t.Fatal(err)
	}
	// Then: 列表可见且字段正确
	codes, err := s.ListAccessCodes(ctx)
	if err != nil || len(codes) != 1 {
		t.Fatalf("list: %v %d", err, len(codes))
	}
	c := codes[0]
	if c.ID != id || c.Label != "label-1" || c.CreatedBy != "admin" || c.Revoked {
		t.Fatalf("code=%+v", c)
	}
	if !c.LinkedUsername.Valid || c.LinkedUsername.String != "bob" {
		t.Fatalf("linked=%+v", c.LinkedUsername)
	}
	if !c.ExpiresAt.Valid || c.ExpiresAt.Float64 <= 0 {
		t.Fatalf("expires=%+v", c.ExpiresAt)
	}
	if len(c.Permissions) != 1 || c.Permissions[0] != "joblens:read" {
		t.Fatalf("permissions=%v", c.Permissions)
	}
	// When: 吊销
	ok, err := s.RevokeAccessCode(ctx, id)
	if err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	// Then: 列表显示 revoked；重复吊销返回 false
	codes, _ = s.ListAccessCodes(ctx)
	if len(codes) != 1 || !codes[0].Revoked {
		t.Fatalf("after revoke: %+v", codes)
	}
	ok, err = s.RevokeAccessCode(ctx, id)
	if err != nil || ok {
		t.Fatalf("double revoke: %v %v", ok, err)
	}
}

func TestAccessCode_noExpiry(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	// When: ttl 为 nil（永不过期）
	_, err := s.CreateAccessCode(ctx, "scrypt$hash", "l", []string{"joblens:read"}, nil, "admin", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Then: expires_at 为 NULL
	codes, err := s.ListAccessCodes(ctx)
	if err != nil || len(codes) != 1 || codes[0].ExpiresAt.Valid {
		t.Fatalf("codes: %v %+v", err, codes)
	}
}

func TestThrottle_locksAfterFiveFails(t *testing.T) {
	// Given: 对照 Python _MAX_FAILS=5 / _LOCK_SECONDS=900
	s := mustOpenTemp(t)
	fc := newFakeClock()
	s.now = fc.Now
	ctx := context.Background()
	key := "admin:1.2.3.4"
	// When: 4 次失败
	for i := 0; i < 4; i++ {
		if err := s.ThrottleFail(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	// Then: 未锁定
	locked, err := s.IsLocked(ctx, key)
	if err != nil || locked {
		t.Fatalf("should not lock before 5 fails: %v %v", locked, err)
	}
	// When: 第 5 次失败
	if err := s.ThrottleFail(ctx, key); err != nil {
		t.Fatal(err)
	}
	// Then: 锁定，且推进 899 秒仍锁定、900+1 秒解锁
	locked, _ = s.IsLocked(ctx, key)
	if !locked {
		t.Fatal("should lock at 5 fails")
	}
	fc.Advance(899 * time.Second)
	locked, _ = s.IsLocked(ctx, key)
	if !locked {
		t.Fatal("should still be locked at 899s")
	}
	fc.Advance(2 * time.Second)
	locked, _ = s.IsLocked(ctx, key)
	if locked {
		t.Fatal("should unlock after 900s")
	}
	// When: 重置
	if err := s.ThrottleFail(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := s.ThrottleReset(ctx, key); err != nil {
		t.Fatal(err)
	}
	// Then: 未锁定（记录已删除）
	locked, err = s.IsLocked(ctx, key)
	if err != nil || locked {
		t.Fatalf("after reset: %v %v", locked, err)
	}
	// Then: 未知 key 未锁定
	locked, err = s.IsLocked(ctx, "unknown")
	if err != nil || locked {
		t.Fatalf("unknown key: %v %v", locked, err)
	}
}

// ---------------------------------------------------------------- 迁移

func TestOpen_migratesLegacyColumns(t *testing.T) {
	// Given: 仅含旧版 DDL（无 cluster_name / user_groups 列）的库
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE job_monitor_records (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		owner TEXT NOT NULL,
		jobId TEXT NOT NULL,
		nodeIp TEXT,
		startTime TEXT,
		monitorStartTime TEXT,
		created_at TIMESTAMP DEFAULT (datetime('now', 'localtime'))
	)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// When: Open（执行 schema + 自动迁移）
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Then: 迁移列已补齐，且幂等写入可用
	rows, err := s.db.Query(`PRAGMA table_info(job_monitor_records)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		cols[name] = true
	}
	if !cols["cluster_name"] || !cols["user_groups"] {
		t.Fatalf("migration columns missing: %v", cols)
	}
	id := mustAddRecord(t, s, Record{Owner: "alice", JobID: "1.0"})
	if id <= 0 {
		t.Fatalf("id=%d", id)
	}
}

func strPtr(v string) *string { return &v }
