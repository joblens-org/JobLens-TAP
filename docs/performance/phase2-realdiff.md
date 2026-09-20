# Phase 2 真实数据跨实现对拍（realdiff）

- 日期：2026-09-18
- 目的：在**真实生产数据**上验证 Go detail 管线与 Python 基线（`legacy/backend`）帧级等价，
  并采集管线性能数字（Phase 2 Task 12.2/12.3）。

## 方法：TAP 即 ES 网关

本机可直连生产 TAP（`http://192.168.83.20/tap`，`/ready` 显示 IHEPCondor / INKCondor /
cm01 全 healthy）。TAP 已封装 ES 访问，因此**无需 ES 直连凭据**即可取到真实记录：

1. `curl` 拉取 TAP `/data/raw/stream`（`flatten=false`，与 Python detail 流一致的查询口径）
   → 捕获帧文件（保留 TAP 的真实分批与 done 完整性）；
2. `cmd/detail-replay`（Go）与 `legacy/backend/tools/replay_detail_stream.py`（Python）
   消费**同一份**捕获帧与**同一份** spec，分别产出帧序列；
3. 逐帧比对（严格模式）或按有效时间轴比对（语义模式，详见下）。

## 用例与结果（全部 PASS）

覆盖采集器：cpumem / net / new_io_usage / fs_metadata（**4/5**）；GPU 该作业无数据（0 条），
GPU 路径等价由金标准 `gpu_raw_single` / `gpu_bucket_explicit` 覆盖。

| 用例 | 集群/作业 | 窗口 | 记录数 | 帧数（Go/Py） | Go 管线耗时 | 结果 |
|---|---|---|---|---|---|---|
| cpu+mem / io（auto→bucket） | IHEPCondor / 73992885.0 | 1h | 720+720 | 10 / 10 | **144 ms** | 严格逐帧一致 |
| io raw（宽文档 28 字段） | IHEPCondor / 73992885.0 | 1h | 720 | 1495 / 1495 | **248 ms** | 严格逐帧一致 |
| cpu+mem（auto→bucket） | IHEPCondor / 73992885.0 | 6h | 4320 | 4 / 4 | **31 ms** | 严格逐帧一致 |
| fsmeta（宽文档） | INKCondor / 14373.0 | 1h | 720（6.5 MB） | 5 / 4 | **158 ms** | 语义一致（批次边界不同） |
| fsmeta（宽文档，6h 最坏场景） | INKCondor / 14373.0 | 6h | 4320（48 MB） | 6 / 5 | **780 ms** | 语义一致（批次边界不同） |
| net（connections 包络） | IHEPCondor / 73992885.0 | 1h | 720 | 3 / 3 | **6 ms** | 严格逐帧一致 |

- 耗时口径：**仅管线**（记录已预捕获，不含 TAP 取数）；**3 轮测量取中位**（样例：fsmeta 6h 三轮 1145/780/945 ms，方差来自机器负载）。
- 计划目标对照：6h 宽图 **≤8 s** → 实测 **0.78 s**（3 轮中位，管线侧，优于目标；完整端到端含 TAP 取数待 Phase 3）。
- 红线校验：所有帧 ≤ FRAME_BYTES（256 KiB，最大实测 245 KB）；meta/done 结构一致；实体集合一致。

## 真实数据对拍暴露并修复的缺陷（金标准未覆盖）

1. **时间戳时区无冒号**（`2026-09-17T10:59:59+0800`）：`detail.Instant` 原仅认 RFC3339 的
   `+08:00`，真实 TAP/ES 数据直接解析失败。已补 `-0700` 系列布局并加回归测试
   （提交 `78a87e1`）。金标准 fixture 全为 `+00:00`/`Z`，故未暴露。
2. **数值键退化为科学计数法**：ES 整数在 Go 解码为 float64，`fmt.Sprint(1655140.0)` 得
   `1.65514e+06`，而 Python `str(int)` 得 `1655140`——fileIO/processes 的 pid 键与基线不一致。
   已新增 `pythonStr`（整数值一律十进制整数形式）并修正 `new_io.go`/`fsmeta.go`（提交 `f34197f`）。
   金标准用小 pid，掩盖了该差异。

## 已知差异：批次边界（契约允许）

fsmeta 的 1h/6h 用例中，**每帧桶数与基线不同**（Go 29/24/19 vs Py 28/23/21），但两侧
**总桶数一致（72）且逐时间轴数据完全一致**。根因是 `_grow_batch` 的行字节预算基于
`json.dumps` 长度：Go 的数字序列化更短（`10` vs `10.0`），批次边界因此漂移。

契约明确「帧批次是内部概念、不承诺逐帧一致」，故以**语义模式**（按
`(output,entity,aggregation)` 归并有效时间轴后比对）作为验收口径，并保留帧大小红线与
结构校验；严格模式的边界差异如实记录于此（曾尝试用 Python 等长的尺寸估算对齐边界，
实测反而使原通过的 fsmeta-1h 用例退化，已回滚，不改动管线语义）。

## 复现

```bash
# 1) 捕获真实记录（凭据经环境变量注入；cluster 为 TAP 单集群名）
curl -sS -G "http://<TAP>/data/raw/stream" \
  --data-urlencode "cluster=$TEST_CLUSTER_ID" --data-urlencode "job=$TEST_JOB_ID" \
  --data-urlencode "collector=new_io_usage" \
  --data-urlencode "from=$FROM" --data-urlencode "to=$TO" \
  --data-urlencode "fields=data.job_total.rchar,..." \
  --data-urlencode "flatten=false" > /tmp/realdiff/newio.ndjson

# 2) 两侧回放（同一 spec / 同一捕获帧）
cd backend && go run ./cmd/detail-replay -spec /tmp/realdiff/spec.json -out /tmp/realdiff/go.ndjson
cd /tmp/joblens-python-reference/legacy && python3 -m backend.tools.replay_detail_stream replay \
  --spec /tmp/realdiff/spec.json --out /tmp/realdiff/py.ndjson

# 3) 比对
cd /tmp/joblens-python-reference/legacy && python3 -m backend.tools.replay_detail_stream compare-semantic \
  --go /tmp/realdiff/go.ndjson --py /tmp/realdiff/py.ndjson
# 严格逐帧（批次边界也一致时）
cd /tmp/joblens-python-reference/legacy && python3 -m backend.tools.replay_detail_stream compare \
  --go /tmp/realdiff/go.ndjson --py /tmp/realdiff/py.ndjson
```

## 未覆盖（依赖 Phase 3 / 环境）

- **HTTP 级 difftest 真双跑**：需 Go 侧详情流端点（`vizapi`，Phase 3 T6）与两侧服务同时在线；
  本文件验证的是**管线级**（协议帧）等价——已覆盖 detail 管线全部逻辑。
- 前端 Playwright 对 Go 后端（需 Phase 3 `cmd/joblens`）。
- 并发 4 / 429 行为、端到端（含 TAP 取数）耗时与 RSS。
