"""详情流协议 v2 — 版本号与 additive 字段名的单一来源。

所有对外发出 protocol_version 的车道（详情流、raw 标量流、share/raw 流、
share token 创建响应）都必须引用本模块的常量，禁止内联数字字面量。

契约红线（wire contract，外部消费者——share/agent 车道与外部 AI agent——
同样可见，违反任何一条即破坏性变更）：
- additive-only：新字段只允许加在 meta 与 section payload 内；不得删除、
  改名或改变任何既有 meta/section/done 字段的语义。
- aggregation 枚举固定为 min|max|raw（AGGREGATION_VALUES），不得扩充。
- 不得新增事件类型：帧类型仍为 meta|section|error|done，旧前端
  discriminatedUnion 必须仍能解析 v2 帧。
- v1 消费者必须仍能解析 v2 帧：v1 的 required 键集在 v2 中原样保留，
  未知额外键一律容忍。

covered_until 语义（v1 沿用、v2 不变）：数据视界 —— 存在尾桶时为尾桶起点，
无尾桶时为查询 to。前端回查窗口必须覆盖 [covered_until, to]，据此推进覆盖
水位而不是仅凭 done.complete。

v2 meta 字段名常量（值即线上字段名，勿改；由 v2 管线按可用性填充）：
- representation：单图表示（raw|bucket），流式判定后由管线决定，meta 时不可知。
- bucket_width_ms：epoch 对齐桶宽（毫秒）。
- target_points：目标点数。
- tail_incomplete：尾桶未完结标记，由管线在流结束路径决定。
- chart_id：稳定图标识，来自图表级请求模型。

v2 退役字段（detail-pipeline-performance todo #6 授权，属文档化的
additive-only 兼容删除）：``iops_without_predecessor`` 与
``predecessor_policy`` 随 IOPS 前驱差分从详情发射路径移除而不再发出。
v1 消费者的 required 键集仅 protocol_version/from/to，键缺失不影响滚动解析。
"""
from typing import Final

PROTOCOL_VERSION: Final[int] = 2

META_REPRESENTATION: Final[str] = "representation"
META_BUCKET_WIDTH_MS: Final[str] = "bucket_width_ms"
META_TARGET_POINTS: Final[str] = "target_points"
META_TAIL_INCOMPLETE: Final[str] = "tail_incomplete"
META_CHART_ID: Final[str] = "chart_id"

# aggregation 枚举红线：只许 min|max|raw，扩充即破坏旧前端 discriminatedUnion。
AGGREGATION_VALUES: Final[tuple[str, ...]] = ("min", "max", "raw")
