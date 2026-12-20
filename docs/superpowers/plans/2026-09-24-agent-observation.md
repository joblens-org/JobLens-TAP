# Agent 长作业观测 Implementation Plan

**Goal:** 修正 Condor ID 与长作业观测说明，提供可通过令牌读取的观测模板、调度器 watcher 和数据分析助手。

**Architecture:** 保持已有 collect/coverage/stream 契约；在授权阶段识别裸数字 Condor ID 并让 Agent 端点返回参数错误；将只读资源嵌入 share，由已有令牌路由分发。watcher 调度一次 collect 后跟随调度器终态，按照 coverage 切窗调用原有 fetch 脚本。分析助手只处理本地原始记录，按身份和时间聚合。

**Tech Stack:** Go、Python 3.11 标准库、Bash、HTCondor/Slurm CLI。

## Task 1: 作业身份与指南口径
- [x] 测试：Agent collect 与 GET coverage 对裸数字 Condor ID 返回 400，Slurm 数字 ID 保持可访问。
- [x] 实现：在集群类型解析后识别 Condor 裸数字；同步 guide 与 data-intro 轮询说明及结果呈现；运行包测试。

## Task 2: 独立资源与长作业 watcher
- [x] 测试：令牌资源接口的鉴权、内容类型、路径白名单；watcher 用模拟调度器和 HTTP 服务验证 collect 一次、按 coverage 分段 fetch。
- [x] 实现：references/observe-long-job.md、scripts/joblens_watch.sh、只读资源入口；guide 提供下载和用法；运行测试。

## Task 3: 数据分析助手
- [x] 测试：数组反扁平化、延迟桶边界、分组、summary 不重复计数和累计重置。
- [x] 实现：scripts/joblens_analyze.py 的可导入函数与 CLI；脚本在资源入口可获取；运行测试。

## Task 4: 契约与验证
- [x] 更新 docs/contracts/agent-api.md；运行 Go 包测试、Python 单测、Shell 语法检查与后端 vet/test。
