package store

// 双向互操作测试：
//  - 正向：Go 打开并读取 legacy Python 生成的夹具 DB（testdata/python-seeded.db）。
//  - 反向：Go 写入完整一轮数据（覆盖 ISO 字符串时间戳与 REAL 时间戳两类表），
//    重新 Open 校验；设置 STORE_INTEROP_OUT 时额外导出 DB 文件，
//    供 legacy Python 环境读取验证（见 task-4 报告中的命令）。

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

func TestPythonFixture_schemaMatchesLegacyDDL(t *testing.T) {
	// Given: Python 生成的夹具 DB（副本，避免污染仓库快照）
	s, err := Open(pythonFixtureCopy(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Then: job_monitor_records 列与 Python 建表 + 迁移列一致（顺序含迁移列附加在末尾）
	rows, err := s.db.Query(`PRAGMA table_info(job_monitor_records)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	want := []string{"id", "owner", "jobId", "cluster_name", "nodeIp",
		"startTime", "monitorStartTime", "created_at", "user_groups"}
	if len(got) != len(want) {
		t.Fatalf("columns=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("columns=%v want=%v", got, want)
		}
	}
}

func TestSchema_containsAllTenTables(t *testing.T) {
	// Given: 全新库
	s := mustOpenTemp(t)
	// Then: 10 张业务表与 5 个索引齐备（对照 Python 三处 DDL）
	rows, err := s.db.Query(`SELECT name, type FROM sqlite_master
		WHERE name NOT LIKE 'sqlite_%' ORDER BY name, type`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tables, indexes := map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		if typ == "table" {
			tables[name] = true
		} else if typ == "index" {
			indexes[name] = true
		}
	}
	wantTables := []string{
		"job_monitor_records", "joblens_dashboards", "share_tokens", "agent_tokens",
		"joblens_sessions", "joblens_login_states", "joblens_oidc_states",
		"auth_users", "auth_access_codes", "auth_login_throttle",
	}
	for _, w := range wantTables {
		if !tables[w] {
			t.Errorf("missing table %q (have %v)", w, tables)
		}
	}
	wantIndexes := []string{
		"idx_username", "idx_owner_jobid_cluster",
		"idx_sessions_expires", "idx_login_states_expires", "idx_oidc_states_expires",
	}
	for _, w := range wantIndexes {
		if !indexes[w] {
			t.Errorf("missing index %q (have %v)", w, indexes)
		}
	}
}

func TestGoWrittenDB_roundTrip(t *testing.T) {
	// Given: Go 侧写入覆盖全部 10 表的数据
	s := mustOpenTemp(t)
	ctx := context.Background()
	fixed := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }

	recID := mustAddRecord(t, s, Record{
		Owner: "bob", JobID: "555.0",
		ClusterName:      sql.NullString{String: "c9", Valid: true},
		NodeIP:           sql.NullString{String: "10.9.9.9", Valid: true},
		StartTime:        sql.NullString{String: "2026-09-18 10:00:00", Valid: true},
		MonitorStartTime: sql.NullString{String: "2026-09-18 10:05:00", Valid: true},
	})

	// 多元素 + 中文组名：覆盖 canonical 编码的跨端契约（Python 侧复用验证见报告）
	share, err := s.CreateShareToken(ctx, "c9", "555.0", []string{"g1", "g0", "中文组"}, "bob", 24)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.UpsertAgentToken(ctx, "bob", []string{"g1"}, 24)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertDashboard(ctx, "uid-go", "go-title", `{"go":true}`, "bob"); err != nil {
		t.Fatal(err)
	}
	sid, csrf, err := s.CreateSession(ctx, SessionUser{
		Username: "bob", Permissions: []string{"joblens:read"},
		Groups: []string{"g1"}, Identity: []string{"user"},
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	loginState, err := s.CreateLoginState(ctx, "/interop")
	if err != nil {
		t.Fatal(err)
	}
	oidcState, verifier, nonce, err := s.CreateOIDCState(ctx, "/cb")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertUser(ctx, "admin", "scrypt$interop", []string{"joblens:admin"}); err != nil {
		t.Fatal(err)
	}
	ttl := 24.0
	codeID, err := s.CreateAccessCode(ctx, "scrypt$codehash", "interop", []string{"joblens:read"}, strPtr("bob"), "admin", &ttl)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ThrottleFail(ctx, "interop:key"); err != nil {
		t.Fatal(err)
	}

	// When: 关闭后重新 Open 同一文件
	path := s.path
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	// 读取阶段沿用同一假时钟：会话/state 的 TTL 判定依赖 now
	s2.now = func() time.Time { return fixed }

	// Then: 全部读回一致
	rec, err := s2.GetRecordByID(ctx, recID)
	if err != nil || rec == nil || rec.Owner != "bob" || rec.JobID != "555.0" {
		t.Fatalf("record: %v %+v", err, rec)
	}
	st, err := s2.GetShareTokenByToken(ctx, share.Token)
	if err != nil || st == nil || st.ClusterName != "c9" || st.ExpiresAt != share.ExpiresAt {
		t.Fatalf("share: %v %+v", err, st)
	}
	at, err := s2.GetAgentTokenByToken(ctx, agent.Token)
	if err != nil || at == nil || at.Username != "bob" {
		t.Fatalf("agent: %v %+v", err, at)
	}
	dash, err := s2.GetDashboard(ctx, "uid-go")
	if err != nil || dash == nil || dash.Title != "go-title" || dash.Version != 1 {
		t.Fatalf("dashboard: %v %+v", err, dash)
	}
	sess, err := s2.GetSession(ctx, sid)
	if err != nil || sess == nil || sess.User.Username != "bob" {
		t.Fatalf("session: %v %+v", err, sess)
	}
	if ok, _ := s2.ValidateCSRF(ctx, sid, csrf); !ok {
		t.Fatal("csrf lost after reopen")
	}
	if next, _ := s2.ConsumeLoginState(ctx, loginState); next != "/interop" {
		t.Fatalf("login state lost: %q", next)
	}
	o, err := s2.ConsumeOIDCState(ctx, oidcState)
	if err != nil || o == nil || o.CodeVerifier != verifier || o.Nonce != nonce {
		t.Fatalf("oidc state: %v %+v", err, o)
	}
	u, err := s2.GetUserByUsername(ctx, "admin")
	if err != nil || u == nil || u.PasswordHash != "scrypt$interop" {
		t.Fatalf("user: %v %+v", err, u)
	}
	codes, err := s2.ListAccessCodes(ctx)
	if err != nil || len(codes) != 1 || codes[0].ID != codeID {
		t.Fatalf("codes: %v %+v", err, codes)
	}
	if locked, _ := s2.IsLocked(ctx, "interop:key"); locked {
		t.Fatal("1 fail should not lock")
	}

	// When: STORE_INTEROP_OUT 设置时导出（供 Python 反向验证）
	if out := os.Getenv("STORE_INTEROP_OUT"); out != "" {
		// 上面的读回校验已一次性消费 login/oidc state，
		// 为 Python 验证方补建未消费的新 state
		loginState, err = s2.CreateLoginState(ctx, "/interop")
		if err != nil {
			t.Fatal(err)
		}
		oidcState, verifier, nonce, err = s2.CreateOIDCState(ctx, "/cb")
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.Close(); err != nil {
			t.Fatal(err)
		}
		// checkpoint WAL 后拷贝主文件
		cp, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cp.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		if err := cp.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, data, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("interop DB exported: %s (share_token=%s session_id=%s login_state=%s oidc_state=%s verifier=%s nonce=%s)",
			out, share.Token, sid, loginState, oidcState, verifier, nonce)
	}
}
