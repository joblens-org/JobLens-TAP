// streaming.go 前端面详情流路由（移植 legacy/backend/api/streaming.py 的
// monitor_stream + services/stream_response.py 的 CheckedStreamResponse）。
//
// 路径合并（Phase 3 Task 6）：本路由直接调用 Phase 2 的进程内
// detail.SelectedDetailStream，不再经 viz→TAP HTTP/NDJSON 中间层；但对外可观察
// 行为（状态码、错误体形态、响应头、error 帧、流前/流后语义、集群拆分）与 Python
// 基线逐条对齐（见 docs/contracts/stream-v2.md §2 与 http-api.md §2）。
//
// 与 legacy 的已知边界（见报告"偏差"）：
//   - job_visible_to_user 的 403 "job is not visible" 已在集群解析后接线
//     （StreamDeps.Jobs，见 handle 中「作业可见性」段）；
//   - admin + target_username 的远端用户组查询（_remote_user_groups）同属 auth 面，
//     当前回退到会话组（仅 owner 归属按 admin 代查覆盖）；
//   - ScalarSource/LookbackSeconds/DetailRecords/TotalTimeout 等 StreamSettings 字段
//     尚未收编进 VizConfig，故按同名环境变量解析（对齐 legacy 运行时语义）。
package vizapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/joblens/tap/internal/viz/usergroups"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

// StreamDeps 详情流路由依赖（T9/T11 装配用）。
type StreamDeps struct {
	Config  *config.Config
	Store   *store.Store
	Query   *service.QueryService
	Cluster *cluster.Manager
	// Jobs 提供 job_visible_to_user（T5/T6 共用的作业可见性服务）；生产装配必注入。
	Jobs *jobs.Service
}

// RegisterStreamRoutes 注册前端面详情流路由；调用方将其挂到 /api/v2 路由组。
func RegisterStreamRoutes(rg *gin.RouterGroup, deps StreamDeps) {
	h := newStreamHandler(deps)
	h.register(rg)
}

// detailStreamRequest 对齐 legacy DetailRequest（extra=forbid）。
// 指针字段区分「缺省/null」与「显式提供」；sections/outputs 用 []string 区分
// nil（缺省/null）与 []（显式空，触发 empty selection 422）。
type detailStreamRequest struct {
	JobID          *string           `json:"jobId"`
	ClusterName    *string           `json:"cluster_name"`
	StartTime      *string           `json:"start_time"`
	EndTime        *string           `json:"end_time"`
	Since          *string           `json:"since"`
	Sections       []string          `json:"sections"`
	Outputs        []string          `json:"outputs"`
	UserGroups     []string          `json:"user_groups"`
	TargetUsername *string           `json:"target_username"`
	MaxPoints      *int              `json:"max_points"`
	Charts         []json.RawMessage `json:"charts"`
}

// streamRuntimeSettings 对齐 legacy tap/stream_config.py StreamSettings() 的运行时
// 环境变量子集。VizConfig 目前未收录这些字段，故此处按同名 JOBLENS_STREAM_* 变量
// 解析并以 legacy 默认值兜底（T9/T11 应收编进 config）。
type streamRuntimeSettings struct {
	ScalarSource    string
	LookbackSeconds int
	DetailRecords   int
	TotalTimeout    time.Duration
}

// streamHandler 持有路由级共享状态：准入计数器（进程内单例语义，对齐 Python
// StreamClient 的 reserve 原语）、集群映射（condor tag 解析）、运行时设置。
type streamHandler struct {
	deps      StreamDeps
	admission *detail.Admission
	mappings  *cluster.Mappings
	settings  streamRuntimeSettings
	// newUpstream 上游工厂：生产绑定 QueryService；测试注入 fake。
	newUpstream func(clusterRef, job string) detail.RecordStream
	// jobVisible 作业可见性接缝（生产绑定 jobs.Service.JobVisibleToUser）；
	// 测试注入 fake。nil 表示未装配，请求按内部错误失败关闭，绝不跳过检查。
	jobVisible func(ctx context.Context, clusterName, username, jobID string, groups []string, groupsStr *string) (bool, error)
}

func newStreamHandler(deps StreamDeps) *streamHandler {
	h := &streamHandler{
		deps:      deps,
		mappings:  loadClusterMappings(deps.Config),
		settings:  loadStreamRuntimeSettings(),
		admission: detail.NewAdmission(admissionLimits(deps.Config)),
	}
	h.newUpstream = h.defaultNewUpstream
	if deps.Jobs != nil {
		h.jobVisible = deps.Jobs.JobVisibleToUser
	}
	return h
}

func (h *streamHandler) register(rg *gin.RouterGroup) {
	rg.POST("/joblens/job_monitor_data/stream", h.handle)
}

// admissionLimits 从 VizConfig 取准入维度；缺失/非法时 NewAdmission 回退 legacy 默认。
func admissionLimits(cfg *config.Config) detail.AdmissionLimits {
	if cfg == nil {
		return detail.DefaultAdmissionLimits()
	}
	v := cfg.Viz
	return detail.AdmissionLimits{
		Total:   v.StreamAdmissionTotal,
		Agent:   v.StreamAdmissionAgent,
		Subject: v.StreamAdmissionSubject,
		Cluster: v.StreamAdmissionCluster,
	}
}

// defaultNewUpstream 构造绑定 QueryService 的进程内上游流（共享 PIT）。
// 准入已在路由层（流前）完成，故此处不再重复计数；单层拉取预算来自 VizConfig。
func (h *streamHandler) defaultNewUpstream(clusterRef, job string) detail.RecordStream {
	var budget service.StreamBudget
	var concurrency int
	if h.deps.Config != nil {
		budget = service.StreamBudget{
			MaxRecords: h.deps.Config.Viz.StreamMaxRecords,
			MaxBytes:   h.deps.Config.Viz.StreamMaxBytes,
		}
		concurrency = h.deps.Config.Viz.StreamBranchConcurrency
	}
	return detail.NewServiceRecordStream(h.deps.Query, detail.UpstreamConfig{
		ClusterRef:  clusterRef,
		Job:         job,
		Concurrency: concurrency,
		Budget:      budget,
	})
}

// handle 是 POST /joblens/job_monitor_data/stream 的处理器。
// 校验顺序对齐 legacy monitor_stream：会话 → 时间窗 → 用户组 → 选择集 →
// 集群授权 → 准入 → 流式输出。
func (h *streamHandler) handle(c *gin.Context) {
	reqCtx := c.Request.Context()

	body, err := decodeDetailStreamRequest(c.Request.Body)
	if err != nil {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if body.JobID == nil || body.ClusterName == nil || body.StartTime == nil {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid request body")
		return
	}
	// max_points 对齐 DetailRequest 的 2..10000（pydantic Field(ge=2, le=10000)）。
	if body.MaxPoints != nil && (*body.MaxPoints < 2 || *body.MaxPoints > 10000) {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid max_points")
		return
	}

	user, err := h.resolveUser(reqCtx, c)
	if err != nil {
		writeStreamPreStartError(c, http.StatusInternalServerError, "internal error")
		return
	}
	if user == nil || user.Username == "" {
		// legacy get_username/job 依赖：无有效会话 → 401 {"detail":"No valid session"}。
		writeStreamPreStartError(c, http.StatusUnauthorized, "No valid session")
		return
	}

	// end_time 缺省取服务端 now(UTC)（对齐 api/streaming.py:205 的 `body.end_time or now`：
	// 缺省 null 与空串均回落）。
	end := nowUTCISO()
	if body.EndTime != nil && *body.EndTime != "" {
		end = *body.EndTime
	}
	start := *body.StartTime
	since := ""
	if body.Since != nil {
		since = *body.Since
	}
	startEpoch, endEpoch, ok := validTimeWindow(start, end, since)
	if !ok {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid time window")
		return
	}

	var viz *config.VizConfig
	if h.deps.Config != nil {
		viz = &h.deps.Config.Viz
	}
	groups, err := usergroups.EffectiveUserGroups(viz, usergroups.SessionGroups(user), user.Username, user.IsAdmin, body.TargetUsername, body.UserGroups)
	if err != nil {
		writeStreamPreStartError(c, http.StatusInternalServerError, "internal error")
		return
	}

	outputs, charts, windowFrom, windowTo, selErr := buildSelection(body, start, end, startEpoch, endEpoch)
	if selErr != nil {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, selErr.Error())
		return
	}

	// 集群授权（routed_cluster）：slurm 原样返回；condor 按 tag 解析，空即 403。

	// 作业可见性（对齐 streaming.py:224-231）：集群解析后、任何流输出前判定。
	// 不可见是流前 FastAPI HTTPException，返回 403 {"detail":"job is not visible"}，
	// 而非 error 帧。owner 采用 admin 代查语义（target_username 优先）。
	if h.deps.Jobs == nil {
		// 生产装配（cmd/joblens）保证注入 Jobs；nil 视为装配错误，失败关闭。
		writeStreamPreStartError(c, http.StatusInternalServerError, "internal error")
		return
	}
	owner := user.Username
	if user.IsAdmin && body.TargetUsername != nil && *body.TargetUsername != "" {
		owner = *body.TargetUsername
	}
	scope, verr := h.deps.Jobs.AuthorizeJob(reqCtx, jobs.JobAccessRequest{ClusterName: *body.ClusterName, Username: owner, JobID: *body.JobID, Groups: groups, IsAdmin: user.IsAdmin})
	if errors.Is(verr, jobs.ErrJobNotVisible) || errors.Is(verr, jobs.ErrNoSchedulerTags) {
		// 空 tag 是既有的 403 “no authorized cluster tags” 语义，保持契约不变。
		writeStreamPreStartError(c, http.StatusForbidden, "job is not visible")
		return
	}
	if verr != nil {
		writeStreamPreStartError(c, http.StatusInternalServerError, "internal error")
		return
	}
	clusterRefs := scope.ClusterRefs()
	routed := strings.Join(clusterRefs, ",")
	windowFrom, windowTo, err = scope.ClampWindow(windowFrom, windowTo)
	if err != nil {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid time window")
		return
	}
	for i := range charts {
		charts[i].From, charts[i].To, err = scope.ClampWindow(charts[i].From, charts[i].To)
		if err != nil {
			writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid chart window")
			return
		}
	}

	// 上游查询参数：raw_parameters（lookback 下调 from、collector/fields 并集）。
	raw, err := detail.RawParameters(outputs, windowFrom, windowTo, since, h.settings.LookbackSeconds, h.settings.DetailRecords)
	if err != nil {
		// 对齐 selected_detail_stream 的入口校验：空/未知选择 → unsupported_or_empty_selection。
		writeStreamCheckedError(c, http.StatusBadGateway, "unsupported_or_empty_selection")
		return
	}
	raw.From, raw.To, err = scope.ClampWindow(raw.From, raw.To)
	if err != nil {
		writeStreamPreStartError(c, http.StatusUnprocessableEntity, "invalid time window")
		return
	}
	params := map[string]string{
		"cluster":     routed,
		"job":         *body.JobID,
		"format":      "ndjson",
		"flatten":     "false", // 详情管线要求嵌套 Data，不能扁平化
		"page_size":   "auto",
		"max_records": strconv.Itoa(h.settings.DetailRecords),
		"from":        raw.From,
		"to":          raw.To,
		"collector":   raw.Collector,
		"fields":      raw.Fields,
	}

	// 准入（流前，对齐 client.reserve 于首帧前完成）：拒绝 → 429 + Retry-After: 2。
	identity := detail.QueryIdentity{Subject: user.Username, Cluster: routed, Lane: detail.LaneDetail}
	if err := h.admission.Enter(identity); err != nil {
		writeStreamCheckedError(c, http.StatusTooManyRequests, "AdmissionError")
		return
	}
	defer h.admission.Leave(identity)

	// 总超时对齐 legacy StreamSettings.total_timeout（默认 120s；VizConfig 暂无字段）。
	ctx, cancel := context.WithTimeout(reqCtx, h.settings.TotalTimeout)
	defer cancel()

	writer := newNDJSONStreamWriter(c)
	input := detail.SelectedDetailStreamInput{
		// 直接传递授权 refs，避免把集群名中的逗号误当成多集群分隔符。
		Clusters:        clusterRefs,
		Selection:       detail.DetailSelection{Outputs: outputs, MaxPoints: body.MaxPoints, Since: since, Charts: charts},
		Params:          params,
		ScalarSource:    h.settings.ScalarSource,
		LookbackSeconds: h.settings.LookbackSeconds,
		Pipeline:        detail.DefaultPipelineConfig(),
		Outbound:        &detail.OutboundBudget{},
		NewUpstream: func(clusterRef string) detail.RecordStream {
			return h.newUpstream(clusterRef, *body.JobID)
		},
	}

	err = detail.SelectedDetailStream(ctx, input, func(frame []byte) error {
		// 客户端断连/超时后不再尝试写出（避免把错误帧写给已关闭的连接）。
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return writer.write(frame)
	})
	if err == nil {
		return
	}
	// 客户端主动断连：静默终止（对齐 aclosing 释放上游，不写 error 帧）。
	if reqCtx.Err() != nil {
		return
	}
	kind := streamErrorKind(err)
	if writer.started {
		// 流已开始：HTTP 状态保持 200，追加 error 帧后终止。
		writer.writeError(kind)
		return
	}
	// 理论上不可达（前置校验已覆盖）；兜底对齐 CheckedStreamResponse 流前异常。
	writeStreamCheckedError(c, http.StatusBadGateway, kind)
}

// decodeDetailStreamRequest 严格解码（extra=forbid，对齐 pydantic ConfigDict）。
func decodeDetailStreamRequest(r io.Reader) (*detailStreamRequest, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var body detailStreamRequest
	if err := dec.Decode(&body); err != nil {
		return nil, errors.New("invalid request body")
	}
	return &body, nil
}

// resolveUser 对齐 legacy get_user_from_request + get_username/get_is_admin：
// disabled/dev 用 fallback_user；其余模式读 session cookie。
func (h *streamHandler) resolveUser(ctx context.Context, c *gin.Context) (*store.SessionUser, error) {
	mode := ""
	if h.deps.Config != nil {
		mode = h.deps.Config.Viz.AuthMode
	}
	if mode == "disabled" || mode == "dev" {
		u := auth.FallbackUser(mode)
		return &u, nil
	}
	sessionID, err := c.Cookie(auth.SessionCookieName)
	if err != nil || sessionID == "" || h.deps.Store == nil {
		return nil, nil
	}
	sess, err := h.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, nil
	}
	u := sess.User
	u.IsAdmin = u.IsAdmin || containsString(u.Permissions, auth.AdminPermission)
	return &u, nil
}

// effectiveUserGroups 对齐 _effective_user_groups：仅 admin 可用 explicit_groups 覆盖
// （防止非 admin 跨组路由越权 CWE-639）；admin + target_username 的远端查询属 auth 面，
// 当前回退会话组（见文件头"已知边界"）。
func (h *streamHandler) effectiveUserGroups(user *store.SessionUser, body *detailStreamRequest) []string {
	if user.IsAdmin && body.UserGroups != nil {
		return body.UserGroups
	}
	return user.Groups
}

// routedCluster 对齐 legacy routed_cluster + resolver：slurm 直接返回请求名；
// condor 按用户组经 CLUSTER_MAPPINGS 解析 tag，空 tag → 403。
//
// 偏差说明：legacy 在集群不存在时抛 ClusterNotFoundError（未捕获 → 500）；Go 侧
// 选择返回 404 详情体（未在契约/测试中断言），见报告。
func (h *streamHandler) routedCluster(name string, groups []string) (string, int, error) {
	if h.deps.Cluster == nil {
		return "", http.StatusNotFound, errors.New("cluster not found")
	}
	meta, ok := h.deps.Cluster.Get(name)
	if !ok {
		return "", http.StatusNotFound, errors.New("cluster not found")
	}
	if meta.Type == "slurm" {
		return name, 0, nil
	}
	var entry cluster.MappingEntry
	if h.mappings != nil {
		if e, ok := h.mappings.Entry(meta.Name); ok {
			entry = e
		}
	}
	tags := cluster.ResolveTags(meta, entry, groups)
	if len(tags) == 0 {
		return "", http.StatusForbidden, errors.New("no authorized cluster tags")
	}
	parts := make([]string, 0, len(tags))
	for _, tag := range tags {
		parts = append(parts, name+":"+tag)
	}
	return strings.Join(parts, ","), 0, nil
}

// validTimeWindow 对齐 monitor_stream 的窗口校验：start < end，且 since 落在
// [start, end] 内（任一时间不可解析 → false → 422）。
func validTimeWindow(start, end, since string) (float64, float64, bool) {
	startEpoch, err := detail.Instant(start)
	if err != nil {
		return 0, 0, false
	}
	endEpoch, err := detail.Instant(end)
	if err != nil {
		return 0, 0, false
	}
	valid := startEpoch < endEpoch
	if since != "" {
		sinceEpoch, err := detail.Instant(since)
		if err != nil {
			return 0, 0, false
		}
		valid = valid && startEpoch <= sinceEpoch && sinceEpoch <= endEpoch
	}
	return startEpoch, endEpoch, valid
}

// buildSelection 对齐 monitor_stream 的 charts/legacy 双路径选择集构造。
// 返回 outputs、charts、查询窗口（windowFrom/windowTo）。
func buildSelection(body *detailStreamRequest, start, end string, startEpoch, endEpoch float64) (map[string]string, []detail.ChartRequest, string, string, error) {
	if body.Charts != nil {
		return buildChartSelection(body.Charts, startEpoch, endEpoch)
	}
	return buildLegacySelection(body, start, end)
}

// buildChartSelection 图级路径：逐图严格解码+校验，重复 chart_id / 图窗越界 → 422。
func buildChartSelection(rawCharts []json.RawMessage, startEpoch, endEpoch float64) (map[string]string, []detail.ChartRequest, string, string, error) {
	if len(rawCharts) == 0 {
		return nil, nil, "", "", errors.New("empty charts")
	}
	charts := make([]detail.ChartRequest, 0, len(rawCharts))
	seen := map[string]bool{}
	for _, raw := range rawCharts {
		chart, err := detail.DecodeChartRequest(raw)
		if err != nil {
			return nil, nil, "", "", errors.New(validationDetail(err))
		}
		if err := chart.Validate(); err != nil {
			return nil, nil, "", "", errors.New(validationDetail(err))
		}
		if seen[chart.ChartID] {
			return nil, nil, "", "", errors.New("duplicate chart_id")
		}
		seen[chart.ChartID] = true
		// DecodeChartRequest 未填充 outputs 键序；此处补全以对齐 Python dict 插入序
		// （帧的 output/series 顺序依赖它）。
		chart.OutputOrder = chartOutputOrder(raw)
		charts = append(charts, *chart)
	}
	for i := range charts {
		fromEpoch, err := detail.Instant(charts[i].From)
		if err != nil {
			return nil, nil, "", "", errors.New("invalid time window")
		}
		toEpoch, err := detail.Instant(charts[i].To)
		if err != nil {
			return nil, nil, "", "", errors.New("invalid time window")
		}
		if !(startEpoch <= fromEpoch && toEpoch <= endEpoch) {
			return nil, nil, "", "", errors.New("chart window outside request window")
		}
	}
	outputs := map[string]string{}
	for i := range charts {
		for key, section := range charts[i].Outputs {
			outputs[key] = section
		}
	}
	// 窗口取各图 from 的最小值 / to 的最大值（Python 用字符串 min/max，保持同语义）。
	windowFrom, windowTo := charts[0].From, charts[0].To
	for i := range charts {
		if charts[i].From < windowFrom {
			windowFrom = charts[i].From
		}
		if charts[i].To > windowTo {
			windowTo = charts[i].To
		}
	}
	return outputs, charts, windowFrom, windowTo, nil
}

// buildLegacySelection 平铺 body 路径：全量 registry outputs → 按 sections/outputs 过滤，
// 合成单图 chart_id="default"（mode=raw），窗口为 [start, end]。
func buildLegacySelection(body *detailStreamRequest, start, end string) (map[string]string, []detail.ChartRequest, string, string, error) {
	outputs, order := allRegistryOutputs()
	if body.Sections != nil && len(body.Sections) == 0 {
		return nil, nil, "", "", errors.New("empty selection")
	}
	if body.Outputs != nil && len(body.Outputs) == 0 {
		return nil, nil, "", "", errors.New("empty selection")
	}
	if len(body.Sections) > 0 {
		validSections := map[string]bool{}
		for _, section := range outputs {
			validSections[section] = true
		}
		for _, section := range body.Sections {
			if !validSections[section] {
				return nil, nil, "", "", errors.New("unknown sections")
			}
		}
		want := map[string]bool{}
		for _, section := range body.Sections {
			want[section] = true
		}
		outputs, order = filterOutputs(outputs, order, func(_ string, section string) bool { return want[section] })
	}
	if len(body.Outputs) > 0 {
		for _, output := range body.Outputs {
			if _, ok := outputs[output]; !ok {
				return nil, nil, "", "", errors.New("unknown or excluded outputs")
			}
		}
		keep := map[string]bool{}
		for _, output := range body.Outputs {
			keep[output] = true
		}
		outputs, order = filterOutputs(outputs, order, func(key string, _ string) bool { return keep[key] })
	}
	chart := detail.ChartRequest{
		ChartID:     "default",
		Outputs:     outputs,
		From:        start,
		To:          end,
		Mode:        "raw",
		OutputOrder: order,
	}
	return outputs, []detail.ChartRequest{chart}, start, end, nil
}

// allRegistryOutputs 返回全量 output → section 映射及其 registry 插入序
// （对齐 detail_query 的 `for definition in COLLECTOR_REGISTRY.values()`）。
func allRegistryOutputs() (map[string]string, []string) {
	outputs := map[string]string{}
	order := []string{}
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		for _, out := range def.Outputs {
			if _, exists := outputs[out.Key]; !exists {
				order = append(order, out.Key)
			}
			outputs[out.Key] = def.Section
		}
	}
	return outputs, order
}

// filterOutputs 按 keep 谓词过滤 outputs，同时保持键序。
func filterOutputs(outputs map[string]string, order []string, keep func(key, section string) bool) (map[string]string, []string) {
	filtered := map[string]string{}
	filteredOrder := make([]string, 0, len(order))
	for _, key := range order {
		if keep(key, outputs[key]) {
			filtered[key] = outputs[key]
			filteredOrder = append(filteredOrder, key)
		}
	}
	return filtered, filteredOrder
}

// chartOutputOrder 从原始 ChartRequest JSON 提取 outputs 对象的键序。
// DecodeChartRequest 解码为 map 会丢失插入序，而 Python dict 保留 JSON 原序。
func chartOutputOrder(raw []byte) []string {
	var holder struct {
		Outputs json.RawMessage `json:"outputs"`
	}
	if err := json.Unmarshal(raw, &holder); err != nil || len(holder.Outputs) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(holder.Outputs))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil
	}
	keys := []string{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return keys
		}
		key, ok := keyTok.(string)
		if !ok {
			return keys
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}

// streamErrorKind 把管线错误映射为 error 帧的 kind（对齐 stream_response.py 的
// exc.kind / type(exc).__name__ 语义）。
func streamErrorKind(err error) string {
	var protoErr *detail.ProtocolError
	if errors.As(err, &protoErr) {
		return protoErr.Kind
	}
	var queryErr *service.QueryError
	if errors.As(err, &queryErr) {
		return queryErr.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TimeoutError"
	}
	// 兜底对齐 Python httpx.HTTPError 的类名（Go 侧上游错误无统一类型的最近等价）。
	return "HTTPError"
}

// validationDetail 提取 detail.ValidationError 的 Kind（对齐 ChartRequest ValueError
// 的 422 文案集合）。
func validationDetail(err error) string {
	var validation *detail.ValidationError
	if errors.As(err, &validation) {
		return validation.Kind
	}
	return err.Error()
}

// nowUTCISO 对齐 datetime.now(timezone.utc).isoformat()（difftest 时间戳白名单字段）。
func nowUTCISO() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// loadStreamRuntimeSettings 解析 legacy StreamSettings 的运行时环境变量子集，
// 缺省回退 legacy 默认值（raw / 60 / 10000 / 120s）。
func loadStreamRuntimeSettings() streamRuntimeSettings {
	scalar := strings.ToLower(strings.TrimSpace(os.Getenv("JOBLENS_STREAM_SCALAR_SOURCE")))
	if scalar != "timeseries" {
		scalar = "raw"
	}
	return streamRuntimeSettings{
		ScalarSource:    scalar,
		LookbackSeconds: envIntOr("JOBLENS_STREAM_LOOKBACK_SECONDS", 60),
		DetailRecords:   envIntOr("JOBLENS_STREAM_DETAIL_RECORDS", 10000),
		TotalTimeout:    time.Duration(envIntOr("JOBLENS_STREAM_TOTAL_TIMEOUT", 120)) * time.Second,
	}
}

// envIntOr 读取正整数环境变量，非法/缺失回退默认值。
func envIntOr(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

// loadClusterMappings 从 VizConfig 加载 CLUSTER_MAPPINGS（file 优先于 inline），
// 供 condor 的 group_schedd_map 解析；未配置/加载失败返回 nil（退化为全部 tags）。
func loadClusterMappings(cfg *config.Config) *cluster.Mappings {
	if cfg == nil {
		return nil
	}
	viz := cfg.Viz
	if viz.ClusterMappingsFile != "" {
		mappings, err := cluster.LoadMappings(viz.ClusterMappingsFile)
		if err != nil {
			slog.Warn("vizapi: load cluster mappings file failed", "error", err)
			return nil
		}
		return mappings
	}
	inline := strings.TrimSpace(viz.ClusterMappings)
	if inline != "" && inline != "{}" {
		mappings, err := cluster.LoadMappingsFromBytes([]byte(inline))
		if err != nil {
			slog.Warn("vizapi: parse cluster mappings failed", "error", err)
			return nil
		}
		return mappings
	}
	return nil
}

// containsString 判断字符串切片是否含目标值。
func containsString(list []string, target string) bool {
	for _, value := range list {
		if value == target {
			return true
		}
	}
	return false
}
