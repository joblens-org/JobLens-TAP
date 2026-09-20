// Agent 数据中转使用集中授权的精确引用与生命周期，不复用旧授权范围的缓存。
package vizapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/viz/jobs"
	"github.com/joblens/tap/internal/viz/share"
)

// relayGeneratedAt 对齐 Python datetime.now(timezone.utc).isoformat()
// （+00:00 后缀、微秒精度；与 store 的 pythonISO 同族）。
func relayGeneratedAt() string {
	return time.Now().UTC().Truncate(time.Microsecond).
		Format("2006-01-02T15:04:05.999999-07:00")
}

// getJobData 作业数据聚合（原 share 面 GET /share/{token} 迁入访问令牌面）：
// 令牌和作业授权由中间件完成，时间窗裁剪后进行有界聚合。
func (h *shareHandler) getJobData(c *gin.Context) {
	row := agentTokenFromContext(c)
	if row == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	token := c.Param("token")
	clusterName := c.Param("cluster")
	jobID := c.Param("job")
	fromTime := c.Query("from")
	toTime := c.Query("to")

	// 对齐 Python `bool(from_time) != bool(to_time)`：空串视为未提供。
	if (fromTime != "") != (toTime != "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be provided together"})
		return
	}

	input, err := h.relayInput(c, fromTime, toTime)
	if err != nil {
		writeJobWindowError(c, err)
		return
	}

	aggregated, err := share.AggregateJobData(c.Request.Context(), h.relaySource, input)
	if err != nil {
		writeJobWindowError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"job": gin.H{
			"cluster_name": clusterName,
			"job_id":       jobID,
		},
		"introduction_url": share.BuildIntroURL(h.publicBaseURL(c), token),
		"generated_at":     relayGeneratedAt(),
		"data":             aggregated,
	})
}

// writeJobWindowError 统一映射数据读取的窗口错误：请求窗口与作业授权区间无交集
// （或 from/to 无法解析）是永久参数错误 → 422，不可重试；其余按上游故障 502 输出
// （保持既有 error/tap_message 响应体）。compat JSON、stream、coverage 共用。
func writeJobWindowError(c *gin.Context, err error) {
	if errors.Is(err, jobs.ErrInvalidJobWindow) {
		abortDetail(c, http.StatusUnprocessableEntity, "requested window is invalid or does not overlap the authorized job window")
		return
	}
	c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
}

// relayInput 只消费已授权 scope，不根据请求身份重新展开集群引用。
func (h *shareHandler) relayInput(c *gin.Context, fromTime, toTime string) (share.RelayInput, error) {
	scope := requestJobScope(c.Request.Context())
	if scope == nil {
		return share.RelayInput{}, errors.New("authorized scope missing")
	}
	windows, err := scope.TagWindows(fromTime, toTime)
	if err != nil {
		return share.RelayInput{}, err
	}
	refs := make([]string, 0, len(windows))
	byRef := make(map[string]share.CoverageWindow, len(windows))
	for _, window := range windows {
		refs = append(refs, window.ClusterRef)
		byRef[window.ClusterRef] = share.CoverageWindow{From: window.From, To: window.To}
	}
	return share.RelayInput{
		Windows:        byRef,
		ClusterName:    scope.ClusterName(),
		ClusterType:    scope.ResolvedCluster().Type,
		AuthorizedRefs: refs,
		Tags:           scope.Tags(),
		JobID:          scope.JobID(),
		FromTime:       windows[0].From,
		ToTime:         windows[0].To,
		Collectors:     append([]string(nil), collectors.PluginOrder...),
	}, nil
}
