package detail

// 详情流协议 v2 常量（移植 legacy/backend/services/detail_protocol.py）。
//
// 契约红线（wire contract）：
//   - additive-only：新字段只允许加在 meta 与 section payload 内；
//   - aggregation 枚举固定为 min|max|raw，不得扩充；
//   - 帧类型仍为 meta|section|error|done。
const (
	ProtocolVersion = 2

	MetaRepresentation = "representation"
	MetaBucketWidthMS  = "bucket_width_ms"
	MetaTargetPoints   = "target_points"
	MetaTailIncomplete = "tail_incomplete"
	MetaChartID        = "chart_id"
)

// AggregationValues aggregation 枚举红线：只许 min|max|raw。
var AggregationValues = []string{"min", "max", "raw"}
