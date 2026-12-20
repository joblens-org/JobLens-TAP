// jobs_ts_test.go 固化 cluster_timeseries 端点的授权链、参数校验与信封形态
//（方案 v4.1 Task 5 vizapi 层）：401 门卫 / 参数缺省与白名单 400 / 必填 422 /
// fake timeseriesService 注入与 refs 透传 / 404·502 / null 断线点真实 HTTP JSON。

package vizapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/monitor"
)

// fakeTS 是 timeseriesService 的测试替身：捕获调用参数并回放结果。
type fakeTS struct {
	calls int
	rc    *jobs.ResolvedCluster
	p     monitor.TSParams
	ret   *monitor.TSResult
	err   error
}

func (f *fakeTS) ClusterTimeseries(_ context.Context, rc *jobs.ResolvedCluster, p monitor.TSParams) (*monitor.TSResult, error) {
	f.calls++
	f.rc = rc
	f.p = p
	return f.ret, f.err
}

// tsJobRows 构造 AllJobs 行（2 RUNNING + 1 IDLE——时序 refs 不过滤状态，
// 历史窗口内 IDLE 作业的样本同样合法）。
func tsJobRows() []map[string]any {
	return []map[string]any{
		{"jobId": "21601.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA", "owner": "wzycc"},
		{"jobId": "21602.0", "jobStatus": "RUNNING", "_cluster_tag": "tagA", "owner": "alice"},
		{"jobId": "21603.0", "jobStatus": "IDLE", "_cluster_tag": "tagB", "owner": "bob"},
	}
}

// newTSRouter 构造 cluster_timeseries 测试路由：注入 AllJobs 行与 fake 服务。
func newTSRouter(t *testing.T, rows []map[string]any, fake *fakeTS) *gin.Engine {
	t.Helper()
	return newTestRouter(t, nil, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return rows, false, nil
		})
		h.ts = fake
	})
}

const tsQueryBase = "/api/v2/joblens/cluster_timeseries?cluster_name=c1" +
	"&from=2026-11-03T10:00:00%2B08:00&to=2026-11-03T11:00:00%2B08:00"

// tsPtrFloat 构造 *float64（null 断线契约用 nil 与实测零区分）。
func tsPtrFloat(v float64) *float64 { return &v }

// 缺省参数：collector=cpumem / group_by=none / top_n=20 / interval=60s，
// refs 为全量 AllJobs 行的 (jobId, _cluster_tag) 去重配对（不过滤 RUNNING）。
func TestClusterTimeseriesEndpointDefaults(t *testing.T) {
	fake := &fakeTS{ret: &monitor.TSResult{
		Timestamps: []string{"2026-11-03T02:00:00Z"},
		Metrics:    map[string]map[string][]*float64{"cpu_percent": {"total": {tsPtrFloat(100)}}},
	}}
	r := newTSRouter(t, tsJobRows(), fake)
	code, body := doGet(t, r, tsQueryBase)
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if _, ok := body["meta"]; !ok {
		t.Fatal("新信封应含 meta")
	}
	data := dataObject(t, body)
	ts, ok := data["timestamps"].([]any)
	if !ok || len(ts) != 1 {
		t.Fatalf("data.timestamps 应为数组：%#v", data["timestamps"])
	}
	metrics, ok := data["metrics"].(map[string]any)
	if !ok {
		t.Fatalf("data.metrics 应为对象：%#v", data["metrics"])
	}
	if _, ok := metrics["cpu_percent"]; !ok {
		t.Fatalf("data.metrics 应含 cpu_percent：%#v", metrics)
	}

	if fake.calls != 1 {
		t.Fatalf("ts 调用次数=%d", fake.calls)
	}
	if fake.rc == nil {
		t.Fatal("应传入解析后的 rc")
	}
	if fake.p.Collector != "cpumem" || fake.p.GroupBy != "none" {
		t.Fatalf("collector/group_by 缺省应为 cpumem/none：%q/%q", fake.p.Collector, fake.p.GroupBy)
	}
	if fake.p.TopN != 20 {
		t.Fatalf("top_n 缺省应为 20：%d", fake.p.TopN)
	}
	if fake.p.Interval != time.Minute {
		t.Fatalf("interval 缺省应为 60s：%s", fake.p.Interval)
	}
	wantRefs := []monitor.JobRef{
		{JobID: "21601.0", Tag: "tagA"},
		{JobID: "21602.0", Tag: "tagA"},
		{JobID: "21603.0", Tag: "tagB"},
	}
	if !reflect.DeepEqual(fake.p.AuthorizedRefs, wantRefs) {
		t.Fatalf("refs=%v want %v", fake.p.AuthorizedRefs, wantRefs)
	}
	if fake.p.From != "2026-11-03T10:00:00+08:00" || fake.p.To != "2026-11-03T11:00:00+08:00" {
		t.Fatalf("from/to 应原样透传：%q/%q", fake.p.From, fake.p.To)
	}
}

// 显式参数透传：collector/group_by/top_n/interval 全部生效。
func TestClusterTimeseriesEndpointExplicitParams(t *testing.T) {
	fake := &fakeTS{ret: &monitor.TSResult{Timestamps: []string{}, Metrics: map[string]map[string][]*float64{}}}
	r := newTSRouter(t, tsJobRows(), fake)
	code, body := doGet(t, r, tsQueryBase+"&collector=gpu&group_by=host&top_n=5&interval=5m&target_username=bob")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if fake.p.Collector != "gpu" || fake.p.GroupBy != "host" {
		t.Fatalf("collector/group_by 透传不符：%q/%q", fake.p.Collector, fake.p.GroupBy)
	}
	if fake.p.TopN != 5 {
		t.Fatalf("top_n=5 透传不符：%d", fake.p.TopN)
	}
	if fake.p.Interval != 5*time.Minute {
		t.Fatalf("interval=5m 透传不符：%s", fake.p.Interval)
	}
}

// 参数校验（全部在 ts 服务调用前拒绝，400 INVALID_REQUEST 信封）：
// top_n 显式越界（0/-1/51）与非整数、interval 非法格式与越界、collector/group_by 白名单。
func TestClusterTimeseriesEndpointInvalidParams(t *testing.T) {
	for name, query := range map[string]string{
		"top_n=0":      tsQueryBase + "&top_n=0&group_by=job",
		"top_n=51":     tsQueryBase + "&top_n=51&group_by=job",
		"top_n=-1":     tsQueryBase + "&top_n=-1&group_by=job",
		"top_n 非整数":    tsQueryBase + "&top_n=abc",
		"interval 非法":  tsQueryBase + "&interval=abc",
		"interval<60s": tsQueryBase + "&interval=59s",
		"interval>1h":  tsQueryBase + "&interval=2h",
		"collector 越界": tsQueryBase + "&collector=io",
		"group_by 越界":  tsQueryBase + "&group_by=user",
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeTS{}
			r := newTSRouter(t, tsJobRows(), fake)
			code, body := doGet(t, r, query)
			if code != http.StatusBadRequest {
				t.Fatalf("code=%d body=%v", code, body)
			}
			errObj, ok := body["error"].(map[string]any)
			if !ok || errObj["code"] != "INVALID_REQUEST" {
				t.Fatalf("应为 INVALID_REQUEST 错误信封：%#v", body["error"])
			}
			if fake.calls != 0 {
				t.Fatalf("400 不应触发 ts 查询，实际 %d 次", fake.calls)
			}
		})
	}
}

// none 模式忽略 TopN：group_by=none 携带越界 top_n=99 不拒绝，原样透传。
func TestClusterTimeseriesEndpointNoneIgnoresTopN(t *testing.T) {
	fake := &fakeTS{ret: &monitor.TSResult{Timestamps: []string{}, Metrics: map[string]map[string][]*float64{}}}
	r := newTSRouter(t, tsJobRows(), fake)
	code, body := doGet(t, r, tsQueryBase+"&top_n=99")
	if code != http.StatusOK {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if fake.p.TopN != 99 {
		t.Fatalf("none 模式 top_n 应原样透传：%d", fake.p.TopN)
	}
}

// 必填校验：cluster_name/from/to 缺失 → FastAPI 请求校验形态 422（同 clusterOverview）。
func TestClusterTimeseriesEndpointMissingParams422(t *testing.T) {
	for name, query := range map[string]string{
		"cluster_name 缺失": "/api/v2/joblens/cluster_timeseries?from=x&to=y",
		"from 缺失":         "/api/v2/joblens/cluster_timeseries?cluster_name=c1&to=y",
		"to 缺失":           "/api/v2/joblens/cluster_timeseries?cluster_name=c1&from=x",
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeTS{}
			r := newTSRouter(t, tsJobRows(), fake)
			code, body := doGet(t, r, query)
			if code != http.StatusUnprocessableEntity {
				t.Fatalf("code=%d want 422 body=%v", code, body)
			}
			if _, ok := body["detail"].([]any); !ok {
				t.Fatalf("detail=%#v", body["detail"])
			}
			if fake.calls != 0 {
				t.Fatal("422 不应触发 ts 查询")
			}
		})
	}
}

// 无会话 401：external_ticket 模式无会话 → {"detail":"No valid session"}，
// 且不触发任何下游调用（门卫对齐 clusterOverview/runningJobsLive）。
func TestClusterTimeseriesEndpointNoSession401(t *testing.T) {
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "external_ticket"
	fake := &fakeTS{}
	r := newTestRouter(t, cfg, func(h *jobHandler) {
		withResolveAndJobs(h, func(context.Context, *jobs.ResolvedCluster, string, []string) ([]map[string]any, bool, error) {
			return tsJobRows(), false, nil
		})
		h.ts = fake
	})
	code, body := doGet(t, r, tsQueryBase)
	if code != http.StatusUnauthorized {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] != "No valid session" {
		t.Fatalf("detail=%v", body["detail"])
	}
	if fake.calls != 0 {
		t.Fatal("401 不应触发 ts 查询")
	}
}

// 错误映射：ts 参数校验错误 → 400 INVALID_REQUEST；其余 ts 失败 → 502 detail。
func TestClusterTimeseriesEndpointErrorMapping(t *testing.T) {
	t.Run("TSValidationError → 400", func(t *testing.T) {
		fake := &fakeTS{err: &monitor.TSValidationError{Msg: "窗超 24h"}}
		r := newTSRouter(t, tsJobRows(), fake)
		code, body := doGet(t, r, tsQueryBase)
		if code != http.StatusBadRequest {
			t.Fatalf("code=%d body=%v", code, body)
		}
		errObj := body["error"].(map[string]any)
		if errObj["code"] != "INVALID_REQUEST" {
			t.Fatalf("code=%v", errObj["code"])
		}
	})
	t.Run("其他失败 → 502", func(t *testing.T) {
		fake := &fakeTS{err: errors.New("es down")}
		r := newTSRouter(t, tsJobRows(), fake)
		code, body := doGet(t, r, tsQueryBase)
		if code != http.StatusBadGateway {
			t.Fatalf("code=%d body=%v", code, body)
		}
		if body["detail"] == nil {
			t.Fatalf("detail=%v", body["detail"])
		}
	})
}

// 集群不存在/被隐藏 404：真实 Manager + 隐藏列表（完整链路，同 Task 3/4 错误码契约）。
func TestClusterTimeseriesEndpointHiddenCluster404(t *testing.T) {
	mgr := newClusterManager(t, []map[string]any{clusterMetaJSON("c2", "condor", "", "t2")})
	r := newManagerRouter(t, mgr, []string{"c2"}, nil)
	code, body := doGet(t, r, tsQueryBase)
	if code != http.StatusNotFound {
		t.Fatalf("code=%d body=%v", code, body)
	}
	if body["detail"] == nil {
		t.Fatalf("detail=%v", body["detail"])
	}
}

// null 断线契约：真实 HTTP JSON 中序列必须为 [100,null,0]（nil→null 原样保留，
// 不得补零），解码后中间点为 nil。
func TestClusterTimeseriesEndpointNullPointSerialization(t *testing.T) {
	zero := 0.0
	fake := &fakeTS{ret: &monitor.TSResult{
		Timestamps: []string{"t0", "t1", "t2"},
		Metrics: map[string]map[string][]*float64{
			"cpu_percent": {"h1": {tsPtrFloat(100), nil, &zero}},
		},
	}}
	r := newTSRouter(t, tsJobRows(), fake)
	req := httptest.NewRequest(http.MethodGet, tsQueryBase, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	if !strings.Contains(raw, `"h1":[100,null,0]`) {
		t.Fatalf("HTTP JSON 应含 [100,null,0]：%s", raw)
	}
	var body struct {
		Data struct {
			Timestamps []string                         `json:"timestamps"`
			Metrics    map[string]map[string][]*float64 `json:"metrics"`
		} `json:"data"`
	}
	if json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("decode: %s", raw)
	}
	series := body.Data.Metrics["cpu_percent"]["h1"]
	if len(series) != 3 || series[0] == nil || series[1] != nil || series[2] == nil || *series[2] != 0 {
		t.Fatalf("解码后序列应为 [100,null,0]：%v", series)
	}
	if !strings.Contains(raw, `"timestamps":[`) {
		t.Fatalf("data.timestamps 键名不符：%s", raw)
	}
}
