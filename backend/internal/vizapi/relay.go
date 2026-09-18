// relay.go 免认证数据中转端点 GET /api/v2/share/{token}（Phase 3 Task 8）。
//
// 移植权威：legacy/backend/api/relay.py（HTTP 语义）与 legacy/backend/share/relay.py
// （聚合预算与 TTL/LRU 缓存）。
//
// 路径合并：legacy 的「PAGE_CAP=20 页 TAP HTTP 循环」改为**单条共享 PIT 流消费**
// （internal/viz/share.AggregateJobData + QueryRelaySource），页数/记录/墙钟三重
// 预算与 60s TTL / 16 容量 / 32MB 单条上限的进程内缓存保持不变；full_range（无
// from/to）复用 Phase 2 的时间范围发现语义（无数据 → 空列表成功，不是错误）。
//
// 响应采用标准 HTTP 语义（非内部 {status,msg,data} envelope）：
//
//	200 {job, introduction_url, generated_at, data:{records, pagination}}
//	404 token 不存在 / 410 token 过期或撤销 / 400 from/to 未成对 / 502 上游失败
//
// token 值绝不写入响应或日志（/api/v2/share/ 前缀已由 middleware.RedactTokenPath
// 覆盖，见 internal/middleware/viz_log.go）。
//
// # 已知偏差（相对 legacy）
//
//   - 免认证 NDJSON 流车道（legacy api/streaming.py 的 GET/POST
//     /share/{token}/stream）不在本任务移植范围（T8 READ FIRST 与文件清单均未包含
//     streaming.py；test_stream_authorized_http 仅取 availability 部分）。MERGES
//     的「share stream = direct passthrough」由本 relay 的**单条 PIT 流直出记录**
//     落实：记录不再经 Python 侧 StreamMessage 解析/重编码。
//   - generated_at 用 `+00:00` 后缀格式对齐 Python datetime.isoformat（非 RFC3339 的 Z）。
package vizapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/collectors"
	"github.com/joblens/tap/internal/viz/share"
)

// relayGeneratedAt 对齐 Python datetime.now(timezone.utc).isoformat()
// （+00:00 后缀、微秒精度；与 store 的 pythonISO 同族）。
func relayGeneratedAt() string {
	return time.Now().UTC().Truncate(time.Microsecond).
		Format("2006-01-02T15:04:05.999999-07:00")
}

// getSharedJobData 对齐 get_shared_job_data（relay.py:45-104）：
// token 校验 → from/to 配对 → 聚合（带缓存）→ touch → 标准 JSON 响应。
func (h *shareHandler) getSharedJobData(c *gin.Context) {
	token := c.Param("token")
	fromTime := c.Query("from")
	toTime := c.Query("to")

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
		// 先验 token 再查缓存，保证撤销/过期即时生效。
		c.JSON(http.StatusGone, gin.H{"error": "share token expired or revoked"})
		return
	}
	// 对齐 Python `bool(from_time) != bool(to_time)`：空串视为未提供。
	if (fromTime != "") != (toTime != "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be provided together"})
		return
	}
	hasRange := fromTime != "" && toTime != ""

	input, err := h.relayInput(row.ClusterName, row.JobID, row.UserGroups, fromTime, toTime)
	if err != nil {
		// 集群不存在/内部解析失败：对齐 legacy 的兜底 502（token 不入日志）。
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}

	var aggregated *share.Aggregate
	if hasRange {
		// 带时间范围：不缓存（对齐 legacy）。
		aggregated, err = share.AggregateJobData(c.Request.Context(), h.relaySource, input)
	} else {
		cache := share.RelayCache()
		if cached, ok := cache.Get(token); ok {
			aggregated, _ = cached.(*share.Aggregate)
		}
		if aggregated == nil {
			aggregated, err = share.AggregateJobData(c.Request.Context(), h.relaySource, input)
			if err == nil {
				// 失败不缓存（err != nil 时不 Set）。
				cache.Set(token, aggregated)
			}
		}
	}
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}

	if err := h.deps.Store.TouchShareToken(c.Request.Context(), token); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream TAP query failed", "tap_message": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"job": gin.H{
			"cluster_name": row.ClusterName,
			"job_id":       row.JobID,
		},
		"introduction_url": share.BuildIntroURL(h.publicBaseURL(c)),
		"generated_at":     relayGeneratedAt(),
		"data":             aggregated,
	})
}

// relayInput 把分享 token 行解析为聚合输入：真实集群名、集群类型、已授权 tags。
//
// 对齐 legacy aggregate_job_data → tap_query_raw_by_cluster 的集群解析：
// slurm 直接用集群名；condor 按 group_schedd_map 解析 tags 后逐 tag 拼 `name:tag`。
func (h *shareHandler) relayInput(clusterName, jobID, userGroupsRaw, fromTime, toTime string) (share.RelayInput, error) {
	if h.deps.Cluster == nil {
		return share.RelayInput{}, errors.New("cluster manager unavailable")
	}
	meta, ok := h.deps.Cluster.Get(clusterName)
	if !ok || meta == nil {
		return share.RelayInput{}, errors.New("cluster not found: " + clusterName)
	}
	groups := share.ParseUserGroups(userGroupsRaw)
	var entry cluster.MappingEntry
	if h.mappings != nil {
		if e, ok := h.mappings.Entry(meta.Name); ok {
			entry = e
		}
	}
	tags := cluster.ResolveTags(meta, entry, groups)
	return share.RelayInput{
		ClusterName: meta.Name,
		ClusterType: meta.Type,
		Tags:        tags,
		JobID:       jobID,
		FromTime:    fromTime,
		ToTime:      toTime,
		Collectors:  append([]string(nil), collectors.PluginOrder...),
	}, nil
}
