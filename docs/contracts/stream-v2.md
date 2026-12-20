# 详情流 v2 对外 NDJSON 协议契约（v1 冻结 + v2 变更注记）

> **契约 v2 变更（2026-09-19，公网收敛）**：帧协议本身不变（meta/records/done/error、
> 续传体边界、游标语义）；变更仅在传输路径——分享流由 `/api/v2/share/{token}/stream`
> 迁入 `/api/v2/agent/{token}/jobs/{cluster}/{job}/stream`（见 `agent-api.md` v2），
> 且全部请求由访问令牌中间件统一校验（404/410）。前端详情流（`/api/v2/joblens/job_monitor_data/stream`）
> 现要求登录会话（fail-closed）。

> 权威来源：Go 合并仓内 Python 参考快照 `legacy/backend/`（从 joblens_front/backend 导入）。
> 本文档只冻结对外可观察行为；行号均相对仓库根（如 `services/…` = `legacy/backend/services/…`）。
> 消费者：前端 `joblens_front/frontend/src/domain/detailStream.ts`（v1/v2 union zod）与 Go 重写实现（Phase 2 + difftest 白名单依据）。

> **IOPS 语义修复（2026-09-20）**：`read_iops`/`write_iops` 不再恒为 raw `[null]` /
> bucket 0（逐条适配无法差分）。现由 Go 管线对相邻样本的 `job_total.syscr`/`syscw`
> 累计计数器差分得出（对齐 `NewIoTransform.iopsFromCounters`），无更早前驱的样本
> 保持 `null`。实现见 `backend/internal/detail/pipeline.go` 的 `pushIops`/`iopsColumn`。

## 1. 版本与兼容

| 项 | 冻结值 | 引用 |
|---|---|---|
| `PROTOCOL_VERSION` | `2` | services/detail_protocol.py:34 |
| additive-only 规则 | 新字段只允许加在 meta 与 section payload 内；不得删除/改名/改语义既有 meta/section/done 字段 | services/detail_protocol.py:6-9 |
| aggregation 枚举 | 固定 `min\|max\|raw`（`AGGREGATION_VALUES`），不得扩充 | services/detail_protocol.py:43 |
| 帧类型全集 | 固定 `meta\|section\|error\|done`，不得新增事件类型 | services/detail_protocol.py:11-12 |
| v1 向后兼容 | v1 required 键集原样保留，未知额外键一律容忍（可执行形式见 tests/test_detail_protocol_v2.py:49-90） | services/detail_protocol.py:13-14 |
| v2 退役字段 | `iops_without_predecessor`、`predecessor_policy` 不再发出（文档化兼容删除） | services/detail_protocol.py:27-30 |
| v2 新增 meta 字段名 | `representation`/`bucket_width_ms`/`target_points`/`tail_incomplete`/`chart_id`（常量单一来源） | services/detail_protocol.py:36-40 |

## 2. 请求契约

### 2.1 HTTP 出口

| 项 | 冻结值 | 引用 |
|---|---|---|
| 方法/路径 | `POST /joblens/job_monitor_data/stream` | api/streaming.py:196 |
| 请求体 | JSON（FastAPI/pydantic 解析，校验失败 → 422 默认形状） | api/streaming.py:198 |
| 响应 Content-Type | `application/x-ndjson` | services/stream_response.py:16 |
| 响应头 | `Cache-Control: no-store`；`X-Accel-Buffering: no`；状态码 200（首帧到达才发送 http.response.start） | services/stream_response.py:16-18, 27 |
| 鉴权 | 无有效会话 → 401 `"No valid session"` | api/streaming.py:203-204 |

### 2.2 DetailRequest（顶层请求体，`extra=forbid`）

| 字段 | 类型/约束 | 缺省 | 引用 |
|---|---|---|---|
| `jobId` | str，必填 | — | api/streaming.py:50 |
| `cluster_name` | str，必填 | — | api/streaming.py:51 |
| `start_time` | str（ISO），必填 | — | api/streaming.py:52 |
| `end_time` | str \| null | null → 取服务端 `now(UTC).isoformat()` | api/streaming.py:53, 205 |
| `since` | str \| null | null | api/streaming.py:54 |
| `sections` | list[str] \| null | null | api/streaming.py:55 |
| `outputs` | list[str] \| null | null | api/streaming.py:56 |
| `user_groups` | list[str] \| null | null | api/streaming.py:57 |
| `target_username` | str \| null | null | api/streaming.py:58 |
| `max_points` | int \| null，2≤x≤10000 | null | api/streaming.py:59 |
| `charts` | list[ChartRequest] \| null | null；存在时顶层 `sections`/`outputs` 被忽略 | api/streaming.py:60-62 |

### 2.3 ChartRequest（图级模型，`extra=forbid`、frozen）

| 字段 | 类型/约束 | 缺省 | 引用 |
|---|---|---|---|
| `chart_id` | str，min_length=1；请求内重复 → 422 `duplicate chart_id` | — | services/detail_models.py:54；api/streaming.py:243-245 |
| `outputs` | dict[str,str]，非空；键 ⊆ FIELDS 且 section 与 registry 反查一致 | — | services/detail_models.py:55, 65-72 |
| `metrics` | list[str] \| null，信息性字段，必须接受并原样保留 | null | services/detail_models.py:56；detail_models.py:39 |
| `from`（alias of `from_`）/ `to` | str，ISO 可解析且 from < to | — | services/detail_models.py:57-58, 73-78 |
| `bucket_width_ms` | int \| null，>0 | null | services/detail_models.py:59 |
| `target_points` | int \| null，2≤x≤10000 | null | services/detail_models.py:60 |
| `mode` | `auto\|raw\|bucket` | `auto` | services/detail_models.py:61 |

mode 组合矩阵（校验错误即 pydantic ValueError → HTTP 422）：`bucket` 必须带正 `bucket_width_ms`；`auto` 必须同时带正 `bucket_width_ms` 与 `target_points`；`raw` 不要求桶宽（附带时接受不改变行为）。见 services/detail_models.py:40-42, 79-84。

### 2.4 HTTP 层错误（流开始前，非 NDJSON）

| 状态码 | 消息/条件 | 引用 |
|---|---|---|
| 401 | `No valid session` | api/streaming.py:204 |
| 403 | `no authorized cluster tags`（HTC 集群 tag 解析为空） | api/streaming.py:70-71 |
| 403 | `job is not visible` | api/streaming.py:228-231 |
| 422 | `invalid time window`（不可解析 / start≥end / since 越界） | api/streaming.py:206-215 |
| 422 | `empty charts` / `duplicate chart_id` / `chart window outside request window`（图窗须落在 [start_time, end_time] 内） | api/streaming.py:240-255 |
| 422 | `empty selection` / `unknown sections` / `unknown or excluded outputs`（legacy 路径） | api/streaming.py:270-283 |
| 422 | pydantic 校验失败（含 ChartRequest ValueError：`empty_outputs`、`unknown_output:{key}`、`unknown_section:{key}->{section}`、`invalid_time_window`、`bucket_mode_requires_positive_width`、`auto_mode_requires_width_and_points`） | services/detail_models.py:65-84 |

## 3. 帧类型全集与 NDJSON 编码

| 帧类型 | data 必备键 | 生产点（wire） | 引用 |
|---|---|---|---|
| `meta` | 见 §4（全局恰好一条） | services/detail_aggregation.py:33 | services/detail_metadata.py:8-37 |
| `section` | 见 §5 | stream_detail.py:704, 864, 880 | services/stream_detail.py:649-706, 809-881 |
| `error` | `kind`, `message`（message 恒为 `"stream incomplete"`） | services/stream_response.py:39 | services/stream_response.py:31-40 |
| `done` | 见 §6（全局恰好一条，末尾） | services/detail_aggregation.py:67 | services/detail_aggregation.py:44-67 |

NDJSON 编码规则（`line()`）：`json.dumps({"type":…,"data":…}, ensure_ascii=False, separators=(",",":")) + "\n"` 再 `.encode()`（UTF-8）；单行、紧凑分隔符、非 ASCII 不转义。见 services/detail_frames.py:16-17。信封固定两级 `{type, data}`（tests/test_detail_protocol_v2.py:56）。
例外：流中断 error 帧用 `json.dumps` 默认参数（ASCII 转义、含空格分隔符）。见 services/stream_response.py:39。
上游 TAP 内部帧（meta/done）在聚合层被过滤重写，不上 wire（services/detail_aggregation.py:44-54）。

## 4. meta 帧（detail_metadata）

| 字段 | 值语义 | 引用 |
|---|---|---|
| `protocol_version` | 恒 `2` | services/detail_metadata.py:18 |
| `from` | `since or` 查询 from | services/detail_metadata.py:18 |
| `to` | 查询 to | services/detail_metadata.py:18 |
| `query_clusters` | cluster 逗号拆分列表 | services/detail_metadata.py:10, 19 |
| `identity_schema` | `["collector","cluster","host"]` | services/detail_metadata.py:20 |
| `cluster_identity` | `"authorized_query_cluster_including_tag"` | services/detail_metadata.py:21 |
| `snapshot_atomic` / `snapshot_scope` | `false` / `"per_branch_query_only"` | services/detail_metadata.py:22 |
| `sources` | 每 output `{source, zero_policy}`：job_cpu/job_mem 且带 max_points 时 `bounded_raw`（scalar_source=raw）或 `timeseries`，否则 `raw`；zero_policy 随 source | services/detail_metadata.py:12-16 |
| `scalar_source` | 配置 `JOBLENS_STREAM_SCALAR_SOURCE`（默认 `raw`） | services/detail_metadata.py:23；tap/stream_config.py:38 |
| `zero_policy` / `histogram_mode` | `"per_output_sources"` / `"cumulative"` | services/detail_metadata.py:24 |
| `bucket_width_ms` | 全部图携带同一桶宽才发公共值，否则 `null` | services/detail_metadata.py:35, 40-49 |
| `target_points` | 顶层 `max_points`（v1 全局点数） | services/detail_metadata.py:36 |
| 不出现 | `representation`/`tail_incomplete`（流式判定后才知道）、`chart_id`（图级字段） | services/detail_metadata.py:32-34 |

## 5. section 帧

通用 header 键：`output`（匹配 `^job_[a-zA-Z0-9_]+$`）、`section`、`mode`（`replace`=消费者整体替换该序列 / `merge`=增量合并，见 §8 merge_patch 语义）、`entity{collector,cluster,host}`、`aggregation`（∈ min/max/raw）、`payload{timestamp, value}`。v1 验证器形状见 tests/test_detail_protocol_v2.py:64-79；前端 zod 见 joblens_front/frontend/src/domain/detailStream.ts:31-34。

| 路径 | mode | aggregation | v2 附加键 | 引用 |
|---|---|---|---|---|
| bucket 表示（每 output 按 output 分帧，批间切分） | 首批 `replace`、后续批 `merge` | `raw` | `chart_id`、`representation:"bucket"`、`bucket_width_ms`；尾批且尾桶 incomplete 时 `tail_incomplete:true` | services/stream_detail.py:675-704 |
| raw gauge 包络（每实体每方向一帧） | 首帧 `replace`、后续 `merge` | `min` 与 `max` 各一帧 | `chart_id`、`representation:"raw"` | services/stream_detail.py:843-864 |
| raw 稀疏树补丁（processes/fileIO 等嵌套明细） | 恒 `merge` | `raw` | `chart_id`、`representation:"raw"` | services/stream_detail.py:865-880 |

bucket 载荷叶子形状：scalar/counter → `{min,max}`（无样本桶为 `null`，不得当 0）；histogram → 作业级行（已 diff-then-sum 合并，前端二次差分会趋零，必须原样消费）；detail → 单快照（last-wins 单 identity）。见 services/stream_detail.py:891-909。
IOPS 叶子：`read_iops`/`write_iops` 由管线对相邻样本的 `job_total.syscr`/`syscw` 计数器差分得出（时间倒置/计数器回绕记 0）；无更早前驱的样本为 `null`（键保留、不冒充 0）。实现见 `backend/internal/detail/pipeline.go` 的 `pushIops`。

> **raw 直方图前导语义修复（2026-09-20）**：raw 表示下 `read_hist`/`write_hist`/`latency_hist` 在首个观测桶之前的网格槽位必须输出 `null`（此前误用 0，Python 遗留同缺陷）。0 会被前端 `diffCumulativeHist` 当作累积基准，把整份累积分布误算成单桶增量，热力图增量拉取时出现满量程竖条。首个观测之后仍前向填充（无样本期间累积值不变）。实现见 `backend/internal/detail/sparse.go` 的 `rows`。

## 6. done 帧与终止语义

wire done 由聚合层重写（单 cluster 分支层 done 见 services/stream_detail.py:1028-1044，多 cluster 汇总见 services/detail_aggregation.py:44-67）：

| 字段 | 语义 | 引用 |
|---|---|---|
| `complete` | 所有分支 complete 且非 truncated 的与 | services/detail_aggregation.py:49 |
| `truncated` | `not complete` | services/detail_aggregation.py:55 |
| `stop_reason` | complete → `"exhausted"`；否则 `"upstream_partial"` | services/detail_aggregation.py:55 |
| `returned` | 各分支上游计数求和 | services/detail_aggregation.py:46-48 |
| `covered_until` | **仅 complete 时存在**：各分支 covered_until 与查询 `to` 取 epoch 最早值（尾桶起点优先；Z/+00:00 混排按 epoch 而非字典序） | services/detail_aggregation.py:57-66 |
| `resolution` | `{method:"time_bucket_minmax", max_points(已废弃,契约红线保留), outputs(sorted 去重), representation/bucket_width_ms/target_points(各图一致才填公共值否则 null)}` | services/stream_detail.py:1030-1041 |
| `snapshot_atomic:false` / `snapshot_scope` | 聚合层覆盖 | services/detail_aggregation.py:55 |
| `cursor` | 内部 done 已 pop，wire 不携带（raw 流才密封 cursor） | services/stream_detail.py:1029；api/streaming.py:94-105 |
| 其余键（如 `failed_clusters`） | 从上游 done 透传 | services/stream_detail.py:1028；services/detail_collectors.py:158-159 |

`covered_until` 数据视界语义：存在尾桶（bucket 终点超过查询 to）时为尾桶起点，无尾桶时为查询 `to`；前端回查窗口必须覆盖 `[covered_until, to]`，据此推进覆盖水位而非仅凭 done.complete。见 services/detail_protocol.py:16-18；services/stream_detail.py:631-647。

## 7. 预算与错误帧码

| 预算 | 冻结值/上限 | 超限错误码 | 引用 |
|---|---|---|---|
| 单帧 `FRAME_BYTES` | 256 KiB | `detail_frame_budget` | services/detail_frames.py:11, 55-56 |
| 出站 `OUTBOUND_BYTES` | 128 MiB，预留 `TERMINAL_BYTES`=256 KiB 终止帧余量 | `detail_outbound_budget` | services/detail_frames.py:12-13, 57-58 |
| 状态 `StateBudget` | ChartPipeline 取 StreamSettings：paths=200_000、cells=1_000_000、state_bytes=64 MiB（`JOBLENS_STREAM_STATE_*` 可调；DetailLimits 裸默认 32 MiB 不适用于管线） | `detail_state_budget` | services/detail_frames.py:20-46；tap/stream_config.py:35-37；services/stream_detail.py:257-261 |
| 实体数 `entities` | 256 | `entity_budget` | tap/stream_config.py:19；services/stream_detail.py:315-316 |
| auto 前缀缓冲 `chart_buffer_bytes` | 8 MiB（字节锁，见 §9） | —（锁定 raw 而非报错） | tap/stream_config.py:24；services/stream_detail.py:405-407 |
| 记录页 `detail_records` / 总超时 | 10 000 / 120 s | — | tap/stream_config.py:13, 17；api/streaming.py:318 |

流内错误码全集（`StreamProtocolError.kind`；HTTP 已开始 → error 帧 + 502 语义中断，未开始 → `{"error": kind}` + 502，AdmissionError → 429 + `Retry-After: 2`，见 services/stream_response.py:31-40）：

| kind | 触发点 | 引用 |
|---|---|---|
| `detail_state_budget` / `detail_frame_budget` / `detail_outbound_budget` / `detail_indivisible_value` | 状态/单帧/出站超限；payload 不可再切 | services/detail_frames.py:43, 56, 58, 91, 112 |
| `unsupported_or_empty_selection` / `minmax_requires_two_points` / `invalid_aggregation` | 聚合层入口校验 | services/detail_aggregation.py:24-27, 68-69 |
| `unknown_collector` / `chart_already_finished` / `raw_order` / `entity_budget` / `aggregated_requires_raw` | 管线入口：未知 collector；finish 后再 push；时间升序破坏（上游须全局降序）；实体超限；聚合点进非 raw 图 | services/stream_detail.py:302-316, 345-363 |
| `bucket_mode_requires_width` / `invalid_histogram_row` / `invalid_histogram_predecessor` / `invalid_bucket_sample` / `invalid_raw_record` | 分桶缺轴；直方图行/前驱非法；桶样本非法；记录批校验失败 | services/stream_detail.py:465, 475, 597, 604, 612, 991-994 |
| `aggregated_incomplete` / `aggregated_plan_incomplete` | timeseries 分支上游不完整/计划缺失 | services/detail_timeseries.py:113-114, 132-133 |
| 上游 error kind 原样透传 | 分支 Error 是终态，触发兄弟分支取消 | services/detail_timeseries.py:108-109；services/detail_collectors.py:160 |

> **空投影记录（2026-10-21）**：ES `_source` 只投影请求字段时，若文档没有任何命中路径（例如 GPU 空闲文档只有 `data.process_data=[]`、没有 `data.summary.*`），响应不会带 `data` 包裹。该记录对图形无贡献，Go 端在记录扇出阶段跳过，不计为 `invalid_raw_record`；缺 `collector`/`time` 等真正非法的记录仍按上表报错。

**单层拉取预算与准入（Phase 2 Task 6/9 增补，2026-09-18）**

原 viz lease 记账（每逻辑请求共享）与 TAP 流预算（每 HTTP 流独立、超限 `truncated=true`）合并为**一层**：同一逻辑流（详情流的全部 collector 分支）共享同一套记录/字节配额，超限即终止（error 帧语义），不再有部分数据形态。

| 预算 | 冻结值/上限 | 超限错误码 | 引用 |
|---|---|---|---|
| 拉取记录 `JOBLENS_STREAM_MAX_RECORDS` | 100 000（跨分支共享） | `logical_request_budget` | backend/internal/service/budget.go；tap/stream_client.py:119-120 |
| 拉取字节 `JOBLENS_STREAM_MAX_BYTES` | 128 MiB（跨分支共享） | `logical_request_budget` | 同上；tap/stream_config.py:16 |
| 分支并发 `JOBLENS_STREAM_BRANCH_CONCURRENCY` | 3（1..8，不超限即不报错） | — | backend/internal/service/stream_shared_pit.go |
| 并发流准入 `JOBLENS_STREAM_{TOTAL,AGENT,SUBJECT,CLUSTER}` | 12 / 8 / 2 / 10 | `AdmissionError`（未开始 → HTTP 429 + `Retry-After: 2`） | backend/internal/detail/admission.go；tap/stream_budget.py:21-53 |

- 字节记账口径：Go 进程内路径按 ES 响应体字节（`SearchResult.RawBytes`）；Python 按编码后 NDJSON 消息字节（`len(encode(message))`）。两者为不同可观测量，阈值语义一致（difftest 白名单需覆盖该差异）。
- 记录记账：逐页累计、页级检查；超限页不交付（与 Python 在消息处 raise 后丢弃该批一致）。
- 准入维度：agent 车道在 subject/cluster 维度各保留 1 个交互余量（`bulk` 语义）；cluster 按原始逗号切分计数（不做空白归一化，与 legacy 一致）。

## 8. 记录切分与补丁打包

| 机制 | 规则 | 引用 |
|---|---|---|
| `section_frames` | 整帧 ≤256 KiB 直接发；超限对 `payload` 递归 `_pieces` 切分，切出的后续帧 `mode:"merge"`（首帧保留原 mode） | services/detail_frames.py:94-114 |
| `_pieces` 切分序 | ①多字段对半分（共享 timestamp 轴）；②`value`/`summary` 子对象时间行与轴同长才同步递归切；③等长数组沿轴对半（`paths` 除外）；④`paths` 按元素对半；⑤不可分 → `detail_indivisible_value` | services/detail_frames.py:63-91 |
| `packed_sections` | 小补丁合并成有界帧：合并预算 `FRAME_BYTES-1024`；同键不同值/不同轴（`compatible` 失败）先交付旧帧；时间轴取并集排序 | services/detail_packing.py:22-52 |
| `merge_patch`（merge 语义） | 深度合并、冲突标量覆盖；null 直接赋值（无 RFC 7396 删除语义）；稀疏补丁按脏索引分组，缺字段不得被伪造 null 覆盖 | services/detail_packing.py:13-19；services/detail_sparse.py:240-243 |

## 9. 表示形态（raw vs bucket）

| 项 | 冻结语义 | 引用 |
|---|---|---|
| raw | 窗口相对桶：`bucket_timestamps(start,end,count)`，`count = max(1,(target_points or max_points or 100)//2)`；gauge 发新完成桶切片（首帧 replace 后续 merge）、稀疏树发脏补丁、done 发剩余切片与 final 补丁；无全量重发 | services/stream_detail.py:253-256, 809-881 |
| bucket | epoch 对齐桶：`bucket_id = ts_ms // bucket_width_ms`、`bucket_start = bucket_id * width`（与查询窗口无关）；上游 Done 后按 bucket_id 升序重放，每桶恰好一次输出 | services/detail_buckets.py:96-113；services/stream_detail.py:17-18, 594-617 |
| auto 判定 | 去重时间轴位置数 > `target_points` → bucket；前缀字节 ≥ `chart_buffer_bytes`(8 MiB) → 整图锁 raw（此后不再切分桶，超点数不报错）；上游 done 先于阈值 → raw；聚合分支点（已是桶粒度）直接锁 raw | services/stream_detail.py:327-332, 360-364, 376-377, 391-420 |
| `tail_incomplete` | 尾桶 `bucket_end > to`（epoch ms 比较）→ 最后一个桶摘要标记 `tail_incomplete`，对应 section 尾批带 `tail_incomplete:true`；covered_until=尾桶起点 ISO | services/stream_detail.py:638-645, 700-703 |
| since 语义 | since 之前样本不进入表示，仅作窗口前驱（直方图每流取最新；IOPS 取更早相邻样本完成 syscr/syscw 差分） | services/stream_detail.py:240-243, 424-430；backend/internal/detail/pipeline.go `pushIops` |
| 上游顺序 | TAP 按时间全局降序送达（升序破坏报 `raw_order`） | services/stream_detail.py:19, 308-310 |

## 10. 非确定字段与对拍（difftest）白名单

对拍两实现时以下字段不要求逐字节一致（环境/时序相关）：

| 字段 | 原因 | 引用 |
|---|---|---|
| `meta.scalar_source`、`meta.sources` | 依赖 `JOBLENS_STREAM_SCALAR_SOURCE` 部署配置 | tap/stream_config.py:38；services/detail_metadata.py:12-16 |
| `meta.from`/`to` 及各时间戳字符串 | 缺省 end_time → 服务端 now()；ISO 格式化（+00:00 后缀、微秒位）差异 | api/streaming.py:205；services/stream_detail.py:643-645 |
| `done.returned` | 上游分页/分支计数 | services/detail_aggregation.py:46-48 |
| `done.covered_until` 字符串形式 | 值语义确定（§6），字符串格式化允许差异 | services/stream_detail.py:643-645 |
| 流中断 error 帧 `message` | 恒 `"stream incomplete"`，但编码参数与普通帧不同（§3） | services/stream_response.py:39 |
| `id` / `cursor` / `duration_ms` | 详情流 v2 wire 上**不存在**（cursor 已从 done 移除；duration_ms 仅出现在访问日志）——任务提示中的这些字段名在权威代码中未找到（未验证） | services/stream_detail.py:1029；app/main.py:210-246 |

## 11. 验证方式

| 资料 | 用途 | 路径（相对 `legacy/`） |
|---|---|---|
| 契约红线测试（版本钉死/枚举冻结/v1 容忍解析/additive 注入） | 对拍行为基线 | backend/tests/test_detail_protocol_v2.py |
| 管线测试（auto 判定/字节锁/尾桶 covered_until/帧数上界/golden 对拍） | 表示形态与终止语义 | backend/tests/test_stream_pipeline_v2.py（:548 尾桶、:572 无尾桶、:505 字节锁、:251 golden） |
| ChartRequest 校验矩阵 | 请求契约 | backend/tests/test_chart_request_model.py |
| HTTP 出口集成契约 | 请求/响应头/错误形状 | backend/tests/test_stream_integration_contract.py |
| v1 基线 fixtures（additive 注入源） | v1 兼容回归 | backend/tests/fixtures/detail_v1/*.ndjson |

历史运行记录：退役前曾在 Python 快照执行该测试并得到 8 passed（2026-09-18）；源码恢复见 `docs/status/legacy-retirement.md`。

## 12. 上游快照粒度决策（Phase 2 Task 6 增补，2026-09-18）

本节记录 Go 合并后上游共享 PIT 的粒度决策（additive，不改动 §1–§11 既有契约条目）。

**决策：方案 A —— 按 `cluster_name` 共享单 PIT，PIT/查询 routing 传空。**

| 项 | 结论 | 证据 |
|---|---|---|
| PIT 粒度 | 同 `cluster_name` 下全部采集器分支与全部 tag 共享一个 PIT 快照；分支区分经 `_index` terms 过滤，不依赖 tag routing | `backend/internal/service/stream_shared_pit.go`；POC 前置验证 `docs/performance/poc-pit-index-filter.md` |
| routing | 空（`OpenPIT(..., routing="", ...)`）；原 TAP 的 per-tag routing 语义不再用于详情流 | 同上 |
| `snapshot_scope` 表述 | 同 PIT 范围内（同 cluster_name、含其全部 tag）的分支看到同一时间点视图；跨 PIT（跨 cluster_name）不承诺 | 与 §6 `snapshot_atomic=false` 兼容，本节细化范围 |
| 多 tag 正确性 | ≥2 个有数据的 tag：单 PIT（opens=1/closes=1）、两 tag 数据完整、时间倒序 | `TestSharedPITMultiTagSingleSnapshot`（fake ES 层） |
| 并发预取/取消 | 每分支并发预取（channel-1 重叠）；ctx 取消/提前退出 → 全部分支释放、PIT 恰好关闭一次 | `TestSharedPITPrefetchOverlap`、`TestSharedPITCancelReleasesAllBranches`、`TestMessagesEarlyExitReleasesPager` |
| 回退路径（方案 B） | 按 tag 各建 PIT、沿用 tag routing；**尚未实现**，仅当 Task 12 生产对拍证明方案 A 异常时启用（约定开关 `JOBLENS_DETAIL_SHARED_PIT_TAGS`） | go-merge §7 Task 6 |
| 待补验证 | 真实 ES 的 routing 空/单值性能对比（分片裁剪影响）与 ≥2 tag 生产作业对拍 → Phase 2 Task 12 | — |

**对外行为不变**：本节仅约束上游数据获取方式；NDJSON 帧、`done` 汇总（returned 求和/complete 取与/failed_clusters 并集）、错误码与白名单均不变。
