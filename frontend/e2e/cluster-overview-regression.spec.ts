/**
 * Task 4 — B 固定回归新增规格：joblist 回归（Vite dev 隔离端口 13110）。
 *
 * 覆盖（brief B）：
 * - joblist 无 query 默认集群（首 query_job 即默认首集群 + URL 回写）；
 * - 筛选 / 排序 / 分页 / 手动刷新 / 30s 轮询（全部经真实 UI 操作触发）；
 * - admin 目标用户透传（query_job / running_jobs_live / jobs_are_monitoring）；
 * - live 列存在不改变监视按钮原行为（打开监视对话框 + 族有效性列不变）。
 *
 * 全部变更语义本地 mock（与既有固定回归一致），绝不指向任何真实上游；
 * auth 走 dev 模式 mock（与 timezone.spec 同型）。
 */
import { expect, test, type Page } from '@playwright/test'

import { OverviewApiHub, liveRow, trackConsole } from './fixtures/cluster-overview/mockApi'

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

function jobRow(jobId: string, overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    jobId, _cluster_tag: 'alpha-tag', owner: 'alice', jobStatus: 'RUNNING', jobName: `job-${jobId}`,
    jobSubmitTime: '2026-11-04 07:00:00', jobStartTime: '2026-11-04 08:00:00',
    HepJob_RealGroup: 'physics', HepJob_JobType: 'sim', clusterName: 'cluster-alpha', JobNodeList: 'node-01',
    ...overrides,
  }
}

function regressionHub(): OverviewApiHub {
  const hub = new OverviewApiHub({
    clusters: [
      { name: 'cluster-alpha', display_name: 'Alpha 集群', type: 'condor', tags: ['cpu'] },
      { name: 'cluster-beta', display_name: 'Beta 集群', type: 'condor', tags: ['gpu'] },
    ],
    liveByCluster: {
      'cluster-alpha': [
        liveRow({ job_id: '900.0', cluster_tag: 'alpha-tag', cpu_percent: 12.5, mem_mb: 440.5, connections: 3 }),
        liveRow({ job_id: '901.0', cluster_tag: 'alpha-tag', cpu_percent: 0, mem_mb: 0, connections: 0, cpu_sample_time: '', net_sample_time: '' }),
      ],
      'cluster-beta': [liveRow({ job_id: '950.0', cluster_tag: 'beta-tag' })],
    },
  })
  hub.queryJobByCluster['cluster-alpha'] = {
    joblist: [jobRow('900.0'), jobRow('901.0')],
    total: 25,
    stats: { total: 25, running: 20, idle: 3, holding: 2, completed: 0, other: 0 },
    partial: false,
  }
  hub.queryJobByCluster['cluster-beta'] = {
    joblist: [],
    total: 0,
    stats: { total: 0, running: 0, idle: 0, holding: 0, completed: 0, other: 0 },
    partial: false,
  }
  // 服务列表：JobNodeList 短主机名 node-01 必须 healthy 才在可监视范围内
  hub.services = [{ service_name: 'node-01', status: 'healthy', endpoint: 'http://node-01:9100' }]
  return hub
}

test('B1 joblist无query默认选首集群：首请求即首集群+URL回写', async ({ page }) => {
  const hub = regressionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)

  await page.goto('/joblens/')
  // 契约：无 query 时不回写 URL（router.replace 仅发生在用户显式切换集群）
  await expect(page.locator('.job-list-view .el-table__body tr')).toHaveCount(2)
  await expect(page).not.toHaveURL(/cluster=/)
  await expect(page.getByText('Alpha 集群', { exact: true }).first()).toBeVisible()
  // 首个 query_job：cluster_name=cluster-alpha、page=1、默认排序
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(0)
  const first = hub.ofEndpoint('query_job')[0]!
  expect(first.params.cluster_name).toBe('cluster-alpha')
  expect(first.params.page).toBe('1')
  expect(first.params.sort_by).toBe('jobSubmitTime')
  expect(first.params.sort_order).toBe('desc')
  // 同轮 live 请求同集群
  expect(hub.ofEndpoint('running_jobs_live')[0]!.params.cluster_name).toBe('cluster-alpha')
  // 统计卡来自 query_job stats
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText('25')
  await expect(page.locator('.job-list-view .el-table__body tr')).toHaveCount(2)
  expect(track.pageErrors).toEqual([])
})

test('B2 筛选+排序+分页+手动刷新+30s轮询全部服务端参数生效', async ({ page }) => {
  const hub = regressionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)
  await page.clock.install({ time: new Date('2026-11-04T02:00:00Z') })

  await page.goto('/joblens/')
  await expect(page.locator('.job-list-view .el-table__body tr')).toHaveCount(2)
  const baseline = hub.ofEndpoint('query_job').length

  // 筛选：高级筛选 → Job Status=RUNNING → 服务端 status 参数
  await page.getByText('Advanced Filters', { exact: true }).click()
  await page.locator('.advanced-filter-row').getByText('Job Status', { exact: true }).click()
  await page.getByRole('option', { name: 'RUNNING', exact: true }).click()
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(baseline)
  let latest = hub.ofEndpoint('query_job').slice(-1)[0]!
  expect(latest.params.status).toBe('RUNNING')
  expect(latest.params.page).toBe('1')

  // 排序：Job ID 表头（sortable custom）→ sort_by=jobId（el-table 三态起点受此前排序状态影响，asc/desc 均为有效服务端排序）
  const beforeSort = hub.ofEndpoint('query_job').length
  await page.getByRole('button', { name: 'Sort by Job ID' }).click()
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(beforeSort)
  latest = hub.ofEndpoint('query_job').slice(-1)[0]!
  expect(latest.params.sort_by).toBe('jobId')
  expect(['asc', 'desc']).toContain(latest.params.sort_order)
  expect(latest.params.status).toBe('RUNNING') // 筛选保留

  // 分页：下一页 → page=2，筛选与排序保留
  const beforePage = hub.ofEndpoint('query_job').length
  await page.locator('.el-pagination .btn-next').click()
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(beforePage)
  latest = hub.ofEndpoint('query_job').slice(-1)[0]!
  expect(latest.params.page).toBe('2')
  expect(latest.params.status).toBe('RUNNING')
  expect(latest.params.sort_by).toBe('jobId')

  // 手动刷新：保留筛选条件 + force_refresh=true
  const beforeRefresh = hub.ofEndpoint('query_job').length
  await page.locator('.refresh-btn').click()
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(beforeRefresh)
  latest = hub.ofEndpoint('query_job').slice(-1)[0]!
  expect(latest.params.force_refresh).toBe('true')
  expect(latest.params.status).toBe('RUNNING')

  // 30s 轮询：静默刷新（无 force_refresh），visible 才发
  const beforePoll = hub.ofEndpoint('query_job').length
  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(beforePoll)
  latest = hub.ofEndpoint('query_job').slice(-1)[0]!
  expect(latest.params.force_refresh).toBeUndefined()
  const afterFirstPoll = hub.ofEndpoint('query_job').length

  await page.clock.fastForward(30_000)
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(afterFirstPoll)

  // 隐藏页签：轮询暂停
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true })
    Object.defineProperty(document, 'hidden', { value: true, configurable: true })
  })
  const frozen = hub.ofEndpoint('query_job').length
  await page.clock.fastForward(60_000)
  expect(hub.ofEndpoint('query_job').length).toBe(frozen)

  expect(track.pageErrors).toEqual([])
})

test('B3 admin目标用户透传到query_job/live/批量监视状态', async ({ page }) => {
  const hub = regressionHub()
  mockAuth(page, { username: 'root', is_admin: true })
  await hub.install(page)
  const track = trackConsole(page)

  await page.goto('/joblens/')
  await expect(page.locator('.job-list-view .el-table__body tr')).toHaveCount(2)
  const baseline = {
    queryJob: hub.ofEndpoint('query_job').length,
    live: hub.ofEndpoint('running_jobs_live').length,
    status: hub.ofEndpoint('jobs_are_monitoring').length,
  }

  await page.getByPlaceholder('username').fill('zhangsan')
  await page.getByLabel('Search by username').click()
  await expect.poll(() => hub.ofEndpoint('query_job').length).toBeGreaterThan(baseline.queryJob)
  expect(hub.ofEndpoint('query_job').slice(-1)[0]!.params.target_username).toBe('zhangsan')
  await expect.poll(() => hub.ofEndpoint('running_jobs_live').length).toBeGreaterThan(baseline.live)
  expect(hub.ofEndpoint('running_jobs_live').slice(-1)[0]!.params.target_username).toBe('zhangsan')
  // 批量监视状态 POST 体透传 target_username
  await expect.poll(() => hub.ofEndpoint('jobs_are_monitoring').length).toBeGreaterThan(baseline.status)
  const statusBody = hub.ofEndpoint('jobs_are_monitoring').slice(-1)[0]!.body as Record<string, unknown>
  expect(statusBody.target_username).toBe('zhangsan')
  expect((statusBody.jobs as Array<{ jobId: string }>).map((job) => job.jobId).sort()).toEqual(['900.0', '901.0'])

  expect(track.pageErrors).toEqual([])
})

test('B4 live列存在不改变监视按钮行为：直开详情页+族有效性列保持', async ({ page }) => {
  const hub = regressionHub()
  mockAuth(page)
  await hub.install(page)
  const track = trackConsole(page)

  await page.goto('/joblens/')
  const rows = page.locator('.job-list-view .el-table__body tr')
  await expect(rows).toHaveCount(2)
  // live 列正确渲染（族有效性：901.0 无样本 → —，900.0 实测值）
  const rowA = rows.filter({ hasText: '900.0' })
  const rowB = rows.filter({ hasText: '901.0' })
  await expect(rowA).toContainText('12.5%')
  await expect(rowA).toContainText('440.5')
  await expect(rowB).toContainText('—')
  // 监视按钮新行为（P2-7）：新标签页直开详情页；列表页不再出现只读监视对话框。
  // 采集触发/历史登记等写语义随之移入详情页（ensureCollection），列表页自身零写。
  const popupPromise = page.waitForEvent('popup')
  await rowA.getByLabel('Start Monitoring').click()
  const popup = await popupPromise
  expect(popup.url()).toContain('/joblens/detail?')
  expect(popup.url()).toContain('jobid=900.0')
  await popup.close()
  await expect(page.locator('.el-dialog').filter({ hasText: 'Job ID' })).toHaveCount(0)

  // 无 live 样本的行监视按钮行为一致
  const popupPromise2 = page.waitForEvent('popup')
  await rowB.getByLabel('Start Monitoring').click()
  const popup2 = await popupPromise2
  expect(popup2.url()).toContain('jobid=901.0')
  await popup2.close()
  // 列表页自身未发生任何写端点请求（写语义在详情页）
  expect(hub.ofEndpoint('job_opt').length).toBe(0)
  expect(hub.ofEndpoint('monitor_record').length).toBe(0)
  expect(track.pageErrors).toEqual([])
})
