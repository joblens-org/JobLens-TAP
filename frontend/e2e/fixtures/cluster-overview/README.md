# 集群总览验收规格

本目录的 fixture 与 `e2e/cluster-overview-*.spec.ts` 用于验证真实 Vue、Element Plus 和 ECharts 行为。产品代码不依赖这些文件。

## 隔离 fixture 回归

在 `frontend/` 执行：

```sh
npx playwright test --config=e2e/cluster-overview-acceptance.vite.config.ts
```

该配置自行启动 `127.0.0.1:13110` 的 Vite，未 mock 的 API 代理到封闭端口 `18999`，不得将其改为正式上游。它会执行作业列表、管理员页面、时区、服务不可用、历史记录与分享的固定回归。

## 生产构建与真实 INK 验收的前置条件

以下配置保留了 2026-11-04 验收现场的专用路径，并非无前置条件的通用 CI 入口：

- `cluster-overview-acceptance.dist.config.ts`：新功能 fixture 与 INK live 规格。
- `cluster-overview-visual.config.ts`：桌面、手机、空态、单位和实际绘制元素。
- 两者使用已构建的 `frontend/dist`，以及 `https://127.0.0.1:18933` 上独立的 `/joblens` 前缀兼容 HTTPS 服务；配置本身不会启动后端或反代。
- `mockApi.ts` 的登录辅助读取 `/tmp/opencode/cluster-overview-acceptance-20261104-native/private/local-auth.json`，形状为 `{username,password,origin}`。该文件仅由本地程序读取，不得打印、提交或复制到截图。
- `liveEsCheck.ts` 从同一私有目录读取 `management-ink.json` 的 INK-only 管理配置快照。文件含 ES 凭据，仅用于程序内的语义只读 `_search`；不得提交或输出完整内容。
- `runRoot` 与截图目录固定到该次验收目录。重跑前必须重建独立的临时认证、数据库、配置快照、TLS 和反代环境，并同步修改专用路径；不要复用不明服务或指向正式写入口。
- 原验收结束后私有材料和临时服务已清理；仓库只保存测试源代码，未保存凭据或运行时数据库。

## 证据与安全边界

- fixture 数值不能作为 INK 实际数据；GPU 非空样本只证明绘图契约，INK 无 GPU 数据时应如实显示空态。
- live 仅使用已采集的 `inkcm.ihep.ac.cn`，浏览器阻断未知写请求；登录只写本地临时认证库，作业存在性和详情流 POST 属明确的语义读。
- 禁止触发采集、写监控历史、提交/删除作业或修改上游配置。真实上游验收必须与带模拟写行为的回归使用不同上下文。
- `getOption()` 有数据不等于样本已绘制；稀疏点用例检查真实图形元素。
- 当前 C1 的切档主要检查请求参数，固定延时截图可能捕获旧图。交付时间窗口截图必须额外等待真实 ECharts 轴跨度与选定档位一致，不能仅凭请求或 HTTP 200 宣称 UI 终态。
- ES helper 向前选取完成桶核对，只提供少量桶的抽样证据，不证明全窗口逐桶等价。

报告、原始日志和截图属于本地验收产物，不进入源码提交。
