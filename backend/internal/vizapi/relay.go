// Agent 数据中转使用集中授权的精确引用与生命周期，不复用旧授权范围的缓存。
package vizapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/collectors"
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
		// 集群不存在/内部解析失败：对齐 legacy 的兜底 502（token 不入日志）。
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}

	aggregated, err := share.AggregateJobData(c.Request.Context(), h.relaySource, input)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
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

// relayInput 只消费已授权 scope，不根据请求身份重新展开集群引用。
func (h *shareHandler) relayInput(c *gin.Context, fromTime, toTime string) (share.RelayInput, error) {
	scope := requestJobScope(c.Request.Context())
	if scope == nil {
		return share.RelayInput{}, errors.New("authorized scope missing")
	}
	from, to, err := scope.ClampWindow(fromTime, toTime)
	if err != nil {
		return share.RelayInput{}, err
	}
	return share.RelayInput{
		ClusterName:    scope.ClusterName(),
		ClusterType:    scope.ResolvedCluster().Type,
		AuthorizedRefs: scope.ClusterRefs(),
		Tags:           scope.Tags(),
		JobID:          scope.JobID(),
		FromTime:       from,
		ToTime:         to,
		Collectors:     append([]string(nil), collectors.PluginOrder...),
	}, nil
}
