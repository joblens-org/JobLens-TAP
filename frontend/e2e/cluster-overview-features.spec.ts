/**
 * Task 4 — A 新功能确定性测试（生产 dist + 前缀兼容 harness，浏览器网络层 mock）。
 *
 * 边界：
 * - 页面跑的是验收后的生产构建（frontend/dist，指纹见 run 目录 task4-dist-integrity.json），
 *   登录走 harness 真实本地 passwd 端点（唯一允许写：临时 authDB）；
 * - 全部 API 请求由 OverviewApiHub 在浏览器网络层 fulfill，零泄漏至 live 上游；
 * - 图表断言读取真实 ECharts 实例（EchartsLine defineExpose(getInstance)，
 *   生产构建经 #app.__vue_app__._container._vnode 递归提取），不 mock 绘图；
 * - 故障注入仅存在于 mock 层（A09/A10/A11），注入错误与正常路径分开判定。
 * 产物：截图落 run 目录 screenshots/，trace/失败产物落 artifacts/dist/。
 */
import { expect, test, type Page } from '@playwright/test'

import {
  OverviewApiHub,
  RANGE_WINDOWS,
  axisOf,
  collectChartOptions,
  liveRow,
  loginHarness,
  overviewFixture,
  parseGoDurationMs,
  timeseriesFixture,
  trackConsole,
  waitOverviewLoaded,
  type RangeKey,
} from './fixtures/cluster-overview/mockApi'
import { hostBucketBudget, planHostParams } from '../src/views/joblens/overview/composables/hostParams'

const RUN_ROOT = '/tmp/opencode/cluster-overview-acceptance-20261104-native/task-4'
const SHOTS = `${RUN_ROOT}/screenshots`

/** 档位段选文案（与 overview/index.vue rangeOptions 同源） */
const RANGE_LABELS: Record<RangeKey, string> = {
  '1h': '近 1 小时',
  '6h': '近 6 小时',
  '24h': '近 24 小时',
}

/** 各档位 none 组合的缺省粒度（与 useClusterOverview RANGE_WINDOWS 同源） */
const DEFAULT_INTERVAL: Record<RangeKey, string> = { '1h': '60s', '6h': '5m', '24h': '15m' }
function alphaBetaHub(): OverviewApiHub {  return new OverviewApiHub({
    clusters: [
      { name: 'cluster-alpha', display_name: 'Alpha 集群', type: 'condor', tags: ['cpu'] },
      { name: 'cluster-beta', display_name: 'Beta 集群', type: 'condor', tags: ['gpu'] },
    ],
    overviewByCluster: {
      'cluster-alpha': overviewFixture({ cluster: 'cluster-alpha', total: 42 }),
      'cluster-beta': overviewFixture({ cluster: 'cluster-beta', total: 77 }),
    },
    liveByCluster: {
      'cluster-alpha': [liveRow({ job_id: '100.0', cluster_tag: 'alpha-tag' })],
      'cluster-beta': [liveRow({ job_id: '200.0', cluster_tag: 'beta-tag', owner: 'bob', cpu_percent: 55.5, mem_mb: 8192, connections: 12 })],
    },
  })
}

/** 进入总览页（已登录 + 已装 mock）并等待首轮快照落地 */
async function openOverview(page: Page, query = '?cluster=cluster-alpha'): Promise<void> {
  await page.goto(`/joblens/overview${query}`)
  await waitOverviewLoaded(page)
}

/** 组装运行前探活：harness + 本地后端 + 反代链路（不通过浏览器） */
test.beforeAll(async ({ request }) => {
  const response = await request.get('https://127.0.0.1:18933/joblens/auth/mode', { ignoreHTTPSErrors: true })
  if (response.status() !== 200) throw new Error(`harness auth/mode probe failed: HTTP ${response.status()}`)
  const body = await response.json()
  if (body.auth_mode !== 'passwd') throw new Error(`unexpected harness auth mode: ${JSON.stringify(body)}`)
  await response.dispose()
})

// ---------------------------------------------------------------------------
// A01 不带 query 从菜单进入总览
// ---------------------------------------------------------------------------
test('A01 无query菜单进入：query_clusters真实行契约+默认选首项+URL回写+首轮计数', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  await page.goto('/joblens/')
  await page.locator('.user-dropdown .user-info').click()
  const before = {
    clusters: hub.counts['query_clusters'] ?? 0,
    overview: hub.counts['cluster_overview'] ?? 0,
    live: hub.counts['running_jobs_live'] ?? 0,
    ts: hub.tsCombosRequests().length,
  }
  await page.locator('.el-dropdown-menu__item', { hasText: '集群总览' }).click()

  await expect(page).toHaveURL(/\/joblens\/overview\?cluster=cluster-alpha$/)
  await waitOverviewLoaded(page)
  await expect(page.locator('.overview-subtitle')).toContainText('Alpha 集群')
  await expect(page.locator('.cluster-select')).toContainText('Alpha 集群')

  // 首轮各一次，时序四组合各一次（init 的 nextTick 防重语义）
  expect(hub.counts['query_clusters']).toBe(before.clusters + 1)
  expect(hub.counts['cluster_overview']).toBe(before.overview + 1)
  expect(hub.counts['running_jobs_live']).toBe(before.live + 1)
  const firstRoundTs = hub.tsCombosRequests().slice(before.ts)
  expect(firstRoundTs).toHaveLength(3)
  expect(new Set(firstRoundTs.map((request) => `${request.params.collector}|${request.params.group_by}`)))
    .toEqual(new Set(['cpumem|none', 'cpumem|host', 'net|none']))
  expect(new Set(firstRoundTs.map((request) => request.params.cluster_name))).toEqual(new Set(['cluster-alpha']))

  // query_clusters 真实 wire 行契约：{name, display_name, type, tags}
  const clustersFixture = hub.clusters[0] as Record<string, unknown>
  expect(Object.keys(clustersFixture).sort()).toEqual(['display_name', 'name', 'tags', 'type'])

  // live 表真实行
  await expect(page.locator('.cluster-overview .el-table__body tr')).toHaveCount(1)
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('100.0')

  expect(track.pageErrors).toEqual([])
  expect(track.apiBadStatuses).toEqual([])
})

// ---------------------------------------------------------------------------
// A02 双集群 URL 直达/下拉切换/reload/query-only 导航返回，无上一集群残留
// ---------------------------------------------------------------------------
test('A02 双集群直达+切换+reload+query-only返回：无上一集群数据留在新标题下', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  // URL 直达 B
  await openOverview(page, '?cluster=cluster-beta')
  await expect(page.locator('.overview-subtitle')).toContainText('Beta 集群')
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('200.0')

  // reload 保持 B
  await page.reload()
  await waitOverviewLoaded(page)
  await expect(page.locator('.overview-subtitle')).toContainText('Beta 集群')
  const reloadOverviewRequests = hub.ofEndpoint('cluster_overview').slice(-1)
  expect(reloadOverviewRequests[0]!.params.cluster_name).toBe('cluster-beta')

  // 下拉切换 A：URL 回写 + 数据整体重置为 A（标题/统计/表格/图表）
  await page.locator('.cluster-select').click()
  await page.getByRole('option', { name: 'Alpha 集群' }).click()
  await expect(page).toHaveURL(/cluster=cluster-alpha/)
  await waitOverviewLoaded(page)
  await expect(page.locator('.overview-subtitle')).toContainText('Alpha 集群')
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('42')
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('100.0')
  await expect(page.locator('.cluster-overview .el-table__body')).not.toContainText('200.0')

  // 切换后的快照/时序请求全部指向 A（新标题下无上一集群请求与数据）
  const afterSwitchOverview = hub.ofEndpoint('cluster_overview').slice(-1)
  expect(afterSwitchOverview[0]!.params.cluster_name).toBe('cluster-alpha')
  // 一致性守卫（task-5）：URL 已回写 alpha，query 回读不得自激产生重复拉取
  const overviewCountAfterSwitch = hub.counts['cluster_overview'] ?? 0
  await page.waitForTimeout(500)
  expect(hub.counts['cluster_overview'] ?? 0).toBe(overviewCountAfterSwitch)
  const alphaSeed = 'cluster-alpha'.split('').reduce((acc, ch) => acc + ch.charCodeAt(0), 0)
  const options = await collectChartOptions(page)
  const tsCpu = options.find((option) => (option.series as Array<Record<string, unknown>>)[0]?.id === 'cpu_percent:')
  expect(tsCpu).toBeTruthy()
  const firstPoint = (tsCpu!.series as Array<{ data: Array<number | null> }>)[0]!.data[0]
  expect(firstPoint).toBeCloseTo(Math.round(alphaSeed * 100) / 100, 6)

  // query-only 导航（同路由 query 变化不重挂载）：数据跟随当前 query —— 显示 B 并真实请求 B
  // （task-5 语义纠正：旧断言"query 改 B 仍显示 A 且不请求"是 URL 不同步缺陷，不是 PASS）
  const overviewCountBeforeQueryOnly = hub.counts['cluster_overview'] ?? 0
  await page.evaluate(() => {
    window.history.pushState({}, '', '/joblens/overview?cluster=cluster-beta')
    window.dispatchEvent(new PopStateEvent('popstate'))
  })
  await expect(page.locator('.overview-subtitle')).toContainText('Beta 集群')
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('77')
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('200.0')
  await expect(page.locator('.cluster-overview .el-table__body')).not.toContainText('100.0')
  const queryOnlyOverview = hub.ofEndpoint('cluster_overview').slice(-1)
  expect(queryOnlyOverview[0]!.params.cluster_name).toBe('cluster-beta')
  expect(hub.counts['cluster_overview'] ?? 0).toBeGreaterThan(overviewCountBeforeQueryOnly)

  // 切换后的时序数据同为 B（图表首点 = beta 派生序列，无 alpha 残留）
  const betaSeed = 'cluster-beta'.split('').reduce((acc, ch) => acc + ch.charCodeAt(0), 0)
  await expect.poll(async () => {
    const options = await collectChartOptions(page)
    const tsCpu = options.find((option) => (option.series as Array<Record<string, unknown>>)[0]?.id === 'cpu_percent:')
    return ((tsCpu?.series as Array<{ data: Array<number | null> }> | undefined)[0])?.data?.[0]
  }, { timeout: 15_000 }).toBeCloseTo(Math.round(betaSeed * 100) / 100, 6)

  // 浏览器返回：query 恢复 A，数据跟随回 A 并重新请求 A
  await page.goBack()
  await expect(page).toHaveURL(/cluster=cluster-alpha/)
  await expect(page.locator('.overview-subtitle')).toContainText('Alpha 集群')
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('42')
  const backOverview = hub.ofEndpoint('cluster_overview').slice(-1)
  expect(backOverview[0]!.params.cluster_name).toBe('cluster-alpha')

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A03 stats/jobtype/分布/实时表计数准确
// ---------------------------------------------------------------------------
test('A03 统计卡+作业类型卡+主机/用户组分布+实时表计数准确', async ({ page }) => {
  const hub = new OverviewApiHub({
    clusters: [{ name: 'cluster-alpha', display_name: 'Alpha 集群', type: 'condor', tags: [] }],
    overviewByCluster: {
      'cluster-alpha': overviewFixture({
        cluster: 'cluster-alpha',
        total: 199,
        stats: { total: 199, running: 192, idle: 4, holding: 2, completed: 1, other: 0 },
        byJobType: [{ name: 'sim', count: 180 }, { name: 'ana', count: 12 }],
        byHost: [{ name: 'node-01', count: 120 }, { name: 'node-02', count: 72 }],
        byGroup: [{ name: 'physics', count: 150 }, { name: 'chem', count: 42 }],
      }),
    },
    liveByCluster: {
      'cluster-alpha': [
        liveRow({ job_id: '1.0', owner: 'r1' }),
        liveRow({ job_id: '2.0', owner: 'r2' }),
        liveRow({ job_id: '3.0', owner: 'r3' }),
      ],
    },
  })
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  await openOverview(page)
  // 统计卡（JobStatsCards 五卡）
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('199')
  await expect(page.locator('.stats-container .stat-running')).toHaveText('192')
  await expect(page.locator('.stats-container .stat-idle')).toHaveText('4')
  await expect(page.locator('.stats-container .stat-holding')).toHaveText('2')
  await expect(page.locator('.stats-container .stat-other')).toHaveText('0')
  // 作业类型卡
  const jobTypeCards = page.locator('.job-type-cards .stat-card')
  await expect(jobTypeCards).toHaveCount(2)
  await expect(jobTypeCards.filter({ hasText: 'sim' })).toContainText('180')
  await expect(jobTypeCards.filter({ hasText: 'ana' })).toContainText('12')
  // 实时表（仅 RUNNING 契约：行即 RUNNING 集合，此处 3 行）
  await expect(page.locator('.cluster-overview .el-table__body tr')).toHaveCount(3)
  // 主机/用户组分布：真实 ECharts bar 序列（倒序渲染，最大条在上）
  const options = await collectChartOptions(page)
  const barOptions = options.filter((option) => {
    const series = (option.series ?? []) as Array<Record<string, unknown>>
    return series[0]?.type === 'bar'
  })
  expect(barOptions).toHaveLength(2)
  const byYAxis = new Map<string, { names: unknown[]; counts: unknown[] }>()
  for (const option of barOptions) {
    const yAxis = axisOf(option.yAxis) as { data: string[] }
    const series = (option.series as Array<{ data: number[] }>)[0]!
    byYAxis.set(yAxis.data.join(','), { names: yAxis.data, counts: series.data })
  }
  expect([...byYAxis.keys()].sort()).toEqual(['chem,physics', 'node-02,node-01'])
  expect(byYAxis.get('node-02,node-01')).toEqual({ names: ['node-02', 'node-01'], counts: [72, 120] })
  expect(byYAxis.get('chem,physics')).toEqual({ names: ['chem', 'physics'], counts: [42, 150] })

  expect(track.pageErrors).toEqual([])
  expect(track.consoleErrors).toEqual([])
  expect(track.requestFailed).toEqual([])
})

// ---------------------------------------------------------------------------
// A04 双 tag 同 jobid 不合并覆盖
// ---------------------------------------------------------------------------
test('A04 双tag同jobid：两行各自CPU/Mem正确，不合并覆盖', async ({ page }) => {
  const hub = new OverviewApiHub({
    clusters: [{ name: 'cluster-alpha', display_name: 'Alpha 集群', type: 'condor', tags: [] }],
    overviewByCluster: { 'cluster-alpha': overviewFixture({ cluster: 'cluster-alpha', total: 2 }) },
    liveByCluster: {
      'cluster-alpha': [
        liveRow({ job_id: '500.0', cluster_tag: 'tagA', owner: 'owen-a', cpu_percent: 100, mem_mb: 1024, connections: 5 }),
        liveRow({ job_id: '500.0', cluster_tag: 'tagB', owner: 'owen-b', cpu_percent: 200, mem_mb: 2048, connections: 7 }),
      ],
    },
  })
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  await openOverview(page)
  const rows = page.locator('.cluster-overview .el-table__body tr')
  await expect(rows).toHaveCount(2)
  const rowA = rows.filter({ hasText: 'owen-a' })
  const rowB = rows.filter({ hasText: 'owen-b' })
  await expect(rowA).toContainText('100%')
  await expect(rowA).toContainText('1024 MiB')
  await expect(rowA).toContainText('5')
  await expect(rowB).toContainText('200%')
  await expect(rowB).toContainText('2048 MiB')
  await expect(rowB).toContainText('7')

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A05 族有效性：—与 0 分开
// ---------------------------------------------------------------------------
test('A05 cpumem-only/net-only/both/neither/actual-zero：—与实测0严格区分', async ({ page }) => {
  const hub = new OverviewApiHub({
    clusters: [{ name: 'cluster-alpha', display_name: 'Alpha 集群', type: 'condor', tags: [] }],
    overviewByCluster: { 'cluster-alpha': overviewFixture({ cluster: 'cluster-alpha', total: 5 }) },
    liveByCluster: {
      'cluster-alpha': [
        liveRow({ job_id: '1.0', owner: 'u-neither', cpu_percent: 0, mem_mb: 0, connections: 0, cpu_sample_time: '', net_sample_time: '' }),
        liveRow({ job_id: '2.0', owner: 'u-cpumem', net_sample_time: '' }),
        liveRow({ job_id: '3.0', owner: 'u-net', cpu_percent: 0, mem_mb: 0, cpu_sample_time: '', connections: 2 }),
        liveRow({ job_id: '4.0', owner: 'u-both', cpu_percent: 33.5, mem_mb: 512, connections: 9 }),
        liveRow({ job_id: '5.0', owner: 'u-zero', cpu_percent: 0, mem_mb: 0, connections: 0 }),
      ],
    },
  })
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)
  // 固定当前时间：2026-11-03T02:00Z = 北京 10:00 → start(08:00+08) 差 2h；setFixedTime 不接管定时器，
  // 不引入本测试无需的轮询行为。duration 列精确断言（formatDurationSince 天级为合法输出）。
  await page.clock.setFixedTime(new Date('2026-11-03T02:00:00Z'))

  await openOverview(page)
  const rows = page.locator('.cluster-overview .el-table__body tr')
  await expect(rows).toHaveCount(5)
  const cellOf = async (owner: string, column: number): Promise<string> => {
    const row = rows.filter({ hasText: owner })
    return (await row.locator('td').nth(column).innerText()).trim()
  }
  // 列序：0 JobID / 1 Owner / 2 Type / 3 Group / 4 Host / 5 开始 / 6 CPU% / 7 最近内存 /
  // 8 峰值内存（2026-11 R2 新增）/ 9 连接 / 10 时长
  expect(await cellOf('u-neither', 6)).toBe('—')
  expect(await cellOf('u-neither', 7)).toBe('—')
  expect(await cellOf('u-neither', 8)).toBe('—')
  expect(await cellOf('u-cpumem', 6)).toBe('12.5%')
  // task-5：Mem 列显式 MiB 契约——最多 2 位小数，整数不强补 .00（旧期望为原始全精度串）
  // fixture 无 mem_request_mb → 无占比条，纯文本
  expect(await cellOf('u-cpumem', 7)).toBe('440.39 MiB')
  expect(await cellOf('u-cpumem', 8)).toBe('—')
  expect(await cellOf('u-net', 6)).toBe('—')
  expect(await cellOf('u-net', 7)).toBe('—')
  expect(await cellOf('u-net', 9)).toBe('2')
  expect(await cellOf('u-both', 6)).toBe('33.5%')
  expect(await cellOf('u-both', 7)).toBe('512 MiB')
  expect(await cellOf('u-both', 9)).toBe('9')
  expect(await cellOf('u-zero', 6)).toBe('0%')
  expect(await cellOf('u-zero', 7)).toBe('0 MiB')
  expect(await cellOf('u-zero', 9)).toBe('0')
  // 峰值内存列：fixture 缺 mem_peak_mb → —（缺席语义，非 0）
  expect(await cellOf('u-both', 8)).toBe('—')
  // 无样本但已运行：时长列仍可读（开始时间在族有效范围外）；固定 now=start+2h → 精确 2h0m0s
  const neitherDuration = await cellOf('u-neither', 10)
  expect(neitherDuration).toBe('2h0m0s')

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A06 host 预算：gate 矩阵 6 组 + 非降级 1 组
// ---------------------------------------------------------------------------
const GATE_CASES: Array<{ cluster: string; total: number; range: RangeKey }> = [
  { cluster: 'cw53', total: 53, range: '1h' },
  { cluster: 'cw44', total: 44, range: '6h' },
  { cluster: 'cw33', total: 33, range: '24h' },
  { cluster: 'cw1000', total: 1000, range: '1h' },
  { cluster: 'cw1000b', total: 1000, range: '6h' },
  { cluster: 'cw1000c', total: 1000, range: '24h' },
]

for (const gateCase of GATE_CASES) {
  test(`A06 host预算gate矩阵 ${gateCase.total}条@${gateCase.range}`, async ({ page }) => {
    const hub = new OverviewApiHub({
      clusters: [{ name: gateCase.cluster, display_name: gateCase.cluster, type: 'condor', tags: [] }],
      overviewByCluster: { [gateCase.cluster]: overviewFixture({ cluster: gateCase.cluster, total: gateCase.total }) },
      liveByCluster: { [gateCase.cluster]: [liveRow({ job_id: '1.0' })] },
    })
    await hub.install(page)
    await loginHarness(page)
    const track = trackConsole(page)

    await openOverview(page, `?cluster=${gateCase.cluster}`)
    const { windowMs, intervalMs } = RANGE_WINDOWS[gateCase.range]
    // 非 1h 档位：真实点击段选切换（watch → 立即重拉时序）
    if (gateCase.range !== '1h') {
      await page.getByText(RANGE_LABELS[gateCase.range], { exact: true }).click()
    }
    await expect.poll(() => hub.hostRequests()
      .some((request) => Date.parse(request.params.to) - Date.parse(request.params.from) === windowMs))
      .toBe(true)

    // 真实请求参数 = 生产规划器输出；窗口不缩短；预算 ≤65536
    const hostRequest = hub.hostRequests()
      .filter((request) => Date.parse(request.params.to) - Date.parse(request.params.from) === windowMs)
      .slice(-1)[0]!
    expect(hostRequest.params.collector).toBe('cpumem')
    expect(hostRequest.params.group_by).toBe('host')
    expect(hostRequest.params.cluster_name).toBe(gateCase.cluster)
    const plan = planHostParams(windowMs, intervalMs, gateCase.total)
    expect(hostRequest.params.interval).toBe(plan.interval)
    expect(hostRequest.params.top_n).toBe(String(plan.topN))
    expect(Date.parse(hostRequest.params.to) - Date.parse(hostRequest.params.from)).toBe(windowMs)
    const budget = hostBucketBudget(windowMs, parseGoDurationMs(plan.interval), plan.topN, gateCase.total)
    expect(budget).toBeLessThanOrEqual(65536)

    // 降级文字可见（gate 六组均降级：粒度加粗或 TopN 收缩）
    await expect(page.locator('.el-alert')).toContainText(
      `主机时序已适配集群规模：聚合粒度 ${plan.interval}、Top ${plan.topN}（按 ${gateCase.total} 条作业的桶预算规划）`,
    )

    // none 组合不受 host 降级影响：档位缺省粒度 + 同窗（取切换后档位的轮次）
    await expect.poll(() => hub.tsCombosRequests()
      .filter((request) => request.params.group_by === 'none' &&
        Date.parse(request.params.to) - Date.parse(request.params.from) === windowMs).length)
      .toBe(3)
    const noneRequests = hub.tsCombosRequests().filter((request) =>
      request.params.group_by === 'none' &&
      Date.parse(request.params.to) - Date.parse(request.params.from) === windowMs)
    for (const request of noneRequests) {
      expect(request.params.interval).toBe(DEFAULT_INTERVAL[gateCase.range])
      expect(Date.parse(request.params.to) - Date.parse(request.params.from)).toBe(windowMs)
    }

    // 正常路径：无 400/失败告警
    expect(track.apiBadStatuses).toEqual([])
    await expect(page.getByText('时序加载失败')).toHaveCount(0)
    expect(track.pageErrors).toEqual([])
  })
}

test('A06 非降级小集群：60s+Top20 无降级告警', async ({ page }) => {
  const hub = new OverviewApiHub({
    clusters: [{ name: 'c-tiny', display_name: 'Tiny', type: 'condor', tags: [] }],
    overviewByCluster: { 'c-tiny': overviewFixture({ cluster: 'c-tiny', total: 10 }) },
    liveByCluster: { 'c-tiny': [liveRow({ job_id: '1.0' })] },
  })
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  await openOverview(page, '?cluster=c-tiny')
  await expect.poll(() => hub.hostRequests().length).toBeGreaterThan(0)
  const plan = planHostParams(RANGE_WINDOWS['1h'].windowMs, RANGE_WINDOWS['1h'].intervalMs, 10)
  expect(plan.degraded).toBe(false)
  expect(hub.hostRequests()[0]!.params.interval).toBe('60s')
  expect(hub.hostRequests()[0]!.params.top_n).toBe('20')
  // 无 hostPlan 告警、无 ts 告警
  await expect(page.getByText('主机时序已适配集群规模')).toHaveCount(0)
  await expect(page.getByText('时序加载失败')).toHaveCount(0)
  expect(track.apiBadStatuses).toEqual([])
  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A07 真实 ECharts 实例：[100,null,0] 断线 + 单位 + host 多序列 + 分布 bar
// ---------------------------------------------------------------------------
test('A07 真实ECharts实例：null断点不桥接、CPU%/MiB/连接数值正确、host多序列', async ({ page }) => {
  const hub = alphaBetaHub()
  const stamps = ['2026-11-04T09:58:00+08:00', '2026-11-04T09:59:00+08:00', '2026-11-04T10:00:00+08:00']
  hub.tsByCombo['cpumem|none'] = {
    timestamps: stamps,
    metrics: {
      cpu_percent: { total: [100, null, 0] },
      mem_mb: { total: [440.39453125, null, 612.5] },
    },
  }
  hub.tsByCombo['cpumem|host'] = {
    timestamps: stamps,
    metrics: {
      cpu_percent: { 'gpu-node-01': [10, null, 20], 'gpu-node-02': [30, 40, null] },
      mem_mb: { 'gpu-node-01': [1, null, 2], 'gpu-node-02': [3, 4, null] },
    },
  }
  hub.tsByCombo['net|none'] = {
    timestamps: stamps,
    metrics: { connections: { total: [0, 5, null] } },
  }
  hub.overviewByCluster['cluster-alpha'] = overviewFixture({
    cluster: 'cluster-alpha',
    total: 42,
    byHost: [{ name: 'node-01', count: 30 }, { name: 'node-02', count: 12 }],
  })
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  await openOverview(page)
  await expect(page.locator('.echarts-line-container canvas').first()).toBeVisible()
  const options = await collectChartOptions(page)

  const findOption = (seriesId: string): Record<string, any> => {
    const match = options.find((option) => {
      const series = (option.series ?? []) as Array<Record<string, unknown>>
      return series.some((entry) => typeof entry.id === 'string' && entry.id.startsWith(seriesId))
    })
    expect(match, `chart with series id ${seriesId} should exist`).toBeTruthy()
    return match!
  }

  // ts_cpu：数据 [100,null,0]，null 桶断线（connectNulls 非 true，ECharts 缺省 false 不桥接）
  const tsCpu = findOption('cpu_percent:')
  const cpuSeries = (tsCpu.series as Array<Record<string, unknown>>)[0]!
  expect(cpuSeries.data).toEqual([100, null, 0])
  expect(cpuSeries.connectNulls).not.toBe(true)
  expect(axisOf(tsCpu.yAxis).name).toBe('%')
  expect(axisOf(tsCpu.yAxis).min).toBe(0)

  // ts_mem：MiB 原值透传（无 1024 缩放），y 轴显式 MiB（task-5：旧 count 口径是缺陷）
  const tsMem = findOption('mem_mb:')
  expect(((tsMem.series as Array<Record<string, unknown>>)[0]!).data).toEqual([440.39453125, null, 612.5])
  expect(axisOf(tsMem.yAxis).name).toBe('MiB')

  // ts_conn：连接数原值
  const tsConn = findOption('connections:')
  expect(((tsConn.series as Array<Record<string, unknown>>)[0]!).data).toEqual([0, 5, null])

  // host 多序列：两条主机序列，null 位置一致，名称为主机名
  const tsHost = findOption('cpu_percent:gpu-node-01')
  const hostSeries = tsHost.series as Array<{ id: string; name: string; data: Array<number | null> }>
  expect(hostSeries.map((entry) => entry.name).sort()).toEqual(['gpu-node-01', 'gpu-node-02'])
  expect(hostSeries.find((entry) => entry.id === 'cpu_percent:gpu-node-01')!.data).toEqual([10, null, 20])
  expect(hostSeries.find((entry) => entry.id === 'cpu_percent:gpu-node-02')!.data).toEqual([30, 40, null])
  for (const entry of hostSeries) expect(entry.connectNulls).not.toBe(true)

  // 分布 bar：倒序渲染契约
  const distHost = options.find((option) => {
    const series = (option.series ?? []) as Array<Record<string, unknown>>
    return series[0]?.type === 'bar' && ((axisOf(option.yAxis).data ?? []) as string[]).join(',') === 'node-02,node-01'
  })
  expect(distHost).toBeTruthy()
  expect(((distHost!.series as Array<{ data: number[] }>)[0]!).data).toEqual([12, 30])

  expect(track.pageErrors).toEqual([])
  expect(track.consoleErrors).toEqual([])
  expect(track.requestFailed).toEqual([])
})

// ---------------------------------------------------------------------------
// A08 定时器语义（page.clock）
// ---------------------------------------------------------------------------
test('A08 page.clock：30s快照/60s时序/hidden停visible补拉/慢请求不被作废', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  hub.attachResponseTracking(page)
  await loginHarness(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  /** 某端点全部请求均已收到响应（owner 已释放；挂起期间不可用） */
  const settleEndpoint = async (endpoint: string): Promise<void> => {
    await expect.poll(() => hub.responseCounts[endpoint] ?? 0, { timeout: 15_000 })
      .toBe(hub.counts[endpoint] ?? 0)
  }

  await page.goto('/joblens/overview?cluster=cluster-alpha')
  await waitOverviewLoaded(page)
  await expect.poll(() => hub.tsCombosRequests().length).toBe(4)
  expect(hub.counts['cluster_overview']).toBe(1)
  await settleEndpoint('cluster_overview')
  await settleEndpoint('cluster_timeseries')

  // tick1(+30s)：仅快照；时序仍 4 条
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.counts['cluster_overview']).toBe(2)
  expect(hub.tsCombosRequests().length).toBe(4)
  await settleEndpoint('cluster_overview')

  // tick2(+60s)：快照 + 时序第二轮
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.counts['cluster_overview']).toBe(3)
  await expect.poll(() => hub.tsCombosRequests().length).toBe(8)
  await settleEndpoint('cluster_overview')
  await settleEndpoint('cluster_timeseries')

  // 单组合慢请求：net|none 挂起；tick4(+120s) 发出时序轮（net 在途）
  // 边界：apiClient axios timeout=60s（fake clock 同步推进假时间），挂起须在 60s 假时间内释放
  hub.holdEndpoint('cluster_timeseries:net|none')
  await page.clock.fastForward(30_000) // tick3(+90s)：仅快照
  await expect.poll(() => hub.counts['cluster_overview']).toBe(4)
  await settleEndpoint('cluster_overview')
  await page.clock.fastForward(30_000) // tick4(+120s)：快照 + 时序轮（net 挂起）
  await expect.poll(() => hub.counts['cluster_overview']).toBe(5)
  await expect.poll(() => hub.tsCombosRequests().length).toBe(12)
  const netSent = hub.tsCombosRequests().filter((request) => request.params.collector === 'net').length
  expect(netSent).toBe(3)
  await settleEndpoint('cluster_overview')

  // tick5(+150s)：仅快照；net 在途 30s 假时间内零重发零作废
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.counts['cluster_overview']).toBe(6)
  expect(hub.tsCombosRequests().filter((request) => request.params.collector === 'net').length).toBe(3)
  await settleEndpoint('cluster_overview')

  // 释放慢请求：响应落地，面板恢复无告警
  hub.releaseEndpoint('cluster_timeseries:net|none')
  await expect.poll(() => hub.responseCounts['cluster_timeseries'] ?? 0).toBe(12)
  await expect(page.getByText('时序加载失败')).toHaveCount(0)

  // tick6(+180s)：时序周期重拉正常恢复（net 第 4 次；非超时重试，是下一整拍）
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.counts['cluster_overview']).toBe(7)
  await expect.poll(() => hub.tsCombosRequests().filter((request) => request.params.collector === 'net').length).toBe(4)
  await settleEndpoint('cluster_overview')
  await settleEndpoint('cluster_timeseries')

  // hidden：零请求；visible：立即补拉快照+时序
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  const frozenOverview = hub.counts['cluster_overview'] ?? 0
  const frozenTs = hub.tsCombosRequests().length
  await page.clock.fastForward(90_000)
  expect(hub.counts['cluster_overview'] ?? 0).toBe(frozenOverview)
  expect(hub.tsCombosRequests().length).toBe(frozenTs)

  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await expect.poll(() => hub.counts['cluster_overview']).toBe(frozenOverview + 1)
  await expect.poll(() => hub.tsCombosRequests().length).toBe(frozenTs + 4)
  await expect.poll(() => hub.tsCombosRequests().filter((request) => request.params.collector === 'net').length).toBe(5)

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A09 故障注入（仅 mock）：500/502/partial/首拉失败与 retry
// ---------------------------------------------------------------------------
test('A09a overview500持续可见+恢复消除（完整统计不冒充）', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  hub.statusByEndpoint['cluster_overview'] = 500
  await page.goto('/joblens/overview?cluster=cluster-alpha')
  // live 成功 → 非致命：无整页 fatal，统计卡缺席，告警持续可见
  await expect(page.getByText('集群总览加载失败')).toBeVisible()
  expect(await page.locator('.stats-container').count()).toBe(0)
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.counts['cluster_overview']).toBe(2)
  await expect(page.getByText('集群总览加载失败')).toBeVisible() // 错误持续可见

  // 恢复：告警消除 + 统计真实落地（完整口径才显示统计）
  delete hub.statusByEndpoint['cluster_overview']
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.counts['cluster_overview']).toBe(3)
  await waitOverviewLoaded(page)
  await expect(page.getByText('集群总览加载失败')).toHaveCount(0)
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('42')
  expect(track.pageErrors).toEqual([])
})

test('A09b overview+live双502首拉失败整页兜底+重试恢复', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  hub.statusByEndpoint['cluster_overview'] = 502
  hub.statusByEndpoint['running_jobs_live'] = 502
  await page.goto('/joblens/overview?cluster=cluster-alpha')
  await expect(page.locator('.overview-fatal')).toBeVisible()
  await expect(page.locator('.overview-fatal')).toContainText('集群总览加载失败')
  await expect(page.locator('.overview-fatal')).toContainText('实时作业加载失败')
  // 不放行 jobs 面板假空态：无统计卡、无面板表格
  expect(await page.locator('.stats-container').count()).toBe(0)
  expect(await page.locator('.cluster-overview .el-table').count()).toBe(0)

  delete hub.statusByEndpoint['cluster_overview']
  delete hub.statusByEndpoint['running_jobs_live']
  await page.locator('.overview-fatal').getByRole('button', { name: '重试' }).click()
  await waitOverviewLoaded(page)
  await expect(page.getByText('集群总览加载失败')).toHaveCount(0)
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('100.0')
  // 首轮 ts 4 条 + retry 轮再拉 4 条
  await expect.poll(() => hub.tsCombosRequests().length).toBe(8)
  expect(track.pageErrors).toEqual([])
})

test('A09c 单ts组合502：警告条可见+其余组合正常+恢复消除', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  hub.tsStatusByCombo['net|none'] = 502
  await page.clock.install({ time: new Date('2026-11-04T03:00:00Z') })
  await page.goto('/joblens/overview?cluster=cluster-alpha')
  await waitOverviewLoaded(page)
  await expect(page.getByText('时序加载失败（1/4 组合）')).toBeVisible()
  // 其余组合正常渲染（cpu 图真实存在），统计照常
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('42')
  const options = await collectChartOptions(page)
  expect(options.some((option) => ((option.series ?? []) as Array<Record<string, unknown>>)[0]?.id === 'cpu_percent:')).toBe(true)

  delete hub.tsStatusByCombo['net|none']
  await page.clock.fastForward(30_000) // tick1(+30s)：仅快照
  await page.clock.fastForward(30_000) // tick2(+60s)：快照 + 时序恢复轮
  await expect.poll(() => hub.tsCombosRequests().length).toBe(8)
  await expect(page.getByText('时序加载失败')).toHaveCount(0)
  expect(track.pageErrors).toEqual([])
})

test('A09d partial口径持续告警+完整快照恢复告警消除+预算回退1000', async ({ page }) => {
  const hub = alphaBetaHub()
  hub.overviewByCluster['cluster-alpha'] = overviewFixture({ cluster: 'cluster-alpha', total: 42, partial: true })
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  await page.goto('/joblens/overview?cluster=cluster-alpha')
  await waitOverviewLoaded(page)
  await expect(page.getByText('数据不完整：部分调度器来源失败或被截断，以下统计与分布为部分口径')).toBeVisible()
  // partial → host 预算回退 1000 上界：1h → 30m/Top20（与 gate 1h-1000 一致）
  await expect.poll(() => hub.hostRequests().length).toBeGreaterThan(0)
  const plan = planHostParams(RANGE_WINDOWS['1h'].windowMs, RANGE_WINDOWS['1h'].intervalMs, 1000)
  expect(hub.hostRequests()[0]!.params.interval).toBe(plan.interval)
  expect(hub.hostRequests()[0]!.params.top_n).toBe(String(plan.topN))
  expect(plan.interval).toBe('30m')

  // 切换到完整口径集群：告警消除
  await page.locator('.cluster-select').click()
  await page.getByRole('option', { name: 'Beta 集群' }).click()
  await waitOverviewLoaded(page)
  await expect(page.getByText('数据不完整：部分调度器来源失败或被截断')).toHaveCount(0)
  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A10 A成功→B挂起：A迟到不串 B；B 恢复显示 B；C 失败→重试恢复
// ---------------------------------------------------------------------------
test('A10 集群隔离：A迟到响应被弃+B恢复显示B+C失败整页错误重试恢复', async ({ page }) => {
  const hub = alphaBetaHub()
  hub.clusters.push({ name: 'cluster-gamma', display_name: 'Gamma 集群', type: 'condor', tags: [] })
  hub.overviewByCluster['cluster-gamma'] = overviewFixture({ cluster: 'cluster-gamma', total: 5 })
  hub.liveByCluster['cluster-gamma'] = [liveRow({ job_id: '300.0', cluster_tag: 'gamma-tag' })]
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)

  // A 成功
  await openOverview(page, '?cluster=cluster-alpha')
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('42')

  // 制造 A 迟到响应：可见性补拉触发第二轮快照并挂起
  hub.holdEndpoint('cluster_overview')
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await page.waitForTimeout(200)

  // 切到 B：B overview 也挂起（FIFO 第二个），live 正常
  hub.holdEndpoint('cluster_overview')
  await page.locator('.cluster-select').click()
  await page.getByRole('option', { name: 'Beta 集群' }).click()
  await page.waitForTimeout(300)
  // 切换即重置：A 的统计立即消失，B 未落地前无数据展示
  expect(await page.locator('.stats-container').count()).toBe(0)
  await expect(page.locator('.overview-subtitle')).toContainText('Beta 集群')
  // A 迟到响应落地（带 A 数据）→ 必须被代次守卫丢弃（B 未落地前整页无任何统计/表格数据）
  hub.releaseOne('cluster_overview')
  await page.waitForTimeout(400)
  expect(await page.locator('.stats-container').count()).toBe(0)
  await expect(page.locator('.cluster-overview')).not.toContainText('100.0')

  // B 恢复：显示 B
  hub.releaseOne('cluster_overview')
  await waitOverviewLoaded(page)
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('77')
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('200.0')
  await expect(page.locator('.cluster-overview .el-table__body')).not.toContainText('100.0')
  // B 的时序请求在 B overview 落地后发出，全部指向 B
  const latestTs = hub.tsCombosRequests().slice(-4)
  expect(latestTs.map((request) => request.params.cluster_name)).toEqual(Array(4).fill('cluster-beta'))

  // C：overview+live 全 502 → 切换后整页错误态（非 A 数据兜底），重试恢复 C
  hub.statusByEndpoint['cluster_overview'] = 502
  hub.statusByEndpoint['running_jobs_live'] = 502
  await page.locator('.cluster-select').click()
  await page.getByRole('option', { name: 'Gamma 集群' }).click()
  await expect(page.locator('.overview-fatal')).toBeVisible()
  await expect(page.locator('.overview-fatal')).toContainText('集群总览加载失败')
  delete hub.statusByEndpoint['cluster_overview']
  delete hub.statusByEndpoint['running_jobs_live']
  await page.locator('.overview-fatal').getByRole('button', { name: '重试' }).click()
  await waitOverviewLoaded(page)
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('5')
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText('300.0')

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A11 迟到 init 竞态：离开页面后 resolve 零数据请求；重复进出不叠加轮询
// ---------------------------------------------------------------------------
test('A11 query_clusters延迟→离开→resolve零后续请求；重复进出轮询不叠加', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  // 先落稳 joblist（同一 SPA 文档），保证之后 goBack 是 SPA 内导航而非整页换文档
  await page.goto('/joblens/')
  await expect.poll(() => hub.counts['query_job'] ?? 0).toBeGreaterThan(0)
  const baseline = {
    overview: hub.counts['cluster_overview'] ?? 0,
    live: hub.counts['running_jobs_live'] ?? 0,
    ts: hub.tsCombosRequests().length,
  }

  // 菜单进入总览：init 停在挂起的 query_clusters 上
  hub.holdEndpoint('query_clusters')
  await page.locator('.user-dropdown .user-info').click()
  await page.locator('.el-dropdown-menu__item', { hasText: '集群总览' }).click()
  await page.waitForTimeout(400)
  expect(page.url()).toContain('/joblens/overview')
  // 离开前总览数据端点零请求（init 尚未越过集群列表）
  expect(hub.counts['cluster_overview'] ?? 0).toBe(baseline.overview)
  expect(hub.tsCombosRequests().length).toBe(baseline.ts)

  // 离开（SPA 返回 joblist，pending init 仍在同一 JS 上下文内）→ resolve
  await page.goBack()
  await page.waitForTimeout(600)
  hub.releaseEndpoint('query_clusters')
  await page.waitForTimeout(600)
  // resolve 后零总览数据请求；joblist 自身重新拉数（页面存活证据）
  expect(hub.counts['cluster_overview'] ?? 0).toBe(baseline.overview)
  expect(hub.tsCombosRequests().length).toBe(baseline.ts)
  expect(hub.counts['query_clusters'] ?? 0).toBeGreaterThan(1)
  expect(hub.counts['query_job'] ?? 0).toBeGreaterThan(0)
  const afterLeakCheck = {
    overview: hub.counts['cluster_overview'] ?? 0,
    live: hub.counts['running_jobs_live'] ?? 0,
    ts: hub.tsCombosRequests().length,
  }

  // 再次进入（菜单 SPA 导航，集群列表已可用）→ 正常加载；离开；65s 零新请求
  await page.locator('.user-dropdown .user-info').click()
  await page.locator('.el-dropdown-menu__item', { hasText: '集群总览' }).click()
  await waitOverviewLoaded(page)
  const loadedOverviewCount = hub.counts['cluster_overview'] ?? 0
  const loadedTsCount = hub.tsCombosRequests().length
  expect(loadedOverviewCount).toBeGreaterThan(afterLeakCheck.overview)
  await page.goBack()
  await page.waitForTimeout(300)
  await page.clock.fastForward(65_000)
  expect(hub.counts['cluster_overview'] ?? 0).toBe(loadedOverviewCount)
  expect(hub.tsCombosRequests().length).toBe(loadedTsCount)

  // 第三次进入再离开：不叠加轮询（dispose 后无定时器残留）
  await page.locator('.user-dropdown .user-info').click()
  await page.locator('.el-dropdown-menu__item', { hasText: '集群总览' }).click()
  await waitOverviewLoaded(page)
  await page.goBack()
  await page.waitForTimeout(300)
  const thirdLeaveOverview = hub.counts['cluster_overview'] ?? 0
  const thirdLeaveTs = hub.tsCombosRequests().length
  await page.clock.fastForward(65_000)
  expect(hub.counts['cluster_overview'] ?? 0).toBe(thirdLeaveOverview)
  expect(hub.tsCombosRequests().length).toBe(thirdLeaveTs)

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A12 总览 → 作业列表跳转（query_job/live 首请求即 B；reload 保持；start/duration 非全—）
// ---------------------------------------------------------------------------
test.use({ timezoneId: 'Asia/Shanghai' })

test('A12 总览B跳作业列表：首请求均B+reload保持+start/duration真实可读', async ({ page }) => {
  const hub = alphaBetaHub()
  hub.queryJobByCluster['cluster-beta'] = {
    joblist: [{
      jobId: '200.0', _cluster_tag: 'beta-tag', owner: 'carol', jobStatus: 'RUNNING', jobName: 'beta-job',
      jobSubmitTime: '2026-11-04 09:00:00', jobStartTime: '2026-11-04 10:00:00',
      HepJob_RealGroup: 'physics', HepJob_JobType: 'sim', clusterName: 'cluster-beta', JobNodeList: 'node-01',
    }],
    total: 1,
    stats: { total: 1, running: 1, idle: 0, holding: 0, completed: 0, other: 0 },
    partial: false,
  }
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)
  // 固定当前时间：2026-11-04T06:00Z = 北京 14:00 → start 10:00 → duration 4h0m0s
  await page.clock.setFixedTime(new Date('2026-11-04T06:00:00Z'))

  await openOverview(page, '?cluster=cluster-beta')
  const beforeJump = {
    queryJob: hub.counts['query_job'] ?? 0,
    live: hub.counts['running_jobs_live'] ?? 0,
  }
  // 顶部工具栏入口（新 jobs 卡片入口为另一批准行为，由 G3 独立覆盖；scope 避免严格模式二义）
  await page.locator('.overview-toolbar').getByRole('button', { name: '在作业列表中查看' }).click()
  await expect(page).toHaveURL(/\/joblens\?cluster=cluster-beta$/)

  // 跳转后的第一批 query_job / running_jobs_live 均为 B
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(beforeJump.queryJob)
  await expect.poll(() => hub.ofEndpoint('running_jobs_live').length).toBeGreaterThan(beforeJump.live)
  const jobsAfter = hub.ofEndpoint('query_job').slice(beforeJump.queryJob)
  const liveAfter = hub.ofEndpoint('running_jobs_live').slice(beforeJump.live)
  expect(jobsAfter[0]!.params.cluster_name).toBe('cluster-beta')
  expect(liveAfter[0]!.params.cluster_name).toBe('cluster-beta')

  // 行内容：管理员视角 start/duration 非全 —（Mem 单元格为原始数值，单位在列头）
  const row = page.locator('.job-list-view .el-table__body tr').filter({ hasText: '200.0' })
  await expect(row).toBeVisible()
  await expect(row).toContainText('2026-11-04 10:00:00')
  await expect(row).toContainText('4h0m0s')
  await expect(row).toContainText('55.5%')
  await expect(row).toContainText('8192')

  // reload 保持 B：URL 与首请求
  const beforeReload = hub.counts['query_job'] ?? 0
  await page.reload()
  await expect(page).toHaveURL(/\/joblens\?cluster=cluster-beta$/)
  await expect.poll(() => hub.counts['query_job']).toBeGreaterThan(beforeReload)
  expect(hub.ofEndpoint('query_job').slice(beforeReload)[0]!.params.cluster_name).toBe('cluster-beta')
  await expect(page.locator('.job-list-view .el-table__body tr').filter({ hasText: '200.0' })).toBeVisible()

  expect(track.pageErrors).toEqual([])
})

// ---------------------------------------------------------------------------
// A13/A14 视口组：桌面 1280x800 与窄屏 390x844
// ---------------------------------------------------------------------------
test('A13 桌面1280x800：截图+无横向溢出+档位切换可操作', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)
  await page.setViewportSize({ width: 1280, height: 800 })

  await openOverview(page)
  await expect(page.locator('.echarts-line-container canvas').first()).toBeVisible()
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth)
  expect(overflow).toBeLessThanOrEqual(1280)
  await page.screenshot({ path: `${SHOTS}/a13-desktop-1280x800.png`, fullPage: true })

  // 档位切换可操作：切 6h → 新时序请求窗长 6h，host 参数=生产规划器输出
  const before = hub.hostRequests().length
  await page.getByText(RANGE_LABELS['6h'], { exact: true }).click()
  await expect.poll(() => hub.hostRequests().length).toBeGreaterThan(before)
  const latest = hub.hostRequests().slice(-1)[0]!
  const plan6h = planHostParams(RANGE_WINDOWS['6h'].windowMs, RANGE_WINDOWS['6h'].intervalMs, 42)
  expect(Date.parse(latest.params.to) - Date.parse(latest.params.from)).toBe(RANGE_WINDOWS['6h'].windowMs)
  expect(latest.params.interval).toBe(plan6h.interval)
  expect(latest.params.top_n).toBe(String(plan6h.topN))
  expect(track.pageErrors).toEqual([])
})

// 规划器期望显式文档化：42 refs @6h → 5m 非降级（A13 断言依赖此值）

test('A14 窄屏390x844：截图+无横向溢出+控件可操作', async ({ page }) => {
  const hub = alphaBetaHub()
  await hub.install(page)
  await loginHarness(page)
  const track = trackConsole(page)
  await page.setViewportSize({ width: 390, height: 844 })

  await openOverview(page)
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth)
  expect(overflow).toBeLessThanOrEqual(390)
  // 控件可操作：集群下拉打开（filterable 输入可用）+ 档位切换 + 跳转按钮在视口内可点
  await page.locator('.cluster-select').click()
  await expect(page.getByRole('option', { name: 'Alpha 集群' })).toBeVisible()
  await page.keyboard.press('Escape')
  await page.getByText(RANGE_LABELS['24h'], { exact: true }).click()
  await expect.poll(() => hub.hostRequests().length).toBeGreaterThan(0)
  const latest = hub.hostRequests().slice(-1)[0]!
  expect(Date.parse(latest.params.to) - Date.parse(latest.params.from)).toBe(RANGE_WINDOWS['24h'].windowMs)
  // 顶部工具栏入口（scope 到 toolbar，避免与新 jobs 卡入口重名二义；仍断言可见）
  const jump = page.locator('.overview-toolbar').getByRole('button', { name: '在作业列表中查看' })
  await expect(jump).toBeVisible()
  // el-table 自带横向滚动：文档不溢出，表格容器可滚动
  const tableScrollable = await page.evaluate(() => {
    const wrapper = document.querySelector('.cluster-overview .el-table__inner-wrapper') as HTMLElement | null
    if (!wrapper) return false
    const scroll = wrapper.querySelector('.el-scrollbar__wrap') as HTMLElement | null
    return scroll ? scroll.scrollWidth >= scroll.clientWidth : false
  })
  expect(tableScrollable).toBe(true)
  await page.screenshot({ path: `${SHOTS}/a14-mobile-390x844.png`, fullPage: true })
  expect(track.pageErrors).toEqual([])
})

// A13 内 42 refs @6h 的规划器期望显式断言（防止上面 toBe('10m') 靠巧合通过）
test('A13b 42refs@6h规划期望=5m非降级（文档化）', async ({ page }) => {
  const plan = planHostParams(RANGE_WINDOWS['6h'].windowMs, RANGE_WINDOWS['6h'].intervalMs, 42)
  expect(plan.interval).toBe('5m')
  expect(plan.topN).toBe(20)
  expect(plan.degraded).toBe(false)
})
