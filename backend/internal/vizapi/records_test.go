package vizapi

// records_test.go 端点级测试：移植 legacy/backend/tests/test_record_service.py 的
// 幂等/归属断言，并补充 is_recorded 分支码、user_records 可空序列化、越权隔离、
// job_is_exist 的 J05/J01/200 分支与 401 会话失败。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/scheduler"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

// recordEnv 是注册了 T3 四端点的测试环境（store 与 auth 共用同一 SQLite 文件）。
type recordEnv struct {
	t         *testing.T
	engine    *gin.Engine
	store     *store.Store
	authStore *auth.Store
	csrf      map[string]string
}

// newRecordEnv 装配记录路由环境；configure 可注入 jobs 服务接缝。
func newRecordEnv(t *testing.T, mode string, configure func(*recordHandler)) *recordEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "records-api.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	authStore, err := auth.Open(dbPath)
	if err != nil {
		t.Fatalf("auth.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = authStore.Close()
		_ = st.Close()
	})

	cfg := &config.Config{}
	cfg.Viz.AuthMode = mode
	engine := gin.New()
	h := newRecordHandler(RecordDeps{Config: cfg, Store: st, Auth: authStore})
	h.jobs.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
		return &jobs.ResolvedCluster{Name: name, Type: "condor", Tags: []string{"tag"}}, nil
	}
	h.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
		return &scheduler.Job{JobID: id, Owner: "alice", QueueTime: "2020-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": "alice"}}, nil
	}
	if configure != nil {
		configure(h)
	}
	h.register(engine.Group("/api/v2"))
	return &recordEnv{t: t, engine: engine, store: st, authStore: authStore, csrf: make(map[string]string)}
}

// session 为用户签发会话并返回 session id（供 Cookie 注入）。
func (e *recordEnv) session(username string, isAdmin bool) string {
	e.t.Helper()
	permissions := []string{"joblens:user", "joblens:read"}
	if isAdmin {
		permissions = append(permissions, auth.AdminPermission)
	}
	sessionID, csrf, err := e.authStore.CreateSession(context.Background(), auth.User{
		Username:    username,
		Permissions: permissions,
	}, time.Hour)
	if err != nil {
		e.t.Fatalf("CreateSession: %v", err)
	}
	e.csrf[sessionID] = csrf
	return sessionID
}

// request 执行一次请求；body 非 nil 时按 JSON 序列化，sessionID 非空时注入 Cookie。
func (e *recordEnv) request(method, path, sessionID string, body any) (int, map[string]any) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sessionID != "" {
		req.Header.Set("Cookie", auth.SessionCookieName+"="+sessionID)
		if method == http.MethodPatch {
			req.Header.Set("X-CSRF-Token", e.csrf[sessionID])
		}
	}
	rec := httptest.NewRecorder()
	e.engine.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return rec.Code, out
}

// monitorPayload 构造 monitor_record 请求体。
func monitorPayload(jobID, owner, cluster string) map[string]any {
	return map[string]any{
		"jobInfo": map[string]any{
			"jobId":            jobID,
			"owner":            owner,
			"nodeIp":           "node01",
			"startTime":        "2026-08-23 10:00:00",
			"monitorStartTime": "2026-08-23 10:05:00",
		},
		"tgt_username": "",
		"cluster_name": cluster,
		"user_groups":  []any{},
	}
}

// ---- monitor_record ----

func TestMonitorRecordCreatesThenIdempotent(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)

	code, first := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("1.0", "alice", "c"))
	if code != http.StatusOK || first["status"] != "200" || first["msg"] != "Success!" || first["data"] != nil {
		t.Fatalf("first: code=%d body=%v", code, first)
	}

	code, second := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("1.0", "alice", "c"))
	if code != http.StatusOK || second["status"] != "200" || second["msg"] != "Job has been record" {
		t.Fatalf("second: code=%d body=%v", code, second)
	}

	// 重复调用不得产生第二行。
	_, list := env.request(http.MethodGet, "/api/v2/joblens/user_records", alice, nil)
	records, _ := list["data"].([]any)
	if len(records) != 1 {
		t.Fatalf("records=%d want 1", len(records))
	}
}

func TestMonitorRecordAdminUsesTargetOwner(t *testing.T) {
	env := newRecordEnv(t, "passwd", func(h *recordHandler) {
		h.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			return &scheduler.Job{JobID: id, Owner: "bob", QueueTime: "2020-01-01T00:00:00Z"}, nil
		}
	})
	admin := env.session("admin", true)

	payload := monitorPayload("1.0", "bob", "c")
	payload["tgt_username"] = "bob"
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", admin, payload)
	if code != http.StatusOK || resp["status"] != "200" {
		t.Fatalf("code=%d body=%v", code, resp)
	}

	bob := env.session("bob", false)
	_, recorded := env.request(http.MethodGet, "/api/v2/joblens/is_recorded?job_id=1.0&cluster_name=c", bob, nil)
	if recorded["status"] != "200" {
		t.Fatalf("bob 应可见记录: %v", recorded)
	}

	other := env.session("alice", false)
	_, absent := env.request(http.MethodGet, "/api/v2/joblens/is_recorded?job_id=1.0&cluster_name=c", other, nil)
	if absent["status"] != pluginNoRecordForJob {
		t.Fatalf("他人不应可见: %v", absent)
	}
}

func TestMonitorRecordMissingRequiredFieldReturns500(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)

	payload := monitorPayload("1.0", "alice", "c")
	delete(payload["jobInfo"].(map[string]any), "startTime")
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, payload)
	if code != http.StatusOK || resp["status"] != "500" {
		t.Fatalf("code=%d body=%v", code, resp)
	}
	if msg, _ := resp["msg"].(string); len(msg) < len("Error: ") || msg[:len("Error: ")] != "Error: " {
		t.Fatalf("msg=%v", resp["msg"])
	}
}

// ---- is_recorded ----

func TestIsRecordedNoRecord(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodGet, "/api/v2/joblens/is_recorded?job_id=999.0&cluster_name=c", alice, nil)
	if code != http.StatusOK || resp["status"] != pluginNoRecordForJob || resp["data"] != nil {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

func TestIsRecordedMissingRequiredQuery(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	code, _ := env.request(http.MethodGet, "/api/v2/joblens/is_recorded?cluster_name=c", alice, nil)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("code=%d want 422", code)
	}
}

func TestIsRecordedRequiresSessionInExternalMode(t *testing.T) {
	env := newRecordEnv(t, "external_ticket", nil)
	code, resp := env.request(http.MethodGet, "/api/v2/joblens/is_recorded?job_id=1.0&cluster_name=c", "", nil)
	if code != http.StatusUnauthorized || resp["detail"] != "No valid session" {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

// ---- user_records ----

func TestUserRecordsReturnsSerializableList(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("2.0", "alice", "c"))

	code, resp := env.request(http.MethodGet, "/api/v2/joblens/user_records", alice, nil)
	if code != http.StatusOK || resp["status"] != "200" || resp["msg"] != "Success!" {
		t.Fatalf("code=%d body=%v", code, resp)
	}
	records, ok := resp["data"].([]any)
	if !ok || len(records) != 1 {
		t.Fatalf("data=%#v", resp["data"])
	}
	record := records[0].(map[string]any)
	if record["jobId"] != "2.0" {
		t.Fatalf("jobId=%v", record["jobId"])
	}
	for _, key := range []string{"id", "owner", "jobId", "cluster_name", "nodeIp",
		"startTime", "monitorStartTime", "created_at", "user_groups"} {
		if _, ok := record[key]; !ok {
			t.Fatalf("缺少键 %q: %#v", key, record)
		}
	}
	if record["created_at"] == nil {
		t.Fatal("created_at 应非空")
	}
}

func TestUserRecordsNonAdminCannotQueryOthers(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("1.0", "alice", "c"))

	bob := env.session("bob", false)
	_, resp := env.request(http.MethodGet, "/api/v2/joblens/user_records?tgt_username=alice", bob, nil)
	records, _ := resp["data"].([]any)
	if len(records) != 0 {
		t.Fatalf("非 admin 不得代查: %#v", resp["data"])
	}
}

// ---- job_is_exist ----

// withFindJobs 注入集群解析与作业条目接缝（job_is_exist 的 data 为条目列表）。
func withFindJobs(found []map[string]any, err error) func(*recordHandler) {
	return func(h *recordHandler) {
		h.jobs.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: name, DisplayName: name, Type: "condor", Tags: []string{"tag"}}, nil
		}
		h.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			if err != nil || len(found) == 0 {
				return nil, err
			}
			return &scheduler.Job{JobID: id, Owner: "alice", QueueTime: "2020-01-01T00:00:00Z", Raw: found[0]}, nil
		}
	}
}

func TestJobIsExistSuccess(t *testing.T) {
	env := newRecordEnv(t, "passwd", withFindJobs([]map[string]any{{"jobId": "1.0", "jobStatus": "D"}}, nil))
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0", "cluster_name": "c"})
	items, ok := resp["data"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("data 应为作业条目列表: %#v", resp["data"])
	}
	if job, _ := items[0].(map[string]any); job["jobId"] != "1.0" {
		t.Fatalf("jobId=%v", items[0])
	}
	if code != http.StatusOK || resp["status"] != "200" || resp["msg"] != "job exist" {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

func TestJobIsExistNotFound(t *testing.T) {
	env := newRecordEnv(t, "passwd", withFindJobs(nil, nil))
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0", "cluster_name": "c"})
	if code != http.StatusOK || resp["status"] != pluginJobNotExist || resp["data"] != nil {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

// withLookupError 注入“调度器不可达”的查询接缝，用于验证上游故障不能伪装成 J01。
func withLookupError(err error) func(*recordHandler) {
	return func(h *recordHandler) {
		h.jobs.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: name, DisplayName: name, Type: "condor", Tags: []string{"tag"}}, nil
		}
		h.jobs.LookupJobFunc = func(context.Context, *jobs.ResolvedCluster, string, string) (*scheduler.Job, error) {
			return nil, err
		}
	}
}

func TestJobIsExistSchedulerUnavailable(t *testing.T) {
	env := newRecordEnv(t, "passwd", withLookupError(errors.New(`Get "http://internal.example/api": connection refused`)))
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0", "cluster_name": "c"})
	if code != http.StatusOK || resp["status"] != pluginUpstreamUnavailable {
		t.Fatalf("code=%d body=%v", code, resp)
	}
	// 上游地址/错误细节只能进服务端日志，不能出现在响应里。
	if strings.Contains(fmt.Sprint(resp), "internal.example") || strings.Contains(fmt.Sprint(resp), "connection refused") {
		t.Fatalf("响应泄露上游细节: %v", resp)
	}
}

func TestJobIsExistSchedulerUnavailableForAdmin(t *testing.T) {
	env := newRecordEnv(t, "passwd", withLookupError(errors.New("condor restd GET: HTTP 503")))
	root := env.session("root", true)
	// 显式组避免测试环境走远端用户组查询；管理员 + 全 tag 失败仍应返回 J07。
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", root,
		map[string]any{"jobId": "1.0", "cluster_name": "c", "target_username": "alice", "user_groups": []string{"ga"}})
	if code != http.StatusOK || resp["status"] != pluginUpstreamUnavailable {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

func TestJobIsExistNoSchedulerTags(t *testing.T) {
	env := newRecordEnv(t, "passwd", func(h *recordHandler) {
		h.jobs.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: name, DisplayName: name, Type: "condor"}, nil
		}
	})
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0", "cluster_name": "c"})
	// 空 tag 是配置/路由问题，返回 500 而不是 J01（也不能谎称调度器暂不可用）。
	if code != http.StatusOK || resp["status"] != pluginInternalError {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

func TestJobIsExistInvalidEvidence(t *testing.T) {
	env := newRecordEnv(t, "passwd", func(h *recordHandler) {
		h.jobs.ResolveFunc = func(name string) (*jobs.ResolvedCluster, error) {
			return &jobs.ResolvedCluster{Name: name, DisplayName: name, Type: "condor", Tags: []string{"tag"}}, nil
		}
		h.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			return &scheduler.Job{JobID: id, Owner: "alice", QueueTime: ""}, nil
		}
	})
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0", "cluster_name": "c"})
	if code != http.StatusOK || resp["status"] != pluginInternalError {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

func TestJobIsExistStopButRecorded(t *testing.T) {
	env := newRecordEnv(t, "passwd", withFindJobs(nil, nil))
	alice := env.session("alice", false)
	env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))

	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "123.0", "cluster_name": "c"})
	if code != http.StatusOK || resp["status"] != pluginJobNotExist {
		t.Fatalf("code=%d body=%v", code, resp)
	}
	if resp["data"] != nil {
		t.Fatalf("data=%#v", resp["data"])
	}
}

func TestRecordNoteAndArchiveAreOwnedAndPersistent(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	bob := env.session("bob", false)
	_, added := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))
	if added["status"] != "200" {
		t.Fatalf("add=%v", added)
	}
	rows, err := env.store.GetUserRecords(context.Background(), "alice")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	id := rows[0].ID
	path := fmt.Sprintf("/api/v2/joblens/monitor_records/%d", id)
	if code, _ := env.request(http.MethodPatch, path+"/note", bob, map[string]any{"note": "secret"}); code != http.StatusNotFound {
		t.Fatalf("foreign note code=%d", code)
	}
	if code, _ := env.request(http.MethodPatch, path+"/archive", bob, map[string]any{"archived": true}); code != http.StatusNotFound {
		t.Fatalf("foreign archive code=%d", code)
	}
	if code, _ := env.request(http.MethodPatch, path+"/note", alice, map[string]any{"note": "check output"}); code != http.StatusOK {
		t.Fatalf("note code=%d", code)
	}
	// 新契约：属主归档自己的记录只做本地分类，运行中的作业同样可归档。
	if code, _ := env.request(http.MethodPatch, path+"/archive", alice, map[string]any{"archived": true}); code != http.StatusOK {
		t.Fatalf("running archive code=%d", code)
	}
	got, err := env.store.GetRecordByID(context.Background(), id)
	if err != nil || got.Note != "check output" || !got.Archived {
		t.Fatalf("record=%+v err=%v", got, err)
	}
}

func TestRecordMutationsRequireCSRF(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	_, added := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))
	if added["status"] != "200" {
		t.Fatalf("add=%v", added)
	}
	rows, err := env.store.GetUserRecords(context.Background(), "alice")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	path := fmt.Sprintf("/api/v2/joblens/monitor_records/%d", rows[0].ID)
	delete(env.csrf, alice)
	for _, mutation := range []struct {
		name string
		path string
		body map[string]any
	}{
		{name: "note", path: path + "/note", body: map[string]any{"note": "forged"}},
		{name: "archive", path: path + "/archive", body: map[string]any{"archived": true}},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			if code, _ := env.request(http.MethodPatch, mutation.path, alice, mutation.body); code != http.StatusForbidden {
				t.Fatalf("missing csrf code=%d", code)
			}
		})
	}
	got, err := env.store.GetRecordByID(context.Background(), rows[0].ID)
	if err != nil || got.Note != "" || got.Archived {
		t.Fatalf("record=%+v err=%v", got, err)
	}
}

func TestRecordNoteRejectsMissingAndLongValues(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	_, added := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))
	if added["status"] != "200" {
		t.Fatalf("add=%v", added)
	}
	rows, err := env.store.GetUserRecords(context.Background(), "alice")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	path := fmt.Sprintf("/api/v2/joblens/monitor_records/%d/note", rows[0].ID)
	for _, body := range []map[string]any{{"extra": "ignored"}, {"note": strings.Repeat("a", 501)}} {
		if code, _ := env.request(http.MethodPatch, path, alice, body); code != http.StatusBadRequest {
			t.Fatalf("body=%v code=%d", body, code)
		}
	}
}

func TestArchivedRecordRemainsVisibleAndCanBeRestored(t *testing.T) {
	env := newRecordEnv(t, "passwd", nil)
	alice := env.session("alice", false)
	_, added := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))
	if added["status"] != "200" {
		t.Fatalf("add=%v", added)
	}
	rows, err := env.store.GetUserRecords(context.Background(), "alice")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	path := fmt.Sprintf("/api/v2/joblens/monitor_records/%d/archive", rows[0].ID)
	if code, body := env.request(http.MethodPatch, path, alice, map[string]any{"archived": true}); code != http.StatusOK || body["data"].(map[string]any)["archived"] != true {
		t.Fatalf("archive code=%d body=%v", code, body)
	}
	if code, body := env.request(http.MethodGet, "/api/v2/joblens/user_records", alice, nil); code != http.StatusOK {
		t.Fatalf("list code=%d body=%v", code, body)
	} else if items := body["data"].([]any); len(items) != 1 || items[0].(map[string]any)["archived"] != true {
		t.Fatalf("list=%v", items)
	}
	if code, body := env.request(http.MethodPatch, path, alice, map[string]any{"archived": false}); code != http.StatusOK || body["data"].(map[string]any)["archived"] != false {
		t.Fatalf("restore code=%d body=%v", code, body)
	}
}

// TestArchiveAndRestoreWhenSchedulerUnavailable 固化「归档仅为本地列表分类」的新契约：
// 属主在调度器不可用、作业仍在运行时仍可归档/恢复自己的记录，且归档路径不得触发
// 任何作业查询（LookupJob）；他人归档依旧 404。
func TestArchiveAndRestoreWhenSchedulerUnavailable(t *testing.T) {
	lookups := 0
	schedulerUp := true
	env := newRecordEnv(t, "passwd", func(h *recordHandler) {
		h.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			lookups++
			if !schedulerUp {
				return nil, errors.New("scheduler unavailable")
			}
			return &scheduler.Job{JobID: id, Owner: "alice", QueueTime: "2020-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": "alice", "jobStatus": "RUNNING"}}, nil
		}
	})
	alice := env.session("alice", false)
	_, added := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))
	if added["status"] != "200" {
		t.Fatalf("add=%v", added)
	}
	rows, err := env.store.GetUserRecords(context.Background(), "alice")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	path := fmt.Sprintf("/api/v2/joblens/monitor_records/%d/archive", rows[0].ID)

	// 非属主归档仍不可见。
	bob := env.session("bob", false)
	if code, _ := env.request(http.MethodPatch, path, bob, map[string]any{"archived": true}); code != http.StatusNotFound {
		t.Fatalf("foreign archive code=%d", code)
	}

	// 调度器不可用且作业仍在运行：归档只改本地分类，必须成功。
	schedulerUp = false
	lookups = 0
	if code, body := env.request(http.MethodPatch, path, alice, map[string]any{"archived": true}); code != http.StatusOK || body["data"].(map[string]any)["archived"] != true {
		t.Fatalf("archive code=%d body=%v", code, body)
	}
	if lookups != 0 {
		t.Fatalf("归档触发了 %d 次作业查询，应为 0", lookups)
	}

	// 恢复同样不查询调度器。
	if code, body := env.request(http.MethodPatch, path, alice, map[string]any{"archived": false}); code != http.StatusOK || body["data"].(map[string]any)["archived"] != false {
		t.Fatalf("restore code=%d body=%v", code, body)
	}
	if lookups != 0 {
		t.Fatalf("恢复触发了 %d 次作业查询，应为 0", lookups)
	}
}

func TestAdminHistoricalDetailUsesVerifiedScopeAndStoredMetadata(t *testing.T) {
	stopped := false
	env := newRecordEnv(t, "passwd", func(h *recordHandler) {
		h.jobs.LookupJobFunc = func(_ context.Context, _ *jobs.ResolvedCluster, _, id string) (*scheduler.Job, error) {
			if stopped {
				return nil, nil
			}
			return &scheduler.Job{JobID: id, Owner: "alice", QueueTime: "2020-01-01T00:00:00Z", Raw: map[string]any{"jobId": id, "owner": "alice"}}, nil
		}
	})
	alice := env.session("alice", false)
	admin := env.session("admin", true)
	_, added := env.request(http.MethodPost, "/api/v2/joblens/monitor_record", alice, monitorPayload("123.0", "alice", "c"))
	if added["status"] != "200" {
		t.Fatalf("add=%v", added)
	}
	stopped = true
	code, body := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", admin, map[string]any{"jobId": "123.0", "cluster_name": "c", "target_username": "alice", "user_groups": []string{"wrong"}})
	if code != http.StatusOK || body["status"] != "J05" {
		t.Fatalf("code=%d body=%v", code, body)
	}
	data := body["data"].(map[string]any)
	if data["startTime"] != "2026-08-23 10:00:00" || data["nodeIp"] != "node01" {
		t.Fatalf("data=%v", data)
	}
}

func TestJobIsExistMissingClusterName(t *testing.T) {
	env := newRecordEnv(t, "passwd", withFindJobs([]map[string]any{{"jobId": "1.0", "jobStatus": "D"}}, nil))
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0"})
	if code != http.StatusOK || resp["status"] != "400" || resp["msg"] != "cluster_name is required" {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}

func TestJobIsExistSchedulerFailure(t *testing.T) {
	env := newRecordEnv(t, "passwd", withFindJobs(nil, errors.New("boom")))
	alice := env.session("alice", false)
	code, resp := env.request(http.MethodPost, "/api/v2/joblens/job_is_exist", alice,
		map[string]any{"jobId": "1.0", "cluster_name": "c"})
	// 上游失败返回可重试的 J07，而不是 J01「作业不存在」。
	if code != http.StatusOK || resp["status"] != pluginUpstreamUnavailable {
		t.Fatalf("code=%d body=%v", code, resp)
	}
}
