# Scheduler Group Dimensions Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development. No commits are authorized; review the full working-tree diff including untracked files instead of commit ranges.

**Goal:** 修复Condor/Slurm不同组字段供应链，并按明确维度呈现总览与运行表。

**Architecture:** 调度器共享归一helpers保留原字段，授权编排不动。总览增加类型化维度与完整计数；前端本地选择、页面统一导航，查询规划复用既有请求生命周期。

**Tech Stack:** Go 1.25+ / Vue3 / TypeScript / Vitest / Playwright。

**Spec:** `docs/superpowers/specs/2026-11-04-scheduler-group-dimensions-design.md`（用户已批准推荐方案）。

## Steps

- [x] Task 1: 后端字段归一、聚合与新增响应契约
- [x] Task 2: 前端明确维度、JobList入口与面板查询接缝
- [x] Task 3: 独立全量评审、跨层浏览器验收及问题修复

## Global Constraints

- 仅基础general，明确模型zhipuai-coding-plan/glm-5.3-flash#max；禁止Nexus及worker嵌套派发、自等待。
- 工作区/tmp/opencode/joblens-scheduler-groups-20261104，分支bugfix/scheduler-group-dimensions，基线88bf319。
- 不stage/commit/push/merge/deploy，不修改main或其他仓库，不改生产配置、不触发采集/调度写；worker禁止任何生产HTTP/SSH请求。
- 后端注释中文/gofmt；前端2空格单引号无分号；不加依赖，不改legacy冻结快照或既有授权/筛选/tag路由。
- 先写失败测试并运行RED，再最小实现GREEN；报告真实命令、输出、限制。用户已批准方案，worker亲自执行，不反复请求批准。
- 元数据和字段/维度名称、计数等式、默认策略以Spec为准；普通Slurm旧account兼容键与admin旧字段值保持原义。
- 输出报告/日志在本计划专属.superpowers/sdd目录，Git改动保留未提交；不删除工作区或证据。

### Task 1: 后端字段归一、聚合与新增响应契约

**Files:** 创建scheduler/job_groups.go及job_groups_test.go、viz/jobs/group_dimensions.go及测试；修改scheduler/provider.go、restd_condor.go、restd_slurm.go、admin.go、admin_condor.go，viz/jobs/admin.go、service.go、overview.go，vizapi/jobs.go及相邻测试；登记docs/contracts/http-api.md。

**Interfaces:** JobGroupMetadata/CondorJobGroups/SlurmJobGroups见Spec；Raw["scheduler_groups"]使用同一typed值。jobs.GroupDistribution结构字段/id见Spec。JSON命名固定，前端Task2以此消费。在当前设计中新增GroupMetadataFromRow(row map[string]any) scheduler.JobGroupMetadata供聚合与live共用；空元数据返回零值，不从旧HepRealGroup猜调度器。

- [ ] Step 1: 写可失败测试，至少复现以下断言，连同正常身份/时间构造真实HTTP/CLI fixture。先运行go test看到失败（新增字段未实现可先用序列化map断言避免只看到编译错），把日志保存task-1-red.log。

```go
// 普通Condor AcctGroup不应丢，也不能覆盖旧HepRealGroup。
j := mapCondorClassad(map[string]any{"clusterid":float64(1),"procid":float64(0),"hepjob_realgroup":"physics","acctgroup":"BES.physics.default"}, "schedd")
encoded,_ := json.Marshal(j.Raw)
var got map[string]any
_ = json.Unmarshal(encoded,&got)
if got["scheduler_groups"] == nil { t.Fatal("missing explicit source groups") }
if got["HepJob_RealGroup"] != "physics" { t.Fatal("legacy group changed") }
```

Slurmfixture用account=gpupwa/group_name=physics/group_id=290；生产620004是PENDING，另造RUNNING fixture时明确标为合成状态。GID0必须为pointer非nil；null/缺失/负数/小数/bool/字符串非法不变成0。普通/admin RESTD/CLI数据路由都覆盖；仅改fixture期望以容纳新增字段，不放松旧字段断言。

- [ ] Step 2: 实现共享metadata helper与两类mapper透传。Condor普通/admin RESTD projection增加AcctGroup，CLI复用mapper；不增加AccountingGroup。scheduler.AdminJob/joblens.AdminJob/adminScopedJob/adminJobRow传递metadata。保持原字段，排除授权与筛选改变。

```go
// 两条mapper使用同一helper，而非复制fallback逻辑。
groups := CondorJobGroups(classad)
raw["scheduler_groups"] = groups
// Slurm对应SlurmJobGroups，指针GID与group_name/account分离。
```

- [ ] Step 3: 在AllJobs之上新增group_dimensions，OverviewService使用解析的rc.Type保证空队列亦返回对应维度。BuildOverview原签名和旧ByGroup语义保留；新增helper可以单独负责新维度。RUNNING-only Top20/covered/missing/other按Spec计数；default选择看整张授权快照。live行新增同metadata，Group字段旧值不动。

```text
24个单作业AcctGroup + 1个缺失RUNNING => total25/covered24/items20/other4/missing1。
RealGroup某行有值、另行无值但AcctGroup有值 => RealGroup默认且缺行保持missing，不跨字段补。
Slurm有account但group_name全缺 => 默认Unix组名空，account在另一维显示。
```

- [ ] Step 4: 增补服务self/admin-all/admin-proxy及API序列化用例，含partial和旧RealGroup筛选/Slurm not_applicable保持不变。更新契约，写明旧兼容字段与新增语义、三集群样本边界。
- [ ] Step 5: 运行gofmt（仅改过的Go文件）、go test ./internal/scheduler ./internal/viz/jobs ./internal/vizapi、go vet ./...、go test -race -short ./...、go build -o专属scratch路径 ./cmd/joblens。日志分别保存，外部tests跳过不算live。自审diff、报告task-1-report.md列红绿证据/改动/准确wire示例/未验证边界，禁止提交。

### Task 2: 前端明确维度、JobList入口与面板查询接缝

**Files:** frontend/src/api/types.ts（及必要导出）、overview/groupDimensions.ts与tests、overview/index.vue、components/OverviewPanelHost.vue、JobsTablePanel.vue、jobsTableRows.ts、panelDispatch.ts、composables/defaultOverviewDashboard.ts、useClusterOverview.ts与必要queryPlanner.ts及相邻测试；新增e2e/group-dimensions.spec.ts。

**Interfaces:** Task1固定JSONscheduler_groups、scheduler_type/default_group_dimension/group_dimensions，见Spec。GroupDimensionId五个值固定；默认与枚举来自响应。表格/分布/标题共用一个selected维度，切换为纯本地计算不重新拉取。

- [ ] Step 1: 先写单测RED，示例用真实新wire形态验证，保存task-2-red.log。具体断言：INK默认AcctGroup完整值，双字段Condor选RealGroup且不逐行补，Slurm默认physics、切account显示gpupwa/GID显示290、GID0显示0，缺字段显示—而不是另一维。旧响应明确legacy，切簇不保留旧选择。

```ts
expect(groupCell({ scheduler: 'slurm', slurm_account: 'gpupwa', slurm_group_name: 'physics', slurm_group_id: 290 }, 'slurm_unix_group')).toBe('physics')
expect(groupCell({ scheduler: 'slurm', slurm_account: 'gpupwa' }, 'slurm_unix_group')).toBe('—')
expect(groupCell({ scheduler: 'slurm', slurm_group_id: 0 }, 'slurm_unix_gid')).toBe('0')
```

- [ ] Step 2: 实现类型与纯维度helpers、页面selected state/cluster重置。OverviewPanelHost使用ChartCard actions提供维度选择和jobs列表入口typed emit，页面导航持有router；面板类型/输出决定能力，不硬编码panel.id。新维度分布使用items，显示source/other_count/missing_count；全缺与无RUNNING文案区分。表格列标题与值保持所选语义一致，不依赖live截断行推断默认。新增控件使用项目tokens/Element Plus，按Spec可访问与移动约束。
- [ ] Step 3: 将TS specs/keys从默认面板配置推导，不手工再列一份六面板ID；纯queryPlanner对collector/groupBy去重，输出metric binding，buildTsPanels按planner绑定。固定现有4请求、host规划、时窗/轮询/epoch/owner/cancel等行为不变；改变grid/title不影响请求。用合成新增同源指标面板测试共享请求、不用同步修改第二份列表。

```ts
const clonedPanels = [...panels, { ...cpuPanel, id: 'extra-cpu', metric: { collector: 'cpumem', output: 'new_metric' } }]
expect(planTimeseriesRequests(clonedPanels).requests).toHaveLength(4)
// 新binding存在，并且沿用cpumem|none，null不补0。
```

- [ ] Step 4: 浏览器测试新响应选择、计数文案、按钮首个query_jobs cluster、桌面/390px及320px不溢出、键盘选维；mock网络层仅测消费，标清不冒充真实上游。用普通playwright配置独立mock所有API/认证，避免依赖已清理的旧18933 harness。保留已有回归fixture的兼容路径和断言；不放松无关测试。
- [ ] Step 5: npm run test:unit、npm run build、npx playwright test e2e/group-dimensions.spec.ts，保存输出/截图；报告task-2-report.md列实际红绿结果、planner接缝、UI/导航证据和限制，不提交。

### Task 3: 独立全量评审、跨层浏览器验收及问题修复

**Files:** 读取前两任务全diff，必要新增focused测试与修复，验收报告保存在专属scratch；不重构无关代码。

**Interfaces:** 当前未提交改动是唯一交付，不能拿空的HEAD diff当评审包；必须包含untracked新文件。reviewer是fresh general指定模型，规格和质量分别给出结论；未通过的重要问题交原implementer修复并scoped复审。

- [ ] Step 1: 生成含tracked和untracked的全patch/文件清单与任务报告，fresh reviewer只读核对Spec每项+质量，给file:line/严重性/验证证据，禁止自行修码或派发。
- [ ] Step 2: 对真实缺陷写RED、交子代理最小修复、GREEN后定向复审。全量报告必须诚实区分可运行fixture/只读现场证据/未运行live。主会话独立重跑go vet ./...、go test -race -short ./...、build，前端unit/build和新浏览器测试；命令输出作为终验依据。
- [ ] Step 3: 主会话检查main仍88bf319clean、功能工作区只有本轮有界改动，无stage/commit/push/deploy，检查backend授权与筛选不变；必要单job现场只读验证由控制器决定，不追加Condor发现查询。不清理未提交工作树/证据，汇报路径、测试数及未覆盖边界。
