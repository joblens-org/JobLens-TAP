# 管理员级集群汇总面板——内容拆解（复用 JobDetail 基建路线）

> 定位：本文是**内容拆解**（面板 → 组件 → 数据端点的映射与修改清单），不是逐任务执行计划；确认路线后再按 writing-plans 展开为可执行计划。
> 需求来源：dci-grafana INK 仪表盘（`dequ0pxht3ldsa`）的 12 类面板，作为需求规格；Grafana 前端不再依赖，全部在 JobLensSpectra 自建。

## 一、复用资产清单（JobDetail 页已验证的基建）

| 资产 | 位置 | 复用方式 | 改动 |
|---|---|---|---|
| GridStack 网格布局 | `components/GridStackPanel.vue` | 原样复用（editable/readonly 双模式已内置） | 零 |
| 配置驱动看板模式 | `detail/components/DashboardView.vue` | 复制其模式：panels 配置 + 数据字典分发 | 零（新页面照抄模式） |
| 看板配置存取 | `detail/composables/useDashboardConfig.ts` + `api/dashboards.ts` | dashboards API 本就按 uid 存取（`job-detail-default`），总览页换 uid `cluster-overview-default`，管理员可编辑布局的能力免费获得 | 零 |
| 面板注册与分发 | `detail/components/panelRegistry.ts` + `GenericPanel.vue` | 面板类型 → 组件的分发机制原样复用 | 零 |
| LinePanel（折线/包络） | `detail/components/panels/LinePanel.vue` | 数据契约 `{timestamp, value}`，支持 `{leaf: number[]}` 多序列——集群聚合时序形状直接兼容 | 零 |
| StatPanel（单值卡） | `detail/components/panels/StatPanel.vue` | 取 value 末值 + 单位；状态卡/jobtype 卡可用 | 零 |
| TablePanel（表格） | `detail/components/panels/TablePanel.vue` | 作业总表可评估复用，或继续用 RunningJobTable 加实时列 | 二选一 |
| ECharts 通用封装 | `components/EchartsLine.vue` | `option` prop 全量透传（`setOption(option, notMerge)`）——饼图/条形图零新依赖 | 零 |
| 图表域逻辑 | `domain/`：downsample、alignedTimeAxis、linePanelLayout、representation | 时序降采样/时间轴对齐直接用于聚合序列 | 零 |
| 状态统计卡样式 | `joblist/components/JobStatsCards.vue` | 卡片视觉模式（stat-card/stat-label/stat-number） | 零 |
| 授权与作业查询 | 后端 `viz/jobs.Service`（QueryUserJobs 接缝 + 三类缓存） | 总览页数据源，天然实现「用户级=授权范围内 / 管理员级=全集群」两级语义 | 零 |

## 二、逐面板拆解（Grafana 面板 → 自建实现）

| # | Grafana 面板 | 自建组件方案 | 数据端点 | 后端工作 | 前端工作 |
|---|---|---|---|---|---|
| 1 | RUN/QUEUE/HOLD 统计卡 | StatPanel×3 或 JobStatsCards 模式卡组 | `cluster_overview` → stats | 新端点 | 零（复用） |
| 2 | 六类 jobtype 运行数卡 | 动态小卡组（label+count，复用 stat-card 样式） | `cluster_overview` → by_job_type | 同端点 | 新小卡组件 |
| 3 | Job Table（CPU/Mem/连接/时长实时列） | RunningJobTable 加 4 实时列（沿用现有表，不动 TablePanel） | `query_job`（已有）+ `running_jobs_live` | 新端点 | 表格加列 + 拉数 composable |
| 4 | Job Connect 热力图 | **降级**为 LinePanel 连接数时序（每 job 一序列或 top N）；真热力图后置 | `cluster_timeseries`(net) | 新端点 | 零（LinePanel 兼容） |
| 5 | host/group/jobtype 分布（饼+时序） | DistributionPanel（EchartsLine 透传 bar/pie option）+ LinePanel 时序 | `cluster_overview`（快照饼）+ `cluster_timeseries`（分组时序） | 同端点 | 新 DistributionPanel |
| 6 | 集群 Memory / CPU / CPU avg 曲线 | LinePanel 直接复用（`{leaf:...}` 多序列） | `cluster_timeseries`(cpumem) | 同端点 | 零 |
| 7 | GPU 区（aicore%/HBM 曲线） | LinePanel 直接复用 | `cluster_timeseries`(gpu) | 同端点 | 零 |
| 8 | Status Detail 状态时间线 | **无对应组件，两条子选项**：a) 本期砍掉；b) SQLite 快照表 + 采样器 + 新 stateTimeline 面板（新存储+后台写路径，成本最高） | — | a) 无 / b) 新表+采样 | a) 无 / b) 新面板 |
| 9 | 变量下拉过滤（jobid/user/jobtype/group/host） | 页面顶部筛选条（cluster_overview 返回的维度值做下拉），过滤参数透传各端点 | 各端点带 filter 参数 | 参数透传 | 新筛选条组件 |

## 三、后端修改清单（3 个新只读端点，全部走既有接缝）

1. **`GET /joblens/cluster_overview`**（cookie 面）
   - 复用：`viz/jobs.Service.AllJobs`（需先从 QueryJobs 抽出，Task 1）+ `EffectiveUserGroups` 授权链 + `envelope.WriteOK`
   - 返回：`{total, stats{running,idle,holding,other}, by_job_type[], by_host[], by_group[]}`（运行中作业三维分组，count 降序 top20）
2. **`GET /joblens/running_jobs_live`**（cookie 面）
   - 复用：`AllJobs` + `monitor.Service.LatestByJobs`（新方法：cpumem/net 两索引族 terms+top_hits 查询，`.keyword` 字段，10 分钟窗口，≤500 作业）
   - 返回：`{jobs:[{job_id,cpu_percent,mem_mb,connections,pid,sample_time}]}`
3. **`GET /joblens/cluster_timeseries`**（cookie 面）——自建路线独有的最大新增
   - 复用：`monitor.Searcher` 接缝 + `repository.ESClient`
   - ES 查询：`date_histogram`(interval 参数) + `avg`(cpuPercent/mem_rss_kb) 按 `job_info.NativeJobID.keyword` 或 host 分组（`group_by=none|job|host|jobtype`），索引族参数 `collector=cpumem|net|gpu`，时间窗 from/to
   - 返回：`{timestamp[], series:{<key>:{cpu_percent[],mem_mb[]}}}`（形状对齐 LinePanel 的 `{timestamp, value:{leaf:[]}}`）
   - 性能边界：时间窗与分组基数上限（如 ≤24h、≤50 序列），超限 400
4. dashboards 表预置一行 `cluster-overview-default`（数据行，非代码；PUT 接口 admin 已可用）

## 四、前端修改清单（文件级）

| 文件 | 动作 | 内容 |
|---|---|---|
| `router/index.ts` | 改 | `/joblens` 壳下加 `overview` 子路由（一行） |
| `views/joblens/overview/index.vue` | 新 | 页面壳：筛选条 + GridStackPanel 只读布局 + 编辑入口（admin）；照抄 detail/index.vue 模式 |
| `views/joblens/overview/composables/useClusterOverview.ts` | 新 | 并行拉三端点 + 30s 轮询 + 组装 `Record<output, {timestamp,value}>` 数据字典 |
| `views/joblens/overview/components/OverviewPanelHost.vue` | 新 | 简化版 EntityPanel：按 `panel.metric.output` 从数据字典取段传 panelRegistry 组件（不走 detail 流投影） |
| `views/joblens/overview/components/DistributionPanel.vue` | 新 | EchartsLine 透传 bar/pie option 渲染分布 |
| `views/joblens/overview/defaultOverviewDashboard.ts` | 新 | 默认布局：状态卡区 + 分布区 + 时序区 + 作业表 |
| `joblist/components/RunningJobTable.vue` | 改 | 加 CPU%/Mem/连接/时长 4 列（live 数据 map by job_id，无样本 `—`） |
| `api/joblens.ts` + `types.ts` | 改 | 三个新 API 函数 + 类型 |
| Vitest | 新 | overview 页组件 spec + api spec |

## 五、两条路线对比（bridge vs 自建）

| 维度 | A：Grafana 供数桥 | B：自建汇总面板（本文） |
|---|---|---|
| 后端工作量 | AllJobs + LatestByJobs + 采样器/exposition + /metrics 端点（4 任务） | AllJobs + LatestByJobs + 3 个 JSON 端点（其中 cluster_timeseries 是新聚合查询） |
| 前端工作量 | 零 | 新页面 + 4 组件 + 路由（约 8 文件） |
| 集群时序/热力图/状态时间线 | Prometheus 免费提供 | cluster_timeseries 需自建；状态时间线需快照存储（成本最高项） |
| 外部依赖 | DCI Prometheus scrape job 运维配合 + 面板 metric 改名 | 无 |
| 授权边界 | exporter 为 admin 视角，不经 JobLens 会话 | 全部走会话授权，天然用户级/管理员级两级 |
| UI 一致性 | Grafana 风格独立存在 | 与 JobLens 现有 UI/布局体系一体，管理员可编辑布局 |
| 预估 | 后端 1–2 天 + 运维协调 | 后端 2–3 天 + 前端 2–3 天 |

**共用说明**：`AllJobs` 与 `LatestByJobs` 两个接缝是两条路线的共同底座，先做不浪费；差异只在输出层（exposition vs JSON+页面）与时序来源（Prometheus vs 自建聚合）。

## 六、拆解结论

- 最小可用集（先做）：Task 底座（AllJobs/LatestByJobs）+ `cluster_overview` + `running_jobs_live` + 前端页面（状态卡/分布/作业表实时列）≈ 覆盖 Grafana 面板 #1/2/3/5(快照饼)/9。
- 第二批：`cluster_timeseries` 端点 → 面板 #4(降级)/5(时序)/6/7 全通。
- 后置决策点：状态时间线（#8，需快照存储）；GPU 区数据有效性（外部确认：节点 gpu.py 对 Ascend NPU 的支持）。
