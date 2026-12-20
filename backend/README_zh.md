# JobLens TAP

计算集群可观测性数据中台（Trigger&Access Point）

> **仓库总览**：[../README.md](../README.md)（JobLensSpectra monorepo）

## 项目概述

JobLens TAP 是一个高性能、无状态的计算集群可观测性数据查询网关，屏蔽底层多个 Elasticsearch 集群的差异，提供统一的数据查询出口。支持多集群并行查询、时序聚合、任务摘要、字段别名映射以及采集触发等功能。

### 核心特性

- **多集群透明路由**: 自动从管理 API 获取集群元数据（cluster → index 映射、端点、凭证），支持 `*` 通配和逗号分隔的多集群并行查询
- **字段别名系统**: 通过外部注册文件（`collector-registry.json`）管理别名 → ES 字段路径映射，新增采集器和指标无需改代码，支持 SIGHUP 热重载
- **采集器注册中心**: 内置 cpumem/io/net/gpu 采集器支持，采集器列表和索引命名规则可配置
- **惰性 ES 连接**: 不在启动时连接 ES，首次查询时才创建客户端（双检锁保证并发安全）
- **游标分页**: 基于 `search_after` 实现高效连续分页
- **优雅关闭**: SIGINT/SIGTERM 优雅退出，SIGHUP 热重载采集器注册文件
- **扁平化输出**: 去除 ES 嵌套元数据，返回纯净业务字段

## 技术栈

- **语言**: Go 1.25
- **Web 框架**: Gin v1.11
- **ES 客户端**: go-elasticsearch v8
- **配置管理**: 环境变量（caarlos0/env）

## 快速开始

### 环境要求

- Go 1.25+
- Elasticsearch 集群（通过管理 API 提供集群元数据）

### 本地开发

```bash
# 下载依赖
make deps

# 编译
make build

# 运行测试（所有测试，包括 tests/ 和 internal/ 下的白盒测试）
make test

# 短测试模式（跳过 ES 集成测试）
go test -v -short ./...

# 本地运行
export TAP_MANAGEMENT_API_URL="https://your-management-api.example.com"
export TAP_COLLECTOR_REGISTRY_PATH="./collector-registry.json"
make run
```

### Docker 部署

```bash
# Docker 构建镜像
make docker-build

# Docker 启动
make docker-up

# Docker 停止
make docker-down

# Docker 日志
make docker-logs
```

> 如果仅需编译二进制（不依赖 Docker），执行 `make build`，产物为 `bin/server`。

## API 概览

所有接口统一返回 `{code, message, data, meta}` 结构。

### 端点列表

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/health` | 服务健康检查 |
| GET | `/ready` | 就绪探针（检查 ES 集群连接状态） |
| GET | `/data/raw` | 原始数据查询（日志级别采样点） |
| GET | `/data/raw/stream` | 原始数据流式查询（分页 + k-way merge，NDJSON/SSE） |
| GET | `/data/timeseries` | 时序聚合查询（图表级别，仅支持单集群） |
| GET | `/data/timeseries/stream` | 时序流式查询（时间窗分片，NDJSON/SSE） |
| GET | `/data/summary` | 任务摘要查询（仅支持单集群） |
| GET | `/data/check-job` | Job 数据存在性检查（轻量级，size=0） |
| GET | `/schema` | Schema 发现（字段与集群元数据） |
| GET | `/skill` | Skill API 文档（供可视化管线消费） |
| POST | `/collect` | 触发作业采集（自动查询节点信息） |
| POST | `/collect/direct` | 直接触发采集（用户提供节点信息） |

### 快速示例

```bash
# 健康检查
curl http://localhost:8080/health

# 原始数据查询
curl "http://localhost:8080/data/raw?cluster=sz01&job=172.0&from=now-1h&fields=cpu,mem"

# 时序聚合查询（多指标，支持 by=host 或 by=collector）
curl "http://localhost:8080/data/timeseries?cluster=sz01&job=172.0&metric=cpu,mem&interval=1m&from=now-1h&by=host"

# 流式原始查询（默认 NDJSON；超大结果内存有界）
curl -N "http://localhost:8080/data/raw/stream?cluster=sz01&job=172.0&full_range=true&page_size=500"

# 流式时序查询（通过 Accept 头使用 SSE）
curl -N -H "Accept: text/event-stream" \
  "http://localhost:8080/data/timeseries/stream?cluster=sz01&job=172.0&metric=cpu&interval=1s&from=now-7d"

# 任务摘要
curl "http://localhost:8080/data/summary?cluster=sz01&job=172.0"

# Job 数据存在性检查
curl "http://localhost:8080/data/check-job?cluster_name=sz01&job_id=172.0"

# Schema 发现
curl "http://localhost:8080/schema?cluster=sz01"

# 触发采集（多采集器）
curl -X POST "http://localhost:8080/collect" \
  -H "Content-Type: application/json" \
  -d '{"cluster_name":"sz01","cluster_tag":"sz01_tag","job_id":"172.0","collector":"cpumem,io,net"}'
```

> 完整 API 文档参见 [doc/API_zh.md](./doc/API_zh.md)，管理 API 响应规范参见 [doc/management-api_zh.md](./doc/management-api_zh.md)

## 配置说明

所有配置通过环境变量加载，无需配置文件。

| 变量 | 必填 | 默认值 | 说明 |
|------|------|--------|------|
| `TAP_PORT` | 否 | `8080` | 服务端口 |
| `TAP_LOG_LEVEL` | 否 | `info` | 日志级别 |
| `TAP_READ_TIMEOUT` | 否 | `30s` | HTTP 读超时 |
| `TAP_WRITE_TIMEOUT` | 否 | `30s` | HTTP 写超时 |
| `TAP_MANAGEMENT_API_URL` | **是** | - | 管理 API 地址，集群元数据来源（路径 `{URL}/api/clusters/scheme`） |
| `TAP_MANAGEMENT_CACHE_TTL` | 否 | `5m` | 集群信息缓存 TTL |
| `TAP_MAX_SIZE` | 否 | `10000` | 单次查询最大返回数 |
| `TAP_DEFAULT_SIZE` | 否 | `100` | 单次查询默认返回数 |
| `TAP_MAX_TIME_RANGE_DAYS` | 否 | `7` | 最大查询时间范围（天） |
| `TAP_DEFAULT_INTERVAL` | 否 | `1m` | 时序查询默认聚合粒度 |
| `TAP_QUERY_TIMEOUT` | 否 | `60s` | 单次 ES 查询超时 |
| `TAP_MAX_ES_BUCKETS` | 否 | `65536` | 单次查询预估桶数硬上限 |
| `TAP_MAX_METRICS` | 否 | `20` | 单次时序查询最大指标数 |
| `TAP_MAX_CONCURRENT_STREAMS` | 否 | `16` | 并发流式请求上限 |
| `TAP_MAX_FLATTEN_FIELDS` | 否 | `2000` | 单条记录扁平化最大键数 |
| `TAP_STREAM_PAGE_SIZE` | 否 | `500` | raw 流单页大小 |
| `TAP_STREAM_WINDOW_BUCKETS` | 否 | `5000` | 时序流单窗最大桶数 |
| `TAP_STREAM_MAX_RECORDS` | 否 | `100000` | 流式单请求记录数硬上限（客户端 `max_records` 只能调低） |
| `TAP_STREAM_MAX_WINDOWS` | 否 | `2000` | 时序流最大时间窗数 |
| `TAP_STREAM_MAX_BYTES` | 否 | `67108864` | 单流最大输出字节数 |
| `TAP_STREAM_PAGE_MAX_BYTES` | 否 | `8388608` | 单次 ES 响应解码字节上限 |
| `TAP_STREAM_MAX_CLUSTERS` | 否 | `16` | 单次流式查询最大集群数 |
| `TAP_STREAM_PIT_KEEP_ALIVE` | 否 | `2m` | 快照分页/续传的 PIT 租约 |
| `TAP_STREAM_WRITE_TIMEOUT` | 否 | `30s` | 流式响应的每次写入截止时间刷新 |
| `TAP_STREAM_CURSOR_KEY` | 否 | 随机 | 续传游标 HMAC 密钥（需跨重启续传时设置为固定值） |
| `TAP_STREAM_TIMEOUT` | 否 | `10m` | 单个流的整体超时 |
| `TAP_SSE_HEARTBEAT` | 否 | `15s` | SSE 心跳间隔 |
| `TAP_COLLECTOR_REGISTRY_PATH` | 推荐 | - | 采集器注册文件路径（JSON），支持 SIGHUP 热重载 |
| `TAP_DEFAULT_COLLECTORS` | 否 | `cpumem,io,net` | 默认采集器列表（仅注册文件未设置时生效，已废弃） |
| `TAP_SERVICE_REGISTRY_URL` | 否 | - | 服务注册中心地址（采集触发用） |
| `TAP_SERVICE_REGISTRY_TIMEOUT` | 否 | `5s` | 注册中心查询超时 |
| `TAP_AGENT_RETRY_INITIAL_DELAY` | 否 | `500ms` | Agent 重试初始延迟 |
| `TAP_AGENT_RETRY_MAX_ATTEMPTS` | 否 | `3` | Agent 最大重试次数 |
| `TAP_AGENT_RETRY_MULTIPLIER` | 否 | `2.0` | Agent 重试退避因子 |
| `TAP_SKILL_API_BASE_URL` | 否 | - | Skill API 基础 URL |

### 采集器注册文件

`TAP_COLLECTOR_REGISTRY_PATH` 指向的注册文件格式如下（项目根目录提供了 `collector-registry.json` 示例）：

```json
{
  "version": 1,
  "collectors": [
    {
      "name": "cpumem",
      "description": "CPU和内存采集器",
      "agent_name": "cpumem_collector",
      "aliases": [
        {"alias": "cpu", "es_field": "data.summary.cpuPercent", "type": "float", "summary_agg": "extended_stats", "record_field": "cpu"},
        {"alias": "mem", "es_field": "data.summary.mem_rss_kb", "type": "long", "summary_agg": "extended_stats", "record_field": "mem"}
      ]
    },
    {
      "name": "new_io_usage",
      "description": "新版IO采集器（eBPF job级）",
      "agent_name": "new_io_usage_collector",
      "aliases": [
        {"alias": "io_bytes", "es_field": "data.job_total.rchar", "type": "long", "summary_agg": "sum", "record_field": "io_bytes"},
        {"alias": "file_rchar", "es_field": "data.files.total.rchar", "type": "long", "nested_path": "data.files"}
      ]
    }
  ],
  "global_aliases": [
    {"alias": "host", "es_field": "hostname.keyword", "type": "keyword"},
    {"alias": "time", "es_field": "@timestamp", "type": "date"}
  ]
}
```

- `collectors[].name`: 采集器名称，决定默认索引命名 `{name}_collector_{date}`
- `collectors[].agent_name`: 节点侧采集器实例名（`/collect` 触发时作为 `Lens` 传递）；缺省等于 `name`。例如 `new_io_usage` → `new_io_usage_collector`
- `collectors[].aliases`: 采集器专属字段别名映射
- `aliases[].summary_agg`: 可选 — 声明后该别名参与 `/data/summary` 聚合（`extended_stats` → `{max, avg, p99}`，`sum`/`max`/`min`/`avg` → `{value}`）
- `aliases[].record_field`: 可选 — 声明后该别名提取为 `/data/raw` 记录的快捷字段（`cpu`/`mem`/`name`/`io_bytes`）
- `aliases[].nested_path`: 可选 — 面向 ES `nested` mapping 的数组字段；时序聚合接口自动包裹 nested aggregation
- `global_aliases`: 所有采集器共享的全局别名

新增采集器只需编辑本文件（支持 SIGHUP 热重载），无需改动代码。

## 项目结构

```
backend/（JobLens-TAP 后端项目）
├── cmd/server/              # 程序入口
├── internal/
│   ├── config/              # 环境变量配置加载
│   ├── cluster/             # 集群元数据管理器（管理 API 拉取 + 缓存）
│   ├── handler/             # Gin HTTP 处理器
│   ├── service/             # 业务逻辑层
│   ├── repository/          # ES 客户端管理（惰性创建，双检锁）
│   ├── model/               # 数据模型、采集器注册中心
│   ├── middleware/           # Gin 中间件（Recovery → Logger → ErrorHandler）
│   └── skill/               # Skill 接口模板
├── tests/                   # 黑盒集成测试（package tests）
├── pkg/utils/               # 预留工具包
├── collector-registry.json  # 采集器注册文件示例
├── Makefile                 # 构建脚本
├── doc/                     # 文档
│   ├── API.md               # API 接口文档（英文）
│   ├── API_zh.md            # API 接口文档（中文）
│   ├── management-api.md    # 管理 API 响应规范（英文）
│   └── management-api_zh.md # 管理 API 响应规范（中文）
├── design.md                # 设计文档（仅供参考）
└── README.md
```

### 中间件链顺序（不可变更）

```
Recovery → Logger → ErrorHandler
```

## 开发

### 常用命令

```bash
make deps          # 下载依赖 + tidy
make build         # 编译到 bin/server
make run           # go run ./cmd/server
make test          # 运行全部测试（tests/ + internal/）
make test-coverage # 测试覆盖率报告
make fmt           # go fmt ./...
make lint          # golangci-lint run ./...
make clean         # 清理 bin/ 和 go clean
```

### 测试说明

- **两类测试**:
  - `internal/**/*_test.go`：白盒单元测试，不依赖 ES
  - `tests/`：黑盒集成测试（`package tests`），依赖真实 ES
- 集成测试需要真实 ES 集群，需设置 `TEST_ES_URL`、`TEST_CLUSTER_ID`、`TEST_JOB_ID`、`TEST_ES_USERNAME`、`TEST_ES_PASSWORD` 环境变量
- ES 不可达时 `TestMain` 静默退出（code 0），不阻塞 CI
- 使用 `-short` 跳过集成测试

## License

[Apache License 2.0](./LICENSE)
