# POC: StreamRawInProc + 共享 PIT（P2-0）

生产验证用例（2026-09-18 冻结）：

| 项 | 值 |
|---|---|
| 集群 | `cm01.ihep.ac.cn, schedd04.ihep.ac.cn:scheduler@schedd10.ihep.ac.cn` |
| 作业 | `73992885.0`（Condor） |
| 时间窗 | `2026-09-17T10:00:00+08:00` ~ `2026-09-17T11:00:00+08:00`（绝对时间） |
| 数据规模 | cpumem 720 条、new_io_usage 720 条（ES `_count` 核对） |
| 用例 | `cpu-raw-1h`、`io-bucket-1h`、`two-charts-1h` |

环境变量（沿用 TAP 集成测试约定；禁止写入仓库）：

- `TEST_ES_URL` / `TEST_ES_USERNAME` / `TEST_ES_PASSWORD`
- `TEST_CLUSTER_ID` = `cm01.ihep.ac.cn, schedd04.ihep.ac.cn:scheduler@schedd10.ihep.ac.cn`
- `TEST_JOB_ID` = `73992885.0`
- `TAP_BASE_URL`（基线采集，例如 `http://192.168.83.20/tap`）

运行顺序：

1. `go test ./internal/service -run TestPOC -v` — fake ES 单测
2. `scripts/poc/check-pit-index-filter.sh` — 真实 ES 前置验证（Task 1）
3. `go run ./cmd/poc-stream -cases tools/poc/cases.json -out /tmp/poc` — POC 实测
4. `scripts/poc/baseline.sh /tmp/poc` — TAP HTTP 基线
5. `scripts/poc/run-poc.sh /tmp/poc` — 对拍与指标

安全：全部为只读查询（PIT open/search/close、TAP 查询）；凭据仅经环境变量传递，不落盘、不打日志。
