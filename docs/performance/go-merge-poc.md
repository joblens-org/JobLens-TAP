# Go 合并 POC：StreamRawInProc + 共享 PIT（P2-0）

- 日期：2026-09-18
- 环境：生产 ES `omat4htc`（ES 9.1.3）、TAP `http://192.168.83.20/tap`
- 用例（`backend/tools/poc/cases.json`）：
  - 集群 `cm01.ihep.ac.cn, schedd04.ihep.ac.cn:scheduler@schedd10.ihep.ac.cn`
  - **口径说明**：POC 侧 `buildRawPlan`/`ParseClusterFilter` 将上述参数解析为单 name + 单 tag（`clusterTag=scheduler@schedd10.ihep.ac.cn`），**实际只查询单 tag**；TAP HTTP 基线走多 cluster k-way merge，对拍通过表明该作业数据仅落在一个 tag。多 tag 共享/并行 PIT 未在 POC 覆盖（见 §4）。
  - 作业 `73992885.0`，窗口 `2026-09-17T10:00:00+08:00 ~ 11:00:00+08:00`（绝对时间）
  - 数据量：cpumem 720 条 / new_io_usage 720 条（2 个 collector × 单 tag）
  - 字段口径：与 Python `detail_fields.py` 一致（job_io 28 字段），`flatten=true`
- 前置验证：PIT 跨索引 + `_index` 过滤 → **OK，采用方案 A**（见 `poc-pit-index-filter.md`）

## 1. 结果（成功判定 1–4）

| 判定项 | 结果 | 判定 |
|---|---|---|
| 记录一致性（POC vs TAP 基线，归一化 deep-equal） | 4/4 组通过，diff=0（各 720 条） | ✅ |
| PIT 建立次数（两图 2 分支） | 基线 2（每分支一 PIT）→ POC **1**（共享） | ✅ |
| 端到端耗时（3 轮中位） | 见下表 | ✅（宽字段场景显著） |
| ES search 调用数 | 两侧一致口径（cpumem 1 页、new_io 3 页） | ✅ |

### 耗时与数据量

| 场景 | 基线（TAP HTTP，Python 现状形态） | POC（进程内 + 共享 PIT） | 变化 |
|---|---|---|---|
| cpu 单图 1h（1 字段，170 KB） | 103 ms | 108 ms | 持平（窄数据） |
| io 单图 1h（28 字段，**13.27 MB NDJSON**） | **1847 ms** | **491 ms** | **−73%** |
| 两图合并 1h（共享 PIT） | ~1947 ms（串行）/ 1847 ms（并发） | **546 ms**（3 轮中位） | **−72%** |
| PIT 建立 | 2 | 1 | −50% |
| TAP marshal / NDJSON 解析 | 存在（13.27 MB 双向编解码） | 不经过（报告中 `marshal_bytes/protocol_parse` 为构造性 0，非量化实测） | 消除 |

POC 明细（3 轮：cpu 108/109/100ms、io 491/500/481ms、two-charts 539/551/546ms；`/tmp/poc/report.json`）：cpu 108ms/1 页、io 491ms/3 页、two-charts 546ms/4 页/`pit_opens=1`。

## 2. 补充测试：fs_metadata 宽文档（2026-09-18 追加）

- 作业 `14373.0`（INK 集群，跨天长作业）；窗口 `2026-09-12 08:00~14:00 (+08:00)`；单条 `_source` ~109 KB（job_fsmeta 投影后 ~9.5 KB，NDJSON ~26 KB/条）
- 结果：

| 场景 | 基线（TAP HTTP） | POC（进程内+共享 PIT） | 变化 |
|---|---|---|---|
| 1h `page_size=auto`(=4，181 页) | 1970 ms / 18.7 MB | 1943 ms | 持平 |
| 1h `page_size=64`（12 页） | 2167 ms | **937 ms** | **−57%** |
| 6h `auto`（1081 页） | 6953 ms / **2016 条（截断）** | 12403 ms / **4320 条（完整）** | 完整但慢 |
| 6h `page_size=64`（68 页） | 7109 ms / 1984 条（截断） | **6508 ms / 4320 条（完整）** | 更快且 2.18× 数据 |

- 三个关键发现：
  1. **页数少时宽文档收益显著（−57%）**；页数多时 POC 的**顺序轮询**（每页一次 ES 往返）吃掉编解码收益 → **Phase 2 必须实现并发分页/预取**（TAP 有 prefetch，POC 没有）。
  2. **6h 长窗口基线触发 TAP 64 MiB 字节预算截断**（`stop_reason=byte_limit`，`truncated=true`，前端拿不到完整数据）；POC 进程内无 HTTP 流字节预算，完整返回 4320 条——合并带来**长窗口完整数据能力**（或按需分批处理）。
  3. 对拍全部通过：1h 720/720 diff=0；6h 截断前缀（2016/1984）与 POC 前缀 diff=0；p64 口径同样 diff=0。

## 3. 结论

- **决策：继续 Phase 2**，`StreamRawInProc` + 共享 PIT 机制成立，收益在生产宽字段场景下为 **−72% ~ −73%**。
- **证据边界**：本 POC 覆盖「单 tag、2 collector、宽字段」形态；多 tag 并行/共享 PIT、聚合单查询、长窗口内存、6h 性能目标均未验证，分别由 Phase 2 Task 6（多 tag/PIT 粒度）、Task 11（聚合）、Task 12（分档性能）验收。
- 收益来源（按贡献排序）：
  1. **消除 NDJSON 编解码与传输**：13.27 MB 的 TAP 帧编码（含预算 marshal）+ 客户端解析整体消失（进程内 struct 传递）。
  2. **共享 PIT**：同 cluster 多分支一个快照，PIT 往返 2→1，且消除分支间快照时间漂移。
  3. 窄数据（170 KB）无明显差异——收益随字段投影宽度放大，与详情页真实形态一致。
- POC 复现了性能文档的结论方向：TAP 直查成本只占小头，**宽数据形态下的编解码/传输才是大头**；合并后在 Go 内一次性完成，这一整段被省掉。
- fs_metadata 补充测试进一步显示：宽文档在页数可控时 −57%；**长窗口（6h）下 TAP 受 64MiB 流字节预算截断，合并后可完整返回**——收益不仅是更快，还有能力边界扩展。

## 4. 遗留与 Phase 2 必做项

- **分页并发/预取是宽文档场景的关键**：POC 顺序轮询在 fs_metadata（181/1081 页）下收益归零；Phase 2 需实现多页预取（复用 TAP prefetch 思路）与多分支并发。
- POC 未覆盖：多 cluster tag 并行、取消路径、预算/背压、聚合 min/max 单查询合一（P2-3）。
- POC 只验证数据获取层；完整收益需在 Phase 2 与 detail 管线联调后按 `benchmark-method.md` 复测（当前 Python 后端处理段 2.4s 的消除是主项）。
- 结论文档与代码：`backend/internal/service/{stream_inproc,stream_shared_pit,poc_report}.go`、`backend/cmd/poc-stream`、`backend/scripts/poc/*`；原始数据在 `/tmp/poc/`、`/tmp/poc-fsmeta/`、`/tmp/poc-fsmeta-p64/`（不入库）。

## 5. P2-3 决策记录：复杂桶合并下推 ES 的边界（2026-09-18）

对象：热力图（`new_io.job_latency.read/write_hist`，**long[64]**，按 `host` 分流）与 fs_metadata（`job_ops[].latency_hist`，**long[64]**，按 `host+op_id` 分流）；二者在 Python 由 `detail_buckets.py` 做 diff-then-sum 桶合并（跨桶状态机）。

### 5.1 三条硬约束

| # | 约束 | 证据 |
|---|---|---|
| A | 字段是 `long` 数组而非 ES `histogram` 类型；**doc values 不保序**，脚本按位置取维只能走 `_source`（109KB 宽文档逐 doc JSON 解码，ES CPU 代价高） | 生产 `_mapping` 实测 |
| B | diff-then-sum 是**跨桶状态机**；首桶三规则（前驱/多样本/单样本 `null`）、负值钳 0、同 ts 去重无法用 bucket 聚合表达；`serial_diff` 仅近似且 64 维 × 多流分组会让查询规模爆炸；`scripted_metric` 需跨 shard 分布式状态机 | `detail_buckets.py:117-210`、模块 docstring |
| C | 写端改 `histogram` 字段类型只解决逐元素 sum（区间型）；**累积型 diff 仍需读端**，写端每快照独立写入无法预差分 | `detail_buckets.py` 模块 docstring |

### 5.2 结论与允许路径

- **不做全量下推**；合并后 Go 内合并成本已很低（fs_metadata 1h 937ms），ES 是共享资源，下推放大的 CPU 可能超过传输节省（历史：timeseries 旁路被生产否决）。
- **允许「选样」级下推**（逐图 feature flag，默认关）：
  - 标量/计数器：`date_histogram` + `min/max`；
  - 直方图/明细：`top_hits` 每桶/每流取首末样本或最后快照（字段投影），**diff-then-sum / last-wins 保留在 Go**。
- **启用门槛**：profile 证明该图 ES 拉取/传输是瓶颈 + 语义对拍通过 + ES 负载测量可接受。
- **长期**：写端改 `histogram` 字段类型后，sum 模式图表可真正下推（diff 类仍在读端）。
- **第三方接口不受此影响**：`/data/timeseries` 等保持图表级粗聚合，与 detail 桶合并是两条路径（见 go-merge 计划 §3.1）。
