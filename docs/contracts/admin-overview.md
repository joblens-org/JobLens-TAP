# 管理员资源与作业总览

入口 `/joblens/admin/overview`，仅管理员会话可见。普通用户接口及授权窗口保持原有语义。

> 暂缓上线说明：本功能尚未调试完成，生产构建默认屏蔽前端入口（用户菜单项与路由），
> 由 `VITE_ADMIN_OVERVIEW_ENABLED` 控制（生产 `.env.production` 为 `false`，开发为 `true`）；
> 后端接口保持不变。调试完成后将该变量改为 `true` 或移除即可恢复入口。

## 节点与配置

节点全集来自 `TAP_SERVICE_REGISTRY_URL` 的 `/services`，保留异常 Agent；同一规范化 host 的多个服务登记只计一个节点。完整主机名必须精确匹配，短名仅在唯一时匹配。调度器和配置快照不能扩充节点全集；作业关联的未注册节点标为采集范围外。

通过 `JOBLENS_ADMIN_INVENTORY_PATH` 加载只读 JSON，格式见 `backend/deployments/admin-inventory.example.json`。只导入白名单硬件字段，文件最多 10 MiB；缺失配置、名称歧义及无效快照均保留节点并报告未知。快照解析结果缓存一小时，替换文件后最迟一小时生效，重启服务可立即重新加载。

`memory_bytes` 是配置内存，`system_memory_bytes` 是系统可见内存，分别汇总，以 GiB 展示。缺失静态字段可由 Agent `/utils/hardware_info` 补充；来源为 `inventory`、`agent`、`mixed` 或 `unknown`。`gpus:null` 表示未知，`gpus:[]` 表示已确认无 GPU；Agent 返回空 GPU 探测结果不视为确认无 GPU。CPU 型号及任一内存来源已知时计入“配置已知节点”。硬件汇总只是已注册节点的已知配置资源。

## 接口

统一前缀 `/api/v2/joblens/admin`；成功响应沿用 `{data,meta}`，错误沿用 `{detail}`，全部响应 `Cache-Control: no-store`。所有接口验证管理员权限；POST 还校验会话 CSRF。

| 方法与路径 | 内容 |
|---|---|
| GET `/overview?cluster_name=…` | 节点、作业、来源完整性、资源汇总、CPU/RSS/IO Top 10 |
| GET `/nodes`、`/jobs` | 相同快照的分页结果 `{items,total}`；`page` 默认 1，`limit` 默认 100、最大 500 |
| GET `/nodes/{id}` | 配置、运行诊断和关联作业；ID 为不透明节点标识 |
| POST `/collection-batches/preview` | 无写入预检，返回逐节点及 Slurm step 结果 |
| POST `/collection-batches` | 创建或幂等返回批次，HTTP 202 |
| GET `/collection-batches` | 最近 100 个批次；后台活动批次扫描不受此限制 |
| GET `/collection-batches/{id}` | 操作者、逐节点状态、采集器、确认时间及截止时间 |

`/overview`、`/jobs`、`/nodes` 和 `/nodes/{id}` 支持可选参数 `hepjob_job_type`（ClassAd `HepJob_JobType`）与 `hepjob_real_group`（ClassAd `HepJob_RealGroup`）。每个参数仅接受一个值，去除首尾空白后区分大小写精确匹配；两项同时提供时取交集，缺失对应属性的作业不匹配，空值不限制。每项最多 256 字节 UTF-8，不接受控制字符或重复参数，非法输入返回 422。

例如：`GET /api/v2/joblens/admin/overview?cluster_name=compute&hepjob_job_type=simulation&hepjob_real_group=juno`。Condor RESTD 的 `constraint` 和 CLI 的 `-constraint` 在调度查询时应用条件，并投影返回两个属性；ES 只查询筛选后的作业。应用 ClassAd 筛选时跳过非 Condor 作业来源，标记 `not_applicable`；不将这些属性映射为 Slurm account/name。

作业响应增加 `hepjob_job_type`、`hepjob_real_group`，未提供时为空字符串；总览的 `job_filter` 回显实际条件。ClassAd 所属组与调度器 `tag` 独立，作业身份、只读下钻和批量采集仍使用原有 tag。运行作业数、样本状态与排名表示筛选范围内的结果。页面点击“查询作业”或按回车提交条件，URL 保存已应用的条件及集群，刷新保留条件。节点详情沿用当前 ClassAd 条件。

作业响应（2026-11-04）另增 `scheduler_groups` 调度器组字段原值快照对象（Condor `{scheduler,condor_real_group?,condor_acct_group?}`，Slurm `{scheduler,slurm_account?,slurm_group_name?,slurm_group_id?}`，键 omitempty、仅有真实调度器来源的作业携带）；只供展示，不参与 `hepjob_*` 筛选与作业身份，详见 [http-api.md](http-api.md) 注。

前端将资源总览和作业检索分为两个视图。带 `hepjob_job_type` 或 `hepjob_real_group` 的链接直接打开作业检索；`view=jobs` / `view=resources` 保留手动选择。来源不完整时先显示可展开摘要；作业表首行呈现身份与观测值，展开查看调度器 tag、提交时间及逐节点采集证据。实验组和类型由调度器过滤；用户、状态、tag 和作业 ID 只筛选已返回结果。作业页的“清空作业条件”保留集群，资源页的“重置筛选”清空页面筛选。资源视图可见时每 30 秒自动刷新；作业检索默认手动刷新，开启后每 60 秒更新一次，页面隐藏时暂停。

预检请求：

```json
{"cluster_name":"compute","jobs":[{"tag":"pool-a","job_id":"123.0","submitted_at":"2026-09-23T01:00:00Z"}]}
```

创建请求增加 `idempotency_key`（8–128 字符）。同一操作者、同一键及同一请求返回原批次；同键不同请求返回 409。每批一个集群、1–50 个运行作业，提交时间为实例身份的一部分。

## 采集与证据

每次预检去重 Agent 探测，并通过共享四路并发和 45 秒总期限限制查询成本。执行前再次查询权威调度身份、属主、节点及 Condor 动态 slot；仅使用注册中心中 type/tag 可唯一关联管理集群的服务，绝不使用默认 Agent 地址。

采集器集合取 Agent 已配置的作业级采集器与 `cpumem,net,gpu,new_io_usage,fs_metadata` 的交集。已有登记缺少采集器时返回 `config_mismatch`，不重复添加、扩展或删除重建。旧 Agent 缺少状态接口时标为 `unsupported`，不下发。Slurm 已有登记按明确 step 分别核对；新登记沿用 Trigger 的 step 0 约定，不推测或重建其他 step。

逐节点状态包括 `queued`、`dispatching`、`waiting_samples`、`sampled`、`config_mismatch`、`unsupported`、`out_of_scope`、`failed`、`unknown`、`interrupted`、`no_samples`。登记被接受不代表已产生样本；仅同一身份、节点、step 的各所需采集器在登记确认后产生新样本，才标为 `sampled`。批次 `completed` 表示处理结束，仍须检查逐节点结果，可能包含范围外节点或失败。等待时间为 `max(15 分钟, 3 × 周期)`。

批内及跨批合计最多两路下发，同一 Agent 保持串行。SQLite 保存操作者、幂等身份与结果。外部写入前保存 `dispatching`；不确定响应先重新读取登记，不自动重试 add。重启后未确认操作标为中断，已确认登记继续观察；作业离开调度队列后仍按批次保存的身份检查 ES。

## 刷新与统计口径

总览缓存只复用集群和 ClassAd 条件都相同的结果；每个集群最多保留最近一组条件，避免任意筛选值导致缓存无限增长。

总览共享缓存 30 秒、节点运行诊断 60 秒、硬件一小时。后台有界队列收集节点诊断，首屏可能显示待诊断；前端不直接遍历 Agent。默认样本窗口 15 分钟，新鲜度为 `max(60 秒, 3 × 周期)`。RPC、采集执行、Writer 性能和 ES 新鲜度分别呈现；空闲不是故障，Writer 调用成功不等于 ES 已确认写入。

采样覆盖以注册节点上的运行作业实例为分母，保留每个 Slurm step 的证据。调度或 ES 查询失败、截断时展示不完整来源并隐藏完整分母百分比。Condor 查询默认最多 10000 条，可通过 `JOBLENS_ADMIN_CONDOR_RESULT_LIMIT` 调整（0 取消该调度上限）；达到上限即报告不完整。ES 每次最多 1000 个作业，每类采集器最多 50 页、每页 200 个实例、响应 8 MiB；查询超时或达到预算报告不完整，不将缺失值填零。

CPU 核数来自作业 CPU 百分比除以 100；RSS 为作业进程驻留内存，可能重复计入共享页；IO 为 `rchar_speed+wchar_speed`，不是物理磁盘带宽。排行榜只反映已采样作业的观测值，不是整机利用率。

从本页打开作业使用 `observe_only=1`、明确 tag 和属主，禁止自动启动采集或添加普通用户监视记录。

## 部署与验证

先更新 JobLens Trigger，使 `GET /joblens/collectors/status` 转发核心 `CollectorScheduler/status`。核心旧版本返回 501，RPC 不可用返回 503，核心错误返回 502。

快照默认可留空；后续 SQL dump 先离线转换为示例格式并核对 hostname 和字节单位。Compose 可用覆盖文件只读挂载：

```yaml
services:
  joblens-backend:
    environment:
      JOBLENS_ADMIN_INVENTORY_PATH: /inventory/nodes.json
    volumes:
      - /absolute/path/nodes.json:/inventory/nodes.json:ro
```

后端关键检查：`go test -race -short ./internal/admin ./internal/store ./internal/scheduler ./internal/viz/jobs ./internal/vizapi`。`TestAdminBatchEndToEndMultiNodeWithElasticsearch` 覆盖真实认证路由、异步执行器、SQLite、ES 客户端和两个 HTTP Agent 夹具，日志包含批次 ID 及部分/完整样本转换。前端运行 `npm run test:unit && npm run build`，浏览器回归见 `e2e/admin-overview.spec.ts` 和 `e2e/admin-detail-authorization.spec.ts`。这些测试使用外部服务夹具；上线时仍需用实际 dump、调度器及 ES 验证匹配和采样。
