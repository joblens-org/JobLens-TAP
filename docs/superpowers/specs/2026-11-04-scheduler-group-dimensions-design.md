# Condor / Slurm 差异化组字段适配设计

用户于2026-11-04确认推荐方案并要求交基础general子代理实施。本轮不提交、推送、合并或部署。

## 目标与证据

- IHEPCondor样本同时含HepJob_RealGroup与AcctGroup，例如physics / BES.physics.default；INK之前205条RUNNING仅AcctGroup有值。不能逐行跨语义fallback。
- 生产Slurm620004实测account="gpupwa"、group_id=290、group_name="physics"、状态PENDING。仅1条样本，不声明全队列或运行态覆盖率。
- 修复数据供应链到图表/运行表，普通与管理员、RESTD与CLI共用同一归一接缝；禁止用fixture声称生产验收。

## 数据模型与兼容

在scheduler包增加JobGroupMetadata，JSON对象名为scheduler_groups：

```go
type JobGroupMetadata struct {
    Scheduler string `json:"scheduler"`
    CondorRealGroup string `json:"condor_real_group,omitempty"`
    CondorAcctGroup string `json:"condor_acct_group,omitempty"`
    SlurmAccount string `json:"slurm_account,omitempty"`
    SlurmGroupName string `json:"slurm_group_name,omitempty"`
    SlurmGroupID *int64 `json:"slurm_group_id,omitempty"`
}
```

源字段原值保留；仅判断空白时可用TrimSpace，不改写非空值、不截取AcctGroup层级、不采集AccountingGroup个人尾段。GID为可选非负整数，0有效，缺失/非法不变0、不接受小数或bool、不查本机组文件。函数CondorJobGroups/SlurmJobGroups供普通与admin mapper调用；数据经scheduler.AdminJob → jobs.AdminJob → adminJobRow完整传递。

普通Raw、admin响应以及running_jobs_live行新增scheduler_groups。scheduler_groups只供展示，不用于可见性、tag路由、作业身份或AdminJobFilter。旧HepJob_RealGroup/group/by_group的含义与输出值保持不变；普通Slurm历史account→HepJob_RealGroup兼容映射不删除，admin旧字段不偷偷补成account。

## 总览响应

cluster_overview新增scheduler_type、default_group_dimension及group_dimensions，维度对象定义：

```ts
interface GroupDistribution {
  id: 'condor_real_group' | 'condor_acct_group' | 'slurm_account' | 'slurm_unix_group' | 'slurm_unix_gid'
  label: string
  source: string
  items: { name: string; count: number }[]
  total: number
  covered_count: number
  missing_count: number
  other_count: number
}
```

- Condor两维：实验组 / HepJob_RealGroup，计费组 / AcctGroup。Slurm三维：Unix组 / group_name，计费账户 / account，Unix组ID / group_id。
- items仅RUNNING，count降序/name升序、Top20。total为已取得范围内RUNNING行数；covered_count为全桶非空行数（不是Top20之和）；missing_count=total-covered_count；other_count=covered_count-sum(items)。即sum(items)+other_count+missing_count=total，partial不影响该已返回范围的等式，也不承诺来源全集。
- Condor默认：整张授权快照任何行的RealGroup非空则condor_real_group，否则AcctGroup非空则condor_acct_group，否则condor_real_group。不是逐行fallback；图表与表格使用同一选择。Slurm恒默认slurm_unix_group，名称缺失不改用account/GID。空队列仍返回调度类型对应维度，可由Service已解析的集群类型生成。
- 后端聚合从同一metadata读取；旧by_group仍按历史字段读取，保持兼容。partial仍由既有来源完整性编排透出；未加载、缺字段、TopN余量、部分源失败各自表达。

## 前端

在分布卡标题区提供有可访问名称的维度选择（标明源字段），默认采用后端default_group_dimension；用户选择只在当前集群生效，切簇重置，不发额外请求。所选维度共用于分布items、标题、表格列标题和值；非所选字段不可补值。请求跨簇保护继续由既有epoch/owner token承载。

显示Top20之外作业数、缺字段作业数与来源字段；partial保持页面警告。无RUNNING作业和有RUNNING但全缺所选字段使用不同文案。新后端元数据缺失的旧响应可继续渲染旧group/by_group，但必须标为“组（旧版兼容）”，不得伪称某种新维度。

运行中作业ChartCard actions加“在作业列表中查看”，通过Host的typed emit回到页面统一导航，带当前cluster，首个列表请求即使用该cluster。不新增RUNNING URL参数。空表和加载态也可使用入口（尚未选cluster时禁用）。

面板定义/查询规划仅做必要渐进接缝：从DEFAULT_OVERVIEW_DASHBOARD的line/stat/text面板推导时序spec与(collector,groupBy)请求去重，去除手工重复的TS_PANEL_KEYS/TS_PANEL_SPECS。保留既有四请求共享、null语义、host预算、轮询节奏、epoch和owner防护。不建立查询DSL、不引入依赖。

## 界面约束

沿用现有Element Plus与项目tokens，无新装饰性卡片/渐变。新控件键盘可操作、可见焦点（3:1）、目标至少24px，移动端争取44px；普通文本4.5:1，320px宽不产生页面水平溢出（表格自身滚动除外）。状态不能只靠颜色；不添加动画或固定高度文字容器。

## 验收与边界

TDD必须保存实际RED/GREEN命令及关键结果。覆盖真实三种字段形态、普通/admin/RESTD/CLI、缺失/冲突/GID0/非法GID、Top24与missing/partial、旧筛选不变、配对授权及无样本live的null/zero语义。

前端验证默认/切换/切簇/空缺/旧响应回退、按钮首请求cluster、四时序组合去重与同源共享、原竞态回归。浏览器验证桌面与手机，生产build实际渲染。后端go vet、race-short、build；前端unit及build。真实上游仅允许已知Slurm620004单job GET及必要已保存Condor证据回放，禁止新的生产队列扫描、采集、调度作业或配置写。未执行的真实边界如实标明。
