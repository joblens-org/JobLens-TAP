// share_stream_test.go 免认证分享流端点（GAP A）的 agent 面契约测试：
// 空结果 NDJSON 帧形状、POST cursor 兼容体、token 404/410、参数校验。
package vizapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/joblens/tap/internal/model"
)

// streamPathFor 返回访问令牌面作业流路径（collector 固定 cpumem，与观测基线一致）。
func streamPathFor(token, clusterName, jobID, query string) string {
	path := "/api/v2/agent/" + token + "/jobs/" + clusterName + "/" + jobID + "/stream"
	if query == "" {
		return path
	}
	return path + "?" + query
}

// decodeNDJSONFrames 逐行解析 NDJSON 为归一化 JSON 值（跳过空行）。
func decodeNDJSONFrames(t *testing.T, raw []byte) []any {
	t.Helper()
	frames := make([]any, 0)
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var frame any
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatalf("解析 NDJSON 帧失败: %v (%s)", err, line)
		}
		frames = append(frames, frame)
	}
	return frames
}

// assertFrameJSON 断言帧与期望 JSON 语义相等（键序无关）。
func assertFrameJSON(t *testing.T, frame any, want string) {
	t.Helper()
	var expected any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("期望 JSON 非法: %v", err)
	}
	if !reflect.DeepEqual(frame, expected) {
		got, _ := json.Marshal(frame)
		t.Fatalf("帧不匹配\n got=%s\nwant=%s", got, want)
	}
}

// TestShareStreamEmptyFramesExactShape：空结果 → 恰好 meta+done 两帧，形状与
// Python 基线观测值一致（meta 五键、done 六键）。
func TestShareStreamEmptyFramesExactShape(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	env.cfg.Registry = model.BuildDefaultRegistry()
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{}

	rec := env.do(http.MethodGet, streamPathFor(token, "cluster-a", "123.0", "collector=cpumem"), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("content-type=%q want application/x-ndjson", ct)
	}
	frames := decodeNDJSONFrames(t, rec.Body.Bytes())
	if len(frames) != 2 {
		t.Fatalf("frames=%d want=2: %v", len(frames), frames)
	}
	assertFrameJSON(t, frames[0], `{"type":"meta","data":{"clusters":["cluster-a"],"indices":["cpumem_collector_*"],"page_size":2000,"protocol_version":2,"cursor_scope":"process_local"}}`)
	assertFrameJSON(t, frames[1], `{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"exhausted","returned":0,"cursor":"","failed_clusters":[]}}`)
}

// TestShareStreamRecordsFrame：非空结果在 meta 与 done 之间插入一条 records 帧。
func TestShareStreamRecordsFrame(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	env.cfg.Registry = model.BuildDefaultRegistry()
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{pages: [][]model.Record{{relayRecord(1), relayRecord(2)}}}

	rec := env.do(http.MethodGet, streamPathFor(token, "cluster-a", "123.0", "collector=cpumem"), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	frames := decodeNDJSONFrames(t, rec.Body.Bytes())
	if len(frames) != 3 {
		t.Fatalf("frames=%d want=3: %v", len(frames), frames)
	}
	recordFrame := frames[1].(map[string]any)
	if recordFrame["type"] != "records" {
		t.Fatalf("frame[1].type=%v want records", recordFrame["type"])
	}
	data := recordFrame["data"].(map[string]any)
	if numberValue(data["returned"]) != 2 {
		t.Fatalf("returned=%v want=2", data["returned"])
	}
	if records, ok := data["records"].([]any); !ok || len(records) != 2 {
		t.Fatalf("records=%v want len=2", data["records"])
	}
	done := frames[2].(map[string]any)["data"].(map[string]any)
	if numberValue(done["returned"]) != 2 || done["complete"] != true {
		t.Fatalf("done=%v", done)
	}
}

func TestShareStreamTruncatedDone_has_empty_cursor(t *testing.T) {
	// Given
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	env.cfg.Registry = model.BuildDefaultRegistry()
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{pages: [][]model.Record{{relayRecord(1), relayRecord(2)}}}

	// When
	rec := env.do(http.MethodGet, streamPathFor(token, "cluster-a", "123.0", "collector=cpumem&max_records=1"), nil, nil)

	// Then
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	frames := decodeNDJSONFrames(t, rec.Body.Bytes())
	done := frames[len(frames)-1].(map[string]any)["data"].(map[string]any)
	if done["truncated"] != true || done["cursor"] != "" {
		t.Fatalf("done=%v", done)
	}
	// 客户端 max_records 截断 → record_limit（区别于上游 wall-clock 的 upstream_partial）。
	if done["stop_reason"] != "record_limit" {
		t.Fatalf("stop_reason=%v want=record_limit", done["stop_reason"])
	}
}

// TestShareStreamPostCursorCompatibility_does_not_expose_resume_cursor：POST 仅校验
// {"cursor"} 兼容请求体；当前实现不推进读取位置，done.cursor 固定为空。
func TestShareStreamPostCursorCompatibility_does_not_expose_resume_cursor(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	env.cfg.Registry = model.BuildDefaultRegistry()
	token := env.createAgentToken([]string{"ops"}, 168)
	env.share.relaySource = &fakeRelayStream{}

	rec := env.do(http.MethodPost, streamPathFor(token, "cluster-a", "123.0", "collector=cpumem"), map[string]any{"cursor": "sealed-cursor"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	frames := decodeNDJSONFrames(t, rec.Body.Bytes())
	if len(frames) != 2 {
		t.Fatalf("frames=%d want=2: %v", len(frames), frames)
	}
	if frames[0].(map[string]any)["type"] != "meta" || frames[1].(map[string]any)["type"] != "done" {
		t.Fatalf("frames=%v want meta+done", frames)
	}
	done := frames[1].(map[string]any)["data"].(map[string]any)
	if done["cursor"] != "" {
		t.Fatalf("done.cursor=%v want empty", done["cursor"])
	}
}

// TestShareStreamUnknownToken404：未知 token → 404（中间件统一 error 体）。
func TestShareStreamUnknownToken404(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	rec := env.do(http.MethodGet, "/api/v2/agent/does-not-exist/jobs/cluster-a/123.0/stream", nil, nil)
	if rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["error"] != "agent token not found" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestShareStreamRevokedToken410：撤销 token → 410（中间件统一 error 体）。
func TestShareStreamRevokedToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	env.execRawSQL("UPDATE agent_tokens SET revoked = 1 WHERE token = ?", token)
	rec := env.do(http.MethodGet, streamPathFor(token, "cluster-a", "123.0", ""), nil, nil)
	if rec.Code != http.StatusGone || decodeJSONBody(t, rec)["error"] != "agent token expired or revoked" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestShareStreamUnknownCollector422：未知采集器 → 422（不启动流）。
func TestShareStreamUnknownCollector422(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	rec := env.do(http.MethodGet, streamPathFor(token, "cluster-a", "123.0", "collector=bogus"), nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// TestShareStreamFromWithoutTo400：from/to 未成对 → 400 裸 {"error":...}。
func TestShareStreamFromWithoutTo400(t *testing.T) {
	env := newShareFaceEnv(t, "dev", []map[string]any{slurmCluster("cluster-a")})
	token := env.createAgentToken([]string{"ops"}, 168)
	rec := env.do(http.MethodGet, streamPathFor(token, "cluster-a", "123.0", "from=2026-01-01T00:00:00Z"), nil, nil)
	if rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["error"] != "from and to must be provided together" {
		t.Fatalf("status=%d body=%v", rec.Code, decodeJSONBody(t, rec))
	}
}

// TestShareStreamClusterNamesNormalization：cluster_name 归一化剥离 :<tag> 后缀并去重。
func TestShareStreamClusterNamesNormalization(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"IHEPCondor", []string{"IHEPCondor"}},
		{"IHEPCondor:scheduler@schedd06.ihep.ac.cn", []string{"IHEPCondor"}},
		{"Name:tag1:tag2", []string{"Name"}},
		{"a, b:c, a", []string{"a", "b"}},
		{"", []string{}},
	}
	for _, tc := range cases {
		got := shareStreamClusterNames(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("shareStreamClusterNames(%q)=%v want=%v", tc.in, got, tc.want)
		}
	}
}

// TestShareStreamAliasedCondorMeta：token cluster_name 为集群别名（IHEPCondor），
// 管理 API 的 Name 为长名 + schedd tag；meta 必须按基线取别名、首个采集器索引与
// 单采集器协商页大小（默认无 collector → 首项 cpumem）。
func TestShareStreamAliasedCondorMeta(t *testing.T) {
	longName := "cm01.ihep.ac.cn, schedd04.ihep.ac.cn"
	tag := "scheduler@schedd06.ihep.ac.cn"
	env := newShareFaceEnv(t, "dev", []map[string]any{{
		"cluster_name": longName,
		"cluster_type": "condor",
		"alias":        "IHEPCondor",
		"tags":         []string{tag},
		"enabled":      true,
		"extra":        map[string]any{"es_url": "http://es.invalid:9200"},
	}})
	env.cfg.Registry = model.BuildDefaultRegistry()
	token := env.createAgentToken([]string{"ops"}, 168)
	fake := &fakeRelayStream{}
	env.share.relaySource = fake

	rec := env.do(http.MethodGet, streamPathFor(token, "IHEPCondor", "123.0", ""), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	frames := decodeNDJSONFrames(t, rec.Body.Bytes())
	if len(frames) != 2 {
		t.Fatalf("frames=%d want=2: %v", len(frames), frames)
	}
	assertFrameJSON(t, frames[0], `{"type":"meta","data":{"clusters":["IHEPCondor"],"indices":["cpumem_collector_*"],"page_size":2000,"protocol_version":2,"cursor_scope":"process_local"}}`)
	// 数据源仍按管理 API 的长名 + tag 查询（保证 ES 过滤正确），仅 meta 用别名。
	if len(fake.clusterRefs) != 1 || fake.clusterRefs[0] != longName+":"+tag {
		t.Fatalf("clusterRefs=%v want=[%s]", fake.clusterRefs, longName+":"+tag)
	}
}
