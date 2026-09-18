// share_stream.go 免认证分享流端点 GET/POST /api/v2/share/{token}/stream
// （Phase 3 补齐：GAP A）。
//
// 移植权威：legacy/backend/api/streaming.py:121-193（shared_stream）+
// legacy/backend/tap/stream_protocol.py（帧形状）。
//
// 路径合并：legacy 通过 StreamClient 逐帧代理 TAP NDJSON（meta→records→done）；
// Go 单体在进程内消费分享 relay 的单 PIT 数据源（share.AggregateJobData），
// 直接产出同形状的 TAP v2 帧，不再经 HTTP 中间层。
//
// 帧契约（对齐 docs/contracts/agent-api.md §6 与 stream-v2.md §2）：
//
//	meta    {"type":"meta","data":{clusters,indices,page_size,protocol_version,cursor_scope}}
//	records {"type":"records","data":{records,returned}}（空结果不发）
//	done    {"type":"done","data":{complete,truncated,stop_reason,returned,cursor,failed_clusters}}
//
// 已知偏差（相对 legacy）：
//   - cursor 续传：legacy 用 HMAC 签名游标跨进程续传；Go 的数据源为单 PIT 进程内
//     消费、无独立游标，故 GET 的 cursor 与 POST 的 {"cursor"} 只做边界校验后接受，
//     不实际断点续传（无可续传游标时 done.cursor 恒为空串，与 legacy 空结果一致）。
//   - 流前错误体：token/from-to 用 relay 同款裸 {"error":...}（契约 §3）；时间窗与
//     collector 校验用 FastAPI 同款 {"detail":...}（streaming.py 的 HTTPException）。
package vizapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/viz/share"
)

// 分享流协议常量：protocol_version 对齐 detail.ProtocolVersion；max_records 上限与
// 默认值对齐 streaming.py 的 Query(gt=0, le=100000) 与默认 100000；resume 体上限
// 对齐 stream_body.py 的 MAX_RESUME_BODY。
const (
	shareStreamProtocolVersion   = 2
	shareStreamDefaultMaxRecords = 100000
	shareStreamMaxRecordsLimit   = 100000
	shareStreamMaxResumeBody     = 128 * 1024
	shareStreamDefaultPageSize   = 500
	shareStreamCursorScopeLocal  = "process_local"
	shareStreamCursorScopeShared = "shared_key"
)

// shareStreamMeta 是 meta 帧的 data（形状对齐 TAP v2 meta 观测值）。
type shareStreamMeta struct {
	Clusters        []string `json:"clusters"`
	Indices         []string `json:"indices"`
	PageSize        int      `json:"page_size"`
	ProtocolVersion int      `json:"protocol_version"`
	CursorScope     string   `json:"cursor_scope"`
}

// shareStreamRecords 是 records 帧的 data（形状对齐 tap/stream_protocol.RecordsData）。
type shareStreamRecords struct {
	Records  []model.Record `json:"records"`
	Returned int            `json:"returned"`
}

// shareStreamDone 是 done 帧的 data（形状对齐 tap/stream_protocol.DoneData 六键；
// failed_clusters 恒存在，空时序列化为 []）。
type shareStreamDone struct {
	Complete       bool     `json:"complete"`
	Truncated      bool     `json:"truncated"`
	StopReason     string   `json:"stop_reason"`
	Returned       int      `json:"returned"`
	Cursor         string   `json:"cursor"`
	FailedClusters []string `json:"failed_clusters"`
}

// shareStream 对齐 shared_stream（streaming.py:121-193）：token 校验 → from/to 配对
// 与时间窗 → collector 选择 → max_records → 续传体边界 → 聚合 → NDJSON 帧。
//
// 注意：stream 不 touch share token（契约 §3：availability 与 stream 不 touch）。
func (h *shareHandler) shareStream(c *gin.Context) {
	token := c.Param("token")
	row, err := h.deps.Store.GetShareTokenByToken(c.Request.Context(), token)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}
	if row == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "share token not found"})
		return
	}
	if !share.ShareTokenValid(row) {
		c.JSON(http.StatusGone, gin.H{"error": "share token expired or revoked"})
		return
	}

	fromTime := c.Query("from")
	toTime := c.Query("to")
	if (fromTime != "") != (toTime != "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be provided together"})
		return
	}
	if fromTime != "" {
		fromEpoch, err := detail.Instant(fromTime)
		if err != nil {
			writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid time window")
			return
		}
		toEpoch, err := detail.Instant(toTime)
		if err != nil {
			writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid time window")
			return
		}
		if !(fromEpoch < toEpoch) {
			writeStreamPreStartError(c, http.StatusUnprocessableEntity, "from must precede to")
			return
		}
	}

	selected, err := shareStreamCollectors(c.Query("collector"))
	if err != nil {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if len(selected) == 0 {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "unknown collector")
		return
	}
	firstCollector := selected[0]

	maxRecords, ok := shareStreamMaxRecords(c)
	if !ok {
		return
	}

	if c.Request.Method == http.MethodPost {
		if c.Query("cursor") != "" || c.GetHeader("Last-Event-ID") != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "POST cursor must only appear in the JSON body"})
			return
		}
		if _, ok := decodeShareStreamResumeBody(c); !ok {
			return
		}
	} else if len(c.QueryArray("cursor")) > 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "duplicate cursor"})
		return
	}

	input, err := h.relayInput(row.ClusterName, row.JobID, row.UserGroups, fromTime, toTime)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}
	input.Collectors = selected
	refs := share.ClusterRefs(input)

	// 准入与 legacy QueryIdentity(..., "agent") 同维度；拒绝 → 429 + Retry-After: 2。
	subject := row.CreatedBy
	if subject == "" {
		sum := sha256.Sum256([]byte(token))
		subject = hex.EncodeToString(sum[:])
	}
	identity := detail.QueryIdentity{Subject: subject, Cluster: strings.Join(refs, ","), Lane: detail.LaneAgent}
	if err := h.admission.Enter(identity); err != nil {
		writeStreamCheckedError(c, http.StatusTooManyRequests, "AdmissionError")
		return
	}
	defer h.admission.Leave(identity)

	aggregated, err := share.AggregateJobData(c.Request.Context(), h.relaySource, input)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}

	records := aggregated.Records
	truncated := aggregated.Pagination.Truncated
	if len(records) > maxRecords {
		records = records[:maxRecords]
		truncated = true
	}

	writer := newNDJSONStreamWriter(c)
	meta := shareStreamMeta{
		Clusters:        shareStreamClusterNames(row.ClusterName),
		Indices:         h.shareStreamIndices(firstCollector),
		PageSize:        h.shareStreamPageSize(firstCollector),
		ProtocolVersion: shareStreamProtocolVersion,
		CursorScope:     h.shareStreamCursorScope(),
	}
	if err := writeShareStreamFrame(writer, "meta", meta); err != nil {
		return
	}
	if len(records) > 0 {
		if err := writeShareStreamFrame(writer, "records", shareStreamRecords{Records: records, Returned: len(records)}); err != nil {
			return
		}
	}
	_ = writeShareStreamFrame(writer, "done", shareStreamDone{
		Complete:       !truncated,
		Truncated:      truncated,
		StopReason:     shareStreamStopReason(truncated),
		Returned:       len(records),
		Cursor:         "",
		FailedClusters: []string{},
	})
}

// writeShareStreamFrame 编码一帧 {type,data} NDJSON 并写出。
func writeShareStreamFrame(writer *ndjsonStreamWriter, frameType string, data any) error {
	payload := struct {
		Type string `json:"type"`
		Data any    `json:"data"`
	}{Type: frameType, Data: data}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return writer.write(append(raw, '\n'))
}

// shareStreamCollectors 对齐 tap/collector_selection.selected_collectors：
// 缺省取全部当前采集器；逗号分隔去重后逐一校验，未知/弃用返回错误（端点映射 422）。
func shareStreamCollectors(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return append([]string(nil), collectors.PluginOrder...), nil
	}
	seen := map[string]bool{}
	names := make([]string, 0)
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	for _, name := range names {
		if !shareStreamIsCurrentCollector(name) {
			if name == "io" {
				return nil, errors.New("collector io is deprecated; use new_io_usage")
			}
			return nil, errors.New("unknown collector")
		}
	}
	return names, nil
}

// shareStreamIsCurrentCollector 判定采集器是否属于当前集合（排除已弃用的 io）。
func shareStreamIsCurrentCollector(name string) bool {
	for _, current := range collectors.PluginOrder {
		if current == name {
			return true
		}
	}
	return false
}

// shareStreamMaxRecords 解析 max_records（缺省 100000；非 1..100000 → 422）。
func shareStreamMaxRecords(c *gin.Context) (int, bool) {
	raw := c.Query("max_records")
	if raw == "" {
		return shareStreamDefaultMaxRecords, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > shareStreamMaxRecordsLimit {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid max_records")
		return 0, false
	}
	return value, true
}

// decodeShareStreamResumeBody 对齐 api/stream_body.continuation_cursor 的 POST 分支：
// 仅接受未压缩的 application/json 单键体 {"cursor": "..."}（非 JSON → 415、超限 → 413、
// 形状非法/重复键/尾随内容 → 400）。
func decodeShareStreamResumeBody(c *gin.Context) (string, bool) {
	contentType := strings.TrimSpace(strings.Split(c.GetHeader("Content-Type"), ";")[0])
	if !strings.EqualFold(contentType, "application/json") || c.GetHeader("Content-Encoding") != "" {
		writeStreamPreStartError(c, http.StatusUnsupportedMediaType, "uncompressed application/json required")
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, shareStreamMaxResumeBody+1))
	if err != nil {
		writeStreamPreStartError(c, http.StatusBadRequest, "invalid continuation body")
		return "", false
	}
	if len(body) > shareStreamMaxResumeBody {
		writeStreamPreStartError(c, http.StatusRequestEntityTooLarge, "continuation body too large")
		return "", false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var payload struct {
		Cursor string `json:"cursor"`
	}
	if err := decoder.Decode(&payload); err != nil || payload.Cursor == "" {
		writeStreamPreStartError(c, http.StatusBadRequest, "invalid continuation body")
		return "", false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeStreamPreStartError(c, http.StatusBadRequest, "invalid continuation body")
		return "", false
	}
	return payload.Cursor, true
}

// shareStreamClusterNames 对齐 TAP 对 cluster 查询参数的归一化：按逗号拆分，
// 每项剥离 `:<tag>` 后缀（Name:tag1:tag2 → Name）后去重。分享 token 的 cluster_name
// 可能是集群别名（如 IHEPCondor）；legacy 用它（而非管理 API 的长名）作为 TAP
// 查询参数，故 meta.clusters 取该别名而非 meta.Name。
func shareStreamClusterNames(requested string) []string {
	seen := map[string]bool{}
	names := make([]string, 0)
	for _, part := range strings.Split(requested, ",") {
		name := strings.TrimSpace(part)
		if idx := strings.Index(name, ":"); idx >= 0 {
			name = strings.TrimSpace(name[:idx])
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

// shareStreamIndices 返回**首个**选中采集器的通配符索引（对齐 legacy 逐采集器发起
// TAP 请求时 first-meta-wins 的可观测形状；默认列表首项为 cpumem）。
// 无注册中心时返回空列表（生产由 config.Load 保证注册中心非空）。
func (h *shareHandler) shareStreamIndices(collector string) []string {
	if h.deps.Config == nil || h.deps.Config.Registry == nil {
		return []string{}
	}
	return []string{h.deps.Config.Registry.RenderIndexName(collector, "*")}
}

// shareStreamPageSize 对齐 TAP page_size=auto 协商（internal/service/stream_request.go
// recommendedPageSize）：取该采集器在注册中心的推荐 stream_page_size，
// 缺省回退全局 TAP_STREAM_PAGE_SIZE（默认 500）。首个采集器单独协商。
func (h *shareHandler) shareStreamPageSize(collector string) int {
	if h.deps.Config != nil && h.deps.Config.Registry != nil {
		if ps := h.deps.Config.Registry.GetStreamPageSize(collector); ps > 0 {
			return ps
		}
	}
	if h.deps.Config != nil && h.deps.Config.StreamPageSize > 0 {
		return h.deps.Config.StreamPageSize
	}
	return shareStreamDefaultPageSize
}

// shareStreamCursorScope 对齐 StreamClient.cursor_scope：配置了共享游标密钥为
// shared_key，否则进程内游标 process_local（Go 分享流无跨进程续传，故恒 process_local）。
func (h *shareHandler) shareStreamCursorScope() string {
	if h.deps.Config != nil && h.deps.Config.StreamCursorKey != "" {
		return shareStreamCursorScopeShared
	}
	return shareStreamCursorScopeLocal
}

// shareStreamStopReason 对齐 done 终止语义：完整 → exhausted，否则 upstream_partial。
func shareStreamStopReason(truncated bool) string {
	if truncated {
		return "upstream_partial"
	}
	return "exhausted"
}
