/**
 * Task 2 — 组维度前端消费 e2e（Vite dev 隔离端口，复用 playwright 默认配置的
 * E2E_PORT；本规格完全 mock 网络层，绝不触达任何真实上游/生产后端）。
 *
 * 覆盖（brief Step 4）：
 * - 新响应维度选择：默认取后端 default_group_dimension；切换为纯客户端 viewstate
 *   （不产生任何新 API 请求）；表格列标题与值、分布卡标题共用同一所选维度；
 *   Slurm 组名缺失显示 — 不回退 account/GID；GID 0 显示 '0'；
 * - 计数文案：无 RUNNING 与有 RUNNING 全缺所选字段文案不同；来源/Top20 外/缺字段说明可见；
 * - 「在作业列表中查看」：jobs 卡 action 区入口，点击后首个 query_job 即带当前 cluster
 *   （含空表集群）；不新增 RUNNING 等参数；
 * - 旧响应（无新键）：表格列标「组（旧版兼容）」、分布标题标旧版兼容、无维度选择器、
 *   组值仅来自旧 group 字段；
 * - 切簇重置：A→B→A 维度选择不残留（生效维度回到各簇后端 default）；
 * - 键盘选维：combobox 键盘可操作且有焦点；
 * - 桌面 / 390px / 320px 无页面水平溢出；
 * - 异常元数据（group_dimensions 非空但全部 id 非法）：分布卡真实可见
 *   「组维度元数据不可用」（final-fix I-1：props 已算出但 truthy distribution
 *   门吞掉文案的渲染级缺口）、无假空坐标轴、表格不静默回退旧 group
 *   （组列整列 —，表头显式不可用标注）。
 *
 * 边界：本规格只测前端对 mock 响应的消费语义，不冒充真实上游验收（mock 数据形态
 * 与 Task1 后端 wire 契约同源，见 e2e/fixtures/cluster-overview/mockApi.ts）。
 */
import { expect, test, type Page } from '@playwright/test'

import { OverviewApiHub, liveRow, overviewFixture, trackConsole, waitOverviewLoaded } from './fixtures/cluster-overview/mockApi'

const SCREENSHOT_DIR = '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots'

test.use({ timezoneId: 'Asia/Shanghai' })

interface AuthUser { username: string; is_admin: boolean }

function mockAuth(page: Page, user: AuthUser = { username: 'alice', is_admin: false }): void {
  void page.route('**/joblens/auth/**', (route) => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/mode')) return route.fulfill({ json: { auth_mode: 'dev' } })
    if (path.endsWith('/me')) {
      return route.fulfill({ json: {
        username: user.username,
        groups: ['group-a'],
        is_admin: user.is_admin,
        identity: user.is_admin ? ['admin', 'user'] : ['user'],
        permissions: user.is_admin ? ['joblens:admin', 'joblens:read', 'joblens:user'] : ['joblens:read', 'joblens:user'],
      } })
    }
    return route.fulfill({ json: { csrf_token: 'test' } })
  })
}

/** Slurm 集群组维度 wire（Task1 契约同源：三维 + 恒默认 slurm_unix_group） */
function slurmGroupDimensions(): Array<Record<string, unknown>> {
  return [
    { id: 'slurm_unix_group', label: 'Unix组', source: 'group_name', items: [{ name: 'physics', count: 2 }], total: 3, covered_count: 2, missing_count: 1, other_count: 0 },
    { id: 'slurm_account', label: '计费账户', source: 'account', items: [{ name: 'gpupwa', count: 2 }, { name: 'gpupwa2', count: 1 }], total: 3, covered_count: 3, missing_count: 0, other_count: 0 },
    { id: 'slurm_unix_gid', label: 'Unix组ID', source: 'group_id', items: [{ name: '290', count: 1 }, { name: '0', count: 1 }], total: 3, covered_count: 2, missing_count: 1, other_count: 0 },
  ]
}

/** Slurm live 行：行2 无 group_name/group_id（缺失 → —，不回退）；行3 GID 0 有效 */
function slurmLiveRows(): Array<Record<string, unknown>> {
  return [
    liveRow({
      job_id: '620001', cluster_tag: 'slurm-tag', group: 'gpupwa',
      scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa', slurm_group_name: 'physics', slurm_group_id: 290 },
    }),
    liveRow({
      job_id: '620002', cluster_tag: 'slurm-tag', group: 'gpupwa',
      scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa' },
    }),
    liveRow({
      job_id: '620003', cluster_tag: 'slurm-tag', group: 'gpupwa2',
      scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa2', slurm_group_name: 'physics', slurm_group_id: 0 },
    }),
  ]
}

/** INK 形态 Condor：仅 AcctGroup 有值（默认 condor_acct_group；RealGroup 全缺） */
function condorInkDimensions(): Array<Record<string, unknown>> {
  return [
    { id: 'condor_real_group', label: '实验组', source: 'HepJob_RealGroup', items: [], total: 2, covered_count: 0, missing_count: 2, other_count: 0 },
    { id: 'condor_acct_group', label: '计费组', source: 'AcctGroup', items: [{ name: 'BES.physics.default', count: 1 }, { name: 'cms.prod', count: 1 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
  ]
}

function condorInkLiveRows(): Array<Record<string, unknown>> {
  return [
    liveRow({
      job_id: '73992885.0', cluster_tag: 'ink-tag', group: '',
      scheduler_groups: { scheduler: 'condor', condor_acct_group: 'BES.physics.default' },
    }),
    liveRow({
      job_id: '73992886.0', cluster_tag: 'ink-tag', group: '',
      scheduler_groups: { scheduler: 'condor', condor_acct_group: 'cms.prod' },
    }),
  ]
}

/** 双字段 Condor（G9 专用）：两维均有 items 且 label+source 长（AcctGroup/HepJob_RealGroup），
 * 供布局断言在「长标题 + 有图」场景下验证不挤压；不影响 condor-ink 的全缺语义 */
function condorLongDimensions(): Array<Record<string, unknown>> {
  return [
    { id: 'condor_real_group', label: '实验组', source: 'HepJob_RealGroup', items: [{ name: 'physics', count: 2 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
    { id: 'condor_acct_group', label: '计费组', source: 'AcctGroup', items: [{ name: 'BES.physics.default', count: 1 }, { name: 'cms.prod', count: 1 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
  ]
}

function condorLongLiveRows(): Array<Record<string, unknown>> {
  return [
    liveRow({
      job_id: '755001.0', cluster_tag: 'long-tag', group: 'physics',
      scheduler_groups: { scheduler: 'condor', condor_real_group: 'physics', condor_acct_group: 'BES.physics.default' },
    }),
    liveRow({
      job_id: '755002.0', cluster_tag: 'long-tag', group: 'physics',
      scheduler_groups: { scheduler: 'condor', condor_real_group: 'physics', condor_acct_group: 'cms.prod' },
    }),
  ]
}

/** 异常元数据形态（G10 专用，fix1 F2/终验 I-1）：group_dimensions 非空但全部 id 非法
 * （违约响应形态：交付后端不会发出，前端防御分支必须显式可见）。items 保留非空，
 * 证明不可选维度的数据不会被偷偷渲染。 */
function invalidMetaDimensions(): Array<Record<string, unknown>> {
  return [
    { id: 'unsupported_dimension', label: 'Unix组', source: 'group_name', items: [{ name: 'physics', count: 1 }], total: 2, covered_count: 1, missing_count: 1, other_count: 0 },
    { id: 'unsupported_account', label: '计费账户', source: 'account', items: [{ name: 'gpupwa', count: 2 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
  ]
}

/** G10 live 行：旧 group 字段非空（physics/chem）+ scheduler_groups 数据齐全——
 * 证明表格不静默回退旧 group、也不跨语义猜测（无可用维度 → 组列整列 —） */
function invalidMetaLiveRows(): Array<Record<string, unknown>> {
  return [
    liveRow({
      job_id: '620101.0', cluster_tag: 'invalid-tag', group: 'physics',
      scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa', slurm_group_name: 'physics', slurm_group_id: 290 },
    }),
    liveRow({
      job_id: '620102.0', cluster_tag: 'invalid-tag', group: 'chem',
      scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa2' },
    }),
  ]
}

function dimensionHub(): OverviewApiHub {
  const hub = new OverviewApiHub({
    clusters: [
      { name: 'slurm-one', display_name: 'Slurm One', type: 'slurm', tags: [] },
      { name: 'condor-ink', display_name: 'Ink Condor', type: 'condor', tags: [] },
      { name: 'empty-cluster', display_name: 'Empty Cluster', type: 'slurm', tags: [] },
      { name: 'legacy-cluster', display_name: 'Legacy Cluster', type: 'condor', tags: [] },
      { name: 'invalid-meta-cluster', display_name: 'Invalid Meta Cluster', type: 'slurm', tags: [] },
    ],
    overviewByCluster: {
      'slurm-one': overviewFixture({
        cluster: 'slurm-one', total: 3,
        stats: { running: 3 },
        schedulerType: 'slurm',
        defaultGroupDimension: 'slurm_unix_group',
        groupDimensions: slurmGroupDimensions(),
      }),
      'condor-ink': overviewFixture({
        cluster: 'condor-ink', total: 2,
        stats: { running: 2 },
        schedulerType: 'condor',
        defaultGroupDimension: 'condor_acct_group',
        groupDimensions: condorInkDimensions(),
      }),
      'condor-long': overviewFixture({
        cluster: 'condor-long', total: 2,
        stats: { running: 2 },
        schedulerType: 'condor',
        defaultGroupDimension: 'condor_acct_group',
        groupDimensions: condorLongDimensions(),
      }),
      'empty-cluster': overviewFixture({
        cluster: 'empty-cluster', total: 0,
        stats: { running: 0 },
        schedulerType: 'slurm',
        defaultGroupDimension: 'slurm_unix_group',
        groupDimensions: [
          { id: 'slurm_unix_group', label: 'Unix组', source: 'group_name', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 },
          { id: 'slurm_account', label: '计费账户', source: 'account', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 },
          { id: 'slurm_unix_gid', label: 'Unix组ID', source: 'group_id', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 },
        ],
      }),
      // 旧后端响应形态：无 scheduler_type/default_group_dimension/group_dimensions 新键
      'legacy-cluster': overviewFixture({ cluster: 'legacy-cluster', total: 2, stats: { running: 2 }, byGroup: [{ name: 'physics', count: 2 }] }),
      // 异常元数据：dims 非空但全部 id 非法（default 亦不在集合内）→ 无任何可用维度
      'invalid-meta-cluster': overviewFixture({
        cluster: 'invalid-meta-cluster', total: 2,
        stats: { running: 2 },
        schedulerType: 'slurm',
        defaultGroupDimension: 'slurm_unix_group',
        groupDimensions: invalidMetaDimensions(),
      }),
    },
    liveByCluster: {
      'slurm-one': slurmLiveRows(),
      'condor-ink': condorInkLiveRows(),
      'condor-long': condorLongLiveRows(),
      'empty-cluster': [],
      'legacy-cluster': [liveRow({ job_id: '100.0', cluster_tag: 'legacy-tag', group: 'physics' })],
      'invalid-meta-cluster': invalidMetaLiveRows(),
    },
    queryJobByCluster: Object.fromEntries(
      ['slurm-one', 'condor-ink', 'condor-long', 'empty-cluster', 'legacy-cluster', 'invalid-meta-cluster'].map((cluster) => [cluster, {
        joblist: [], total: 0,
        stats: { total: 0, running: 0, idle: 0, holding: 0, completed: 0, other: 0 },
        partial: false,
      }]),
    ),
  })
  return hub
}

const distPanel = (page: Page) => page.locator('[data-panel-id="dist_group"]')
const jobsPanel = (page: Page) => page.locator('[data-panel-id="jobs_table"]')
/** 维度选择触发器（EP 新版 select：选中标签渲染在 selection span，input.value 恒空） */
const dimensionSelectBox = (page: Page) => distPanel(page).locator('.dimension-select')
const dimensionSelect = (page: Page) => page.getByRole('combobox', { name: '组维度选择' })

async function assertNoApiLeak(track: { requestFailed: Array<{ url: string }> }): Promise<void> {
  // 全部 /joblens/api 请求必须被本地 mock 层应答；任何漏网到代理/真实后端的 API 请求都会 requestfailed。
  // （静态脚本如 dev 下缺注入的 runtime-config.js 与 API 无关，不在本检查范围）
  const leaked = track.requestFailed.filter((r) => r.url.includes('/joblens/api/'))
  expect(leaked, `漏给真实后端的 API 请求: ${JSON.stringify(leaked)}`).toEqual([])
}

async function assertNoHorizontalOverflow(page: Page): Promise<void> {
  const overflow = await page.evaluate(() =>
    document.documentElement.scrollWidth - document.documentElement.clientWidth)
  expect(overflow, '页面出现水平溢出').toBeLessThanOrEqual(0)
}

test('G1 新响应维度选择：默认后端default、切维纯viewstate不发请求、表格/标题/值共用所选维度', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.goto('/joblens/overview?cluster=slurm-one')
  await waitOverviewLoaded(page)

  // 默认维度 = 后端 default_group_dimension（不从 live 截断行推断）
  await expect(dimensionSelectBox(page)).toBeVisible()
  await expect(dimensionSelectBox(page)).toContainText('Unix组（group_name）')
  // 分布卡标题共用所选维度（label + 源字段）
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · Unix组（group_name）')
  // 计数说明：来源字段 + Top20 外 + 缺字段
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('来源字段 group_name')
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('缺字段 1 个')
  // 表格列标题与值共用同一维度：physics / —（缺组名不回退 account）/ physics
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: 'Unix组' })).toBeVisible()
  const groupCells = jobsPanel(page).locator('.el-table__body td:nth-child(4)')
  await expect(groupCells).toHaveText(['physics', '—', 'physics'])

  // 切到计费账户：纯 viewstate，0 个新 API 请求
  const overviewCallsBefore = hub.ofEndpoint('cluster_overview').length
  const tsCallsBefore = hub.ofEndpoint('cluster_timeseries').length
  const liveCallsBefore = hub.ofEndpoint('running_jobs_live').length
  await dimensionSelectBox(page).click()
  await page.getByRole('option', { name: '计费账户（account）' }).click()
  await expect(dimensionSelectBox(page)).toContainText('计费账户（account）')
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · 计费账户（account）')
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: '计费账户' })).toBeVisible()
  await expect(groupCells).toHaveText(['gpupwa', 'gpupwa', 'gpupwa2'])
  expect(hub.ofEndpoint('cluster_overview').length).toBe(overviewCallsBefore)
  expect(hub.ofEndpoint('cluster_timeseries').length).toBe(tsCallsBefore)
  expect(hub.ofEndpoint('running_jobs_live').length).toBe(liveCallsBefore)

  // 切到 GID 维度：290 / — / 0（GID 0 是有效桶，缺失显示 — 不折叠）
  await dimensionSelectBox(page).click()
  await page.getByRole('option', { name: 'Unix组ID（group_id）' }).click()
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: 'Unix组ID' })).toBeVisible()
  await expect(groupCells).toHaveText(['290', '—', '0'])

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G2 计数文案：有RUNNING全缺所选字段与无RUNNING作业使用不同文案（含空集群与计数说明）', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  // INK 形态：切到实验组（整快照默认之外），有 2 个 RUNNING 但全部缺 RealGroup
  await page.goto('/joblens/overview?cluster=condor-ink')
  await waitOverviewLoaded(page)
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · 计费组（AcctGroup）')
  await dimensionSelectBox(page).click()
  await page.getByRole('option', { name: '实验组（HepJob_RealGroup）' }).click()
  await expect(distPanel(page)).toContainText('运行中作业均未携带该维度字段')

  // fix1 P1：全缺维度仍保留计数说明（来源字段/Top20 外/缺字段精确计数），且不渲染假空坐标轴
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('来源字段 HepJob_RealGroup')
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('Top20 之外 0 个')
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('缺字段 2 个')
  await expect(distPanel(page).locator('canvas')).toHaveCount(0)

  // 空集群：无 RUNNING 作业 → 不同文案；fix1 P1：空队列计数说明（含 0）也在可见 DOM
  await page.goto('/joblens/overview?cluster=empty-cluster')
  await waitOverviewLoaded(page)
  await expect(distPanel(page)).toContainText('暂无运行中作业')
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('来源字段 group_name')
  await expect(distPanel(page).locator('.distribution-notes')).toContainText('缺字段 0 个')
  await expect(distPanel(page).locator('canvas')).toHaveCount(0)

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G8 fix1 P2/⚠a11y：320px 组卡标题与所选维度全文可读（无 ellipsis 截断）、焦点环深色≥3:1、选择器窄屏44px、桌面与其他卡片默认布局不变', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  // 320px：标题与选中维度全文可读（按实际渲染尺寸断言，textContent 正确不代表可读）
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/joblens/overview?cluster=slurm-one')
  await waitOverviewLoaded(page)

  const groupTitle = distPanel(page).locator('.chart-card-title')
  const titleMetrics = await groupTitle.evaluate((el) => ({
    text: el.textContent ?? '',
    clientWidth: el.clientWidth,
    scrollWidth: el.scrollWidth,
    whiteSpace: getComputedStyle(el).whiteSpace,
  }))
  expect(titleMetrics.text).toContain('组分布 Top20 · Unix组（group_name）')
  expect(titleMetrics.scrollWidth, `标题被 ellipsis 截断（scrollWidth ${titleMetrics.scrollWidth} > clientWidth ${titleMetrics.clientWidth}）`)
    .toBeLessThanOrEqual(titleMetrics.clientWidth + 1)

  // 选中维度全文可读：EP 把选中标签渲染在 .el-select__placeholder（width:100% + ellipsis），
  // 按该文本载体断言无截断
  const selectedMetrics = await distPanel(page).locator('.el-select__placeholder').evaluate((el) => ({
    text: el.textContent ?? '',
    clientWidth: el.clientWidth,
    scrollWidth: el.scrollWidth,
  }))
  expect(selectedMetrics.text).toContain('Unix组（group_name）')
  expect(selectedMetrics.scrollWidth, `所选维度标签被截断`).toBeLessThanOrEqual(selectedMetrics.clientWidth + 1)

  // 窄屏选择器触达：wrapper min-height 44px（Spec「争取」项的落地值）
  const wrapperMinHeight = await distPanel(page).locator('.el-select__wrapper').evaluate((el) => getComputedStyle(el).minHeight)
  expect(parseFloat(wrapperMinHeight)).toBeGreaterThanOrEqual(44)

  // 焦点环用深色 token（--primary-color-dark #337ecc，对白底 ≥3:1），非默认亮蓝
  await dimensionSelect(page).focus()
  const wrapper = distPanel(page).locator('.el-select__wrapper')
  await expect(wrapper, '聚焦后 wrapper 应进入 is-focused 态').toHaveClass(/is-focused/, { timeout: 5000 })
  // fix2 M2：box-shadow 有 0.3s 过渡——expect.poll 轮询 computed 值直至目标色（替代固定 400ms sleep）
  await expect
    .poll(() => wrapper.evaluate((el) => getComputedStyle(el).boxShadow), { timeout: 5000 })
    .toContain('51, 126, 204')

  await assertNoHorizontalOverflow(page)

  // 默认布局不变的具体回归：320px 下其他卡片（dist_host，未开 responsive）标题仍是单行 ellipsis
  const hostTitle = page.locator('[data-panel-id="dist_host"] .chart-card-title')
  const hostMetrics = await hostTitle.evaluate((el) => ({
    whiteSpace: getComputedStyle(el).whiteSpace,
    overflowX: getComputedStyle(el).textOverflow,
  }))
  expect(hostMetrics.whiteSpace).toBe('nowrap')
  expect(hostMetrics.overflowX).toBe('ellipsis')

  // 桌面（卡片宽裕）：组卡标题保持既有单行 nowrap 布局（opt-in 自适应仅在窄卡生效）
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.waitForTimeout(300)
  const desktopTitleWs = await groupTitle.evaluate((el) => getComputedStyle(el).whiteSpace)
  expect(desktopTitleWs).toBe('nowrap')
  await assertNoHorizontalOverflow(page)

  // fix1 截图（不覆盖既有 task2-* 截图）
  await page.screenshot({ path: '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots/task2-fix1-desktop-1280.png', fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.waitForTimeout(300)
  await page.screenshot({ path: '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots/task2-fix1-mobile-390.png', fullPage: true })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.waitForTimeout(300)
  await page.screenshot({ path: '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots/task2-fix1-mobile-320.png', fullPage: true })

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G3 作业列表入口：jobs卡action区按钮点击后路由带cluster、首个query_job即该cluster（空表集群同样可用）', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.goto('/joblens/overview?cluster=slurm-one')
  await waitOverviewLoaded(page)
  const entryButton = jobsPanel(page).getByRole('button', { name: '在作业列表中查看' })
  await expect(entryButton).toBeEnabled()
  await entryButton.click()

  await expect(page).toHaveURL(/\/joblens\?cluster=slurm-one$/)
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(0)
  expect(hub.ofEndpoint('query_job')[0]!.params.cluster_name).toBe('slurm-one')
  // 不新增 RUNNING 之类参数（首个 query_job 不带 status 等筛选参数）
  expect(hub.ofEndpoint('query_job')[0]!.params.status).toBeUndefined()
  expect(hub.ofEndpoint('query_job')[0]!.params.job_id).toBeUndefined()

  // 空表集群（live rows=[]）入口同样可用
  await page.goto('/joblens/overview?cluster=empty-cluster')
  await waitOverviewLoaded(page)
  await jobsPanel(page).getByRole('button', { name: '在作业列表中查看' }).click()
  await expect(page).toHaveURL(/\/joblens\?cluster=empty-cluster$/)
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(1)
  expect(hub.ofEndpoint('query_job').slice(-1)[0]!.params.cluster_name).toBe('empty-cluster')

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G4 旧响应：无新键时列标「组（旧版兼容）」、分布标题旧版兼容、无维度选择器、值仅来自旧group字段', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.goto('/joblens/overview?cluster=legacy-cluster')
  await waitOverviewLoaded(page)

  // 维度选择器不出现（不伪称新维度）
  await expect(dimensionSelect(page)).toHaveCount(0)
  // 分布标题标注旧版兼容；无计数说明（不是新维度语义）
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20（旧版兼容）')
  await expect(distPanel(page).locator('.distribution-notes')).toHaveCount(0)
  // 表格列标明确 legacy，值来自旧 group 字段
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: '组（旧版兼容）' })).toBeVisible()
  await expect(jobsPanel(page).locator('.el-table__body td:nth-child(4)')).toHaveText(['physics'])

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G5 切簇重置：A→B→A 维度选择不残留，生效维度回到各簇后端default（请求防护沿用既有epoch语义）', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  // A（condor-ink，default=计费组）：用户切到 实验组
  await page.goto('/joblens/overview?cluster=condor-ink')
  await waitOverviewLoaded(page)
  await dimensionSelectBox(page).click()
  await page.getByRole('option', { name: '实验组（HepJob_RealGroup）' }).click()
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · 实验组（HepJob_RealGroup）')

  // 切到 B（slurm-one）：选择不残留，回到 B 的 default（Unix组）
  await page.locator('.cluster-select').click()
  await page.getByRole('option', { name: 'Slurm One', exact: true }).click()
  await waitOverviewLoaded(page)
  await expect(dimensionSelectBox(page)).toContainText('Unix组（group_name）')
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · Unix组（group_name）')

  // B 上再选 GID，然后回 A：旧选择（GID 与更早的实验组）都不残留，回到 A 的 default（计费组）
  await dimensionSelectBox(page).click()
  await page.getByRole('option', { name: 'Unix组ID（group_id）' }).click()
  await expect(dimensionSelectBox(page)).toContainText('Unix组ID（group_id）')
  await page.locator('.cluster-select').click()
  await page.getByRole('option', { name: 'Ink Condor', exact: true }).click()
  await waitOverviewLoaded(page)
  await expect(dimensionSelectBox(page)).toContainText('计费组（AcctGroup）')
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · 计费组（AcctGroup）')

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G6 键盘选维：combobox 可聚焦键盘操作，焦点可见且选维生效', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.goto('/joblens/overview?cluster=slurm-one')
  await waitOverviewLoaded(page)

  const select = dimensionSelect(page)
  await select.focus()
  const focusedIsCombobox = await page.evaluate(() =>
    (document.activeElement as HTMLElement | null)?.getAttribute('role') === 'combobox'
    || document.activeElement?.tagName === 'INPUT')
  expect(focusedIsCombobox, '焦点未落在维度选择器').toBe(true)

  // ArrowDown 打开下拉（高亮当前项）→ ArrowDown 到下一项 → Enter 选中
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('Enter')
  await expect(dimensionSelectBox(page)).toContainText('计费账户（account）')
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: '计费账户' })).toBeVisible()

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G9 fix2 F5：组卡图表与说明行不重叠（cold320 与 1280→390→320 resize settled）、plot≥200px、桌面名义带宽与其他卡保持', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  /** 组卡标题全文可读（渲染尺寸断言，非 textContent） */
  async function assertTitleReadable(): Promise<void> {
    const metrics = await distPanel(page).locator('.chart-card-title').evaluate((el) => ({
      clientWidth: el.clientWidth,
      scrollWidth: el.scrollWidth,
    }))
    expect(metrics.scrollWidth, `标题被截断（scrollWidth ${metrics.scrollWidth} > clientWidth ${metrics.clientWidth}）`)
      .toBeLessThanOrEqual(metrics.clientWidth + 1)
  }

  /**
   * 实际 bounds 断言（fix2 F5）：先等真实 resize settled（连续两次几何签名一致，
   * 非固定 sleep），再断言 canvas.bottom ≤ notes.top（1px 容差，不重叠）、
   * canvas 宽不超图表容器、plot ≥200px 可读下限、说明行完整位于卡片内。
   */
  async function assertPlotLayout(viewportLabel: string): Promise<void> {
    const canvas = distPanel(page).locator('canvas')
    await expect(canvas).toBeVisible()
    let last = ''
    await expect.poll(async () => {
      const cb = await canvas.boundingBox()
      const sig = cb ? `${Math.round(cb.x)},${Math.round(cb.y)},${Math.round(cb.width)},${Math.round(cb.height)}` : 'none'
      const settled = sig !== 'none' && sig === last
      last = sig
      return settled ? 'settled' : 'moving'
    }, { timeout: 15_000 }).toBe('settled')

    const cb = await canvas.boundingBox()
    const notes = distPanel(page).locator('.distribution-notes')
    await expect(notes).toBeVisible()
    const nb = await notes.boundingBox()
    const chartBox = await distPanel(page).locator('.distribution-chart').boundingBox()
    const section = await distPanel(page).boundingBox()
    expect(cb, 'canvas bounds').toBeTruthy()
    expect(nb, 'notes bounds').toBeTruthy()
    expect(chartBox, 'chart 容器 bounds').toBeTruthy()
    expect(section, '卡片 bounds').toBeTruthy()
    expect(cb!.height, `${viewportLabel}: plot 可读下限 200px`).toBeGreaterThanOrEqual(200)
    expect(cb!.y + cb!.height, `${viewportLabel}: canvas 底 ${(cb!.y + cb!.height).toFixed(1)} 不得覆盖说明行顶 ${nb!.y.toFixed(1)}`)
      .toBeLessThanOrEqual(nb!.y + 1)
    expect(cb!.width, `${viewportLabel}: canvas 宽不得超出图表容器宽 ${chartBox!.width.toFixed(1)}`)
      .toBeLessThanOrEqual(chartBox!.width + 1)
    expect(nb!.y + nb!.height, `${viewportLabel}: 说明行不得被卡片底边裁切`)
      .toBeLessThanOrEqual(section!.y + section!.height + 1)
  }

  // 冷启动 320（viewport 先于 goto）：长 label（计费组（AcctGroup）），两维均有图
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/joblens/overview?cluster=condor-long')
  await waitOverviewLoaded(page)
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · 计费组（AcctGroup）')
  await assertTitleReadable()
  await assertPlotLayout('320 cold 计费组')

  // 切到更长 source label（实验组（HepJob_RealGroup））：标题+说明+plot 同样不挤压
  await dimensionSelectBox(page).click()
  await page.getByRole('option', { name: '实验组（HepJob_RealGroup）' }).click()
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20 · 实验组（HepJob_RealGroup）')
  await assertTitleReadable()
  await assertPlotLayout('320 cold 实验组')

  // 1280：桌面名义带宽保持（组卡/主机卡 section 均为固定 320px）、标题单行 nowrap（默认布局不变）
  await page.setViewportSize({ width: 1280, height: 800 })
  await assertPlotLayout('1280 resize')
  const groupSection = await distPanel(page).boundingBox()
  const hostSection = await page.locator('[data-panel-id="dist_host"]').boundingBox()
  // 桌面名义带宽 320px（±1px 子像素容差：自适应高度在内容放得下时回落到名义带宽）
  expect(Math.abs(groupSection!.height - 320), `桌面组卡名义带宽 320px（实测 ${groupSection!.height}）`).toBeLessThanOrEqual(1)
  expect(Math.abs(hostSection!.height - 320), '桌面主机卡带宽 320px 不受影响').toBeLessThanOrEqual(1)
  const desktopTitleWs = await distPanel(page).locator('.chart-card-title').evaluate((el) => getComputedStyle(el).whiteSpace)
  expect(desktopTitleWs).toBe('nowrap')

  // resize 路径：1280→390→320，各自 settled 后实际 bounds 不重叠
  await page.setViewportSize({ width: 390, height: 844 })
  await assertPlotLayout('390 resize')
  await page.setViewportSize({ width: 320, height: 568 })
  await assertTitleReadable()
  await assertPlotLayout('320 resize')

  // fix2 截图（不覆盖既有 task2-*/task2-fix1-*）
  await page.screenshot({ path: '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots/task2-fix2-mobile-320.png', fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.waitForTimeout(100)
  await page.screenshot({ path: '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots/task2-fix2-mobile-390.png', fullPage: true })
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.waitForTimeout(100)
  await page.screenshot({ path: '/tmp/opencode/joblens-scheduler-groups-scratch/screenshots/task2-fix2-desktop-1280.png', fullPage: true })

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G7 响应式：桌面/390px/320px 无页面水平溢出（表格自身滚动除外）', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/joblens/overview?cluster=slurm-one')
  await waitOverviewLoaded(page)
  await expect(dimensionSelect(page)).toBeVisible()
  await assertNoHorizontalOverflow(page)
  await page.screenshot({ path: `${SCREENSHOT_DIR}/task2-desktop-1280.png`, fullPage: true })

  await page.setViewportSize({ width: 390, height: 844 })
  await page.waitForTimeout(300)
  await assertNoHorizontalOverflow(page)
  await expect(dimensionSelect(page)).toBeVisible()
  await page.screenshot({ path: `${SCREENSHOT_DIR}/task2-mobile-390.png`, fullPage: true })

  await page.setViewportSize({ width: 320, height: 568 })
  await page.waitForTimeout(300)
  await assertNoHorizontalOverflow(page)
  await expect(dimensionSelect(page)).toBeVisible()
  await page.screenshot({ path: `${SCREENSHOT_DIR}/task2-mobile-320.png`, fullPage: true })

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})

test('G10 final-fix I-1：异常元数据（全维度id非法）分布卡可见「组维度元数据不可用」、无假轴；表格不静默回退旧group（显式不可用标注 + 组列全—）', async ({ page }) => {
  const hub = dimensionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.goto('/joblens/overview?cluster=invalid-meta-cluster')
  await waitOverviewLoaded(page)

  // 分布卡：不可用文案真实可见（I-1 缺口：此前 props 已算出 emptyText，但 truthy
  // distribution 门使 null 落入裸骨架——用户只见标题下的空白盒）
  const unavailableText = distPanel(page).locator('.distribution-empty-text')
  await expect(unavailableText).toBeVisible()
  await expect(unavailableText).toHaveText('组维度元数据不可用')
  await expect(distPanel(page)).toContainText('组维度元数据不可用')

  // 标题保持基名：不伪称某个新维度（无 · label（source）后缀），也不伪称 legacy
  await expect(distPanel(page).locator('.chart-card-title')).toHaveText('组分布 Top20')

  // 无假空坐标轴：异常元数据不渲染 canvas（也不渲染不可选维度的 items 数据）
  await expect(distPanel(page).locator('canvas')).toHaveCount(0)

  // 无维度选择器（非法 id 全部被过滤，不产生死选项）
  await expect(dimensionSelect(page)).toHaveCount(0)

  // 表格诚实态：表头显式「组维度元数据不可用」（不标 legacy——响应带新元数据，
  // 不得伪称旧版兼容）；组列整列「—」。行 fixture 的旧 group 值 physics/chem 与
  // scheduler_groups 数据均齐全：若静默回退旧 group 或跨语义猜测，此处即失败
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: '组维度元数据不可用' })).toBeVisible()
  await expect(jobsPanel(page).locator('.el-table__header th', { hasText: '组（旧版兼容）' })).toHaveCount(0)
  await expect(jobsPanel(page).locator('.el-table__body td:nth-child(4)')).toHaveText(['—', '—'])

  expect(track.pageErrors).toEqual([])
  await assertNoApiLeak(track)
})
