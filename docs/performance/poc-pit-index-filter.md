# POC 前置验证：PIT 跨索引 + `_index` 过滤（方案 A）

- 日期：2026-09-18
- 环境：生产 ES `omat4htc`（ES 9.1.3，`omat4htc-es.ihep.ac.cn:443`）
- 验证脚本：`backend/scripts/poc/check-pit-index-filter.sh`（只读）
- 数据集：`cpumem_collector_2026.09.17`、`new_io_usage_collector_2026.09.17`

## 步骤与结果

| 步骤 | 结果 |
|---|---|
| 1. 单 PIT 打开在 `cpumem_collector_*` + `new_io_usage_collector_*` | ✅ 返回 PIT id（长度 376） |
| 2. PIT 内 `terms._index=[cpumem...]` 查询 | ✅ 2 条命中，索引全部为 `cpumem_collector_2026.09.17` |
| 3. PIT 内 `terms._index=[new_io_usage...]` 查询 | ✅ 2 条命中，索引全部为 `new_io_usage_collector_2026.09.17` |
| 4. 关闭 PIT | ✅ |

## 判定

**OK → 采用方案 A（单 PIT + `_index` terms 过滤）**，Task 4 使用 `mode=single-pit`。

## 重要兼容性发现（ES 9.x）

- PIT open 的 `index` **必须放在 URL 路径**（`POST /{index1},{index2}/_pit`），放 body 会返回：
  `x_content_parse_exception: [open_point_in_time_request] unknown field [index]`
- TAP 现有实现（`repository/pit.go` 的 `go-elasticsearch OpenPointInTime(indices, ...)`）已按 URL 路径调用，与新版本兼容，无需改动。

## 影响

- 共享 PIT 方案在真实生产 ES 上可行；同 cluster 多 collector 分支可共用一个 PIT 快照。
- POC 用例（`tools/poc/cases.json`）冻结于：
  - 集群 `cm01.ihep.ac.cn, schedd04.ihep.ac.cn:scheduler@schedd10.ihep.ac.cn`
  - 作业 `73992885.0`，窗口 `2026-09-17T10:00:00+08:00 ~ 11:00:00+08:00`
  - 数据量：cpumem 720 条 / new_io_usage 720 条
