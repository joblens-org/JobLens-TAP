# difftest — JobLens 后端合并双跑对拍工具

> **历史基线归档**：本目录的 `cases.json` 是 v1 契约用例。当前 v2 已有意改变认证、
> 分享与 TAP 接口，不能用这套清单判定现行 Go 发布通过。工具与覆盖测试继续保留；
> Python 源码、回放和生成工具的恢复方法见 `docs/status/legacy-retirement.md`（仓库根）。
> 以下命令与说明保留为历史操作记录。

Phase 0 合并准备工具：把同一批 HTTP 用例分别打到 **baseline**（Python 后端
`legacy/backend`）与 **target**（Go 单体 `cmd/server`），对响应做归一化比对，
用于 Go 重写过程中逐端点验证行为一致性。

Phase 0（Go 侧尚未实现前端面/Agent 面端点）可将 `-target` 指向与 `-baseline`
相同的实例（或直接省略 `-target`，默认自检），先固化用例与报告链路；
Phase 2/3 Go 端点就绪后改为指向 Go 服务即可开始真实对拍。

## 构建

```bash
# 本机 go 1.22，必须带 GOTOOLCHAIN=auto（首次会自动下载 1.25 工具链）
GOTOOLCHAIN=auto go build -o bin/difftest ./cmd/difftest
```

## 运行

```bash
# Phase 0 自检：target 缺省指向 baseline
GOTOOLCHAIN=auto go run ./cmd/difftest \
  -cases tools/difftest/cases.json \
  -baseline http://127.0.0.1:8000 \
  -cluster htcondor01 -job 172.0 \
  -token "$SHARE_TOKEN" \
  -out report.json

# Phase 2/3 真实对拍：Python 8000 vs Go 8080
GOTOOLCHAIN=auto go run ./cmd/difftest \
  -cases tools/difftest/cases.json \
  -baseline http://127.0.0.1:8000 \
  -target  http://127.0.0.1:8080 \
  -cluster htcondor01 -job 172.0 -token "$SHARE_TOKEN" \
  -out report.json
```

### CLI 参数

| 参数 | 说明 |
| --- | --- |
| `-cases <file>` | 用例清单 JSON（必填），见下文字段说明 |
| `-baseline <url>` | Python 基线地址（必填） |
| `-target <url>` | Go 目标地址；**缺省时取 `-baseline`（Phase 0 自检）** |
| `-out <file>` | 报告 JSON 输出路径；缺省只向 stdout 打摘要 |
| `-token <v>` | `{token}` 占位符的值（env 备选 `DIFFTEST_TOKEN`） |
| `-job <v>` | `{job}` 占位符的值（env 备选 `DIFFTEST_JOB`） |
| `-cluster <v>` | `{cluster}` 占位符的值（env 备选 `DIFFTEST_CLUSTER`） |
| `-var k=v` | 额外占位符变量，可重复（如 `-var from=now-2h`） |
| `-timeout 60s` | 单请求超时；流式用例较长时可调大 |

命令行值优先于同名环境变量。**不要把真实 token 写进命令行历史或仓库**，
推荐 `-token "$SHARE_TOKEN"` 从环境注入。

### 退出码

- `0`：全部用例 pass（`skip` 不阻断，单独统计）
- `1`：存在 `fail`（响应不一致）或 `error`（请求失败/解析失败），或参数错误

## 用例清单格式（cases.json）

每条用例字段：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `name` | ✓ | 唯一名称 |
| `face` | ✓ | 归属面：`frontend` / `agent` / `thirdparty` |
| `method` | | `GET`（默认）或 `POST` |
| `path` | ✓ | 以 `/` 开头；可含 `{token}`/`{job}`/`{cluster}` 等占位符 |
| `query` | | 对象，值为字符串；值中可含占位符 |
| `body` | | POST 的 JSON 体；字符串值中可含占位符 |
| `expect` | | `"json"`（默认，整体一个文档）或 `"ndjson"`（逐帧比对） |
| `extra_whitelist` | | 用例级白名单扩展（叠加在默认白名单之上） |
| `sort_arrays` | | 路径级数组排序：点分对象路径（如 `"data.collectors"`），仅对声明路径上的数组按规范化 JSON 排序后比较；**默认关闭、其余数组严格保序** |

**占位符缺失时该用例自动标 `skip` 并继续**，报告中给出缺失的占位符名。
默认清单覆盖三面共 31 条用例（含 21 条流式）：前端面 22（其中 18 条详情流）、
Agent 面 3、第三方 TAP 数据面 6。

### 详情流用例（Task 12.2，18 条）

全部指向 `POST /api/v2/joblens/job_monitor_data/stream`（`expect: ndjson`，逐帧比对），
覆盖矩阵：

| 维度 | 覆盖 |
| --- | --- |
| 图数 | 单图（cpu/mem/net/io/io_latency/fsmeta/gpu）、多图同分支、6 图全采集器、**20 图**（`detail-stream-20-charts-1h`） |
| 窗口 | 1h、2h、3h、**6h**（`detail-stream-fsmeta-6h`，长窗口预算接受度） |
| 表示形态 | `auto`（流式判定）、`raw`（显式）、`bucket`（显式桶宽） |
| 集群形态 | 单集群 `{cluster}`、**多 tag** `{cluster_tags}`（`detail-stream-multi-tag-1h`） |
| 请求形态 | charts 图级契约、legacy 平铺 `outputs`、`sections` + `outputs`、`since` lookback |

**执行条件（当前为声明式交付，尚未真机执行）**：需要 baseline（Python
`legacy/backend`）与 target（Go）两侧同时可达同一真实 ES，且 dev 环境
`JOBLENS_AUTH_MODE=disabled`（与既有 frontend 面用例同前提——差异工具不带会话
cookie）。凭据只经环境变量注入：

```bash
# 详情流对拍（Task 12.2；需真实 ES 与两侧服务）
GOTOOLCHAIN=auto go run ./cmd/difftest \
  -cases tools/difftest/cases.json \
  -baseline http://127.0.0.1:8000 -target http://127.0.0.1:8080 \
  -job "$TEST_JOB_ID" \
  -cluster "$TEST_CLUSTER_ID" \
  -var cluster_tags="$TEST_CLUSTER_TAGS" \
  -out report-detail.json -timeout 300s
```

未提供 `{job}`/`{cluster}`/`{cluster_tags}` 时，详情流用例自动 `skip`（不误报）。
用例形状与覆盖度由 `internal/difftest/cases_coverage_test.go` 在单测中断言
（≥15 条详情流用例、20 图/6h/多 tag 场景齐备、charts 窗口落在请求窗口内、
mode 组合矩阵合法），无需真实环境即可回归。

## 归一化与比对规则

1. **JSON 递归键排序**：比较按键字典序进行，键序差异不视为差异。
2. **白名单剔除**（递归、所有层级）：默认剔除 `id` / `cursor` /
   `duration_ms` / `timestamp`（两次运行间天然漂移的字段）；用例可用
   `extra_whitelist` 追加。
3. **NDJSON 逐帧**：逐行解析（跳过空行），每帧按上述同样规则归一化后
   按序比对；帧数不一致时 `first_diff.path` 指向多出的第一帧
   （如 `frames[2]`），缺失侧摘要为 `<no frame>`。
4. **HTTP 状态码**：两侧不一致记 `fail`，`first_diff.path = http_status`；
   状态码一致时继续比对 body（错误 envelope 同样可比对）。
5. 差异报告只输出**首个**差异的路径与两侧值摘要（截断 256 字符）。
6. NDJSON 单行上限 8MiB，超限记 `error`。
7. **数组顺序归一化**（`sort_arrays`，默认关闭）：仅对用例声明的点分对象路径
   （如 `data.collectors`）上的数组，在白名单剔除**之后**按规范化 JSON 字符串
   排序再比较；未声明的数组一律严格保序。路径不存在或目标非数组时原样比较。

## 报告格式（report.json）

```json
{
  "generated_at": "2026-09-18T02:00:00Z",
  "baseline": "http://127.0.0.1:8000",
  "target":   "http://127.0.0.1:8080",
  "summary":  { "total": 31, "pass": 29, "fail": 0, "skip": 2, "error": 0 },
  "cases": [
    {
      "name": "tap-data-raw",
      "face": "thirdparty",
      "status": "pass",
      "baseline_status": 200,
      "target_status": 200,
      "first_diff": null,
      "frames_baseline": 1,
      "frames_target": 1,
      "duration_ms": 42
    }
  ]
}
```

`status` 取值：`pass` / `fail` / `skip` / `error`。

## 扩展用例

在 `cases.json` 里追加条目即可。注意：

- 只读用例（GET / 无副作用 POST）优先；带写操作的端点（如
  `POST /api/v2/joblens/share`）会真实改变服务状态，慎用。
- `from=now-1h` 等相对时间在两侧解析时刻不同可能引入数据窗口噪声，
  对拍语义敏感的用例建议固定绝对时间，或通过 `-var` 注入同一时刻。

### 噪声字段与白名单选择原则

按噪声性质三选一，**从严到宽**：

1. **跨用例通用的元字段**（自增 id、分页 cursor、耗时 duration_ms、时间戳
   timestamp）→ 默认白名单（保持 `id/cursor/duration_ms/timestamp`，不轻易扩大）。
2. **特定端点响应里的漂移字段**（如 TAP 数据面 `meta.query_time_ms` 查询耗时，
   两次请求必然不同）→ 该用例的 `extra_whitelist`，不要全局放宽。
3. **数组顺序非确定**（如 `/schema` 的 `data.collectors` 由 map 派生，同一实例
   两次响应顺序不同）→ 该用例的 `sort_arrays` 声明路径排序。

红线：**不得用白名单剔除掩盖真实内容差异**。例如 collectors 里
`agent_name: "gpu"` vs `"cpumem_collector"` 是两个不同 collector 的正常值，
只能靠排序对齐，绝不能把 `agent_name` 加白名单。加白名单前先确认该字段
"任意两次请求都必然不同/无语义"，否则会放行真实回归。

## 单元测试

```bash
GOTOOLCHAIN=auto go test ./internal/difftest/
```

覆盖：双桩一致→PASS；字段差异→FAIL 且首个差异路径；键序/白名单归一化→PASS；
NDJSON 帧数不一致→FAIL；占位符缺失→skip；用例加载校验；超长行报错；
POST body 展开；状态码不一致；基线不可达→error；target 缺省自检；
sort_arrays 声明→PASS / 未声明→FAIL / 无效路径不 panic / NDJSON 逐帧排序 /
排序在白名单剔除之后。
