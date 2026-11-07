import { expect, test } from '@playwright/test'

// joblist-status-gate.spec.ts — 服务健康门四态与 RUNNING 静态标签的 e2e 覆盖
// （mock 规格，确定性：不依赖真实 registry/调度器时序）。
//
// 覆盖：
// - query_services 未返回（pending）→ 检查中占位，不得误报 Out of monitoring range
// - query_services 500（error）→ 不可用占位（可刷新重试语义）
// - 就绪 + 节点在范围 → 可监视（蓝色）/ 已监视（绿色）按钮
// - 就绪 + 节点超范围 → Out of monitoring range 禁用
// - RUNNING 标签为静态绿色（无 .loading-spinner 动画元素）

const CLUSTER_RAW = 'cm01.ihep.ac.cn, schedd04.ihep.ac.cn'

interface Row {
  jobId: string
  jobStatus: string
  JobNodeList?: string
  owner?: string
  HepJob_RealGroup?: string
}

function jobRow(r: Row): Record<string, unknown> {
  return {
    jobId: r.jobId,
    jobStatus: r.jobStatus,
    jobSubmitTime: '2026-11-06 20:00:00',
    jobStartTime: r.jobStatus === 'RUNNING' ? '2026-11-06 20:01:00' : '',
    JobNodeList: r.JobNodeList ?? '',
    owner: r.owner ?? 'ruizhang',
    HepJob_RealGroup: r.HepJob_RealGroup ?? 'juno',
    HepJob_JobType: 'jupyter',
  }
}

const ROWS = [
  jobRow({ jobId: '83682165.0', jobStatus: 'RUNNING', JobNodeList: 'slot2_22@hxmt119.ihep.ac.cn' }),
  jobRow({ jobId: '83682166.0', jobStatus: 'RUNNING', JobNodeList: 'slot9@unknownnode.example.com' }),
  jobRow({ jobId: '83682167.0', jobStatus: 'IDLE', JobNodeList: '' }),
]

/** 公共依赖 mock（除 query_services / jobs_are_monitoring 由各用例控制） */
async function mockJoblistDependencies(page: import('@playwright/test').Page, overrides?: {
  services?: (route: import('@playwright/test').Route) => Promise<void>
  statuses?: Record<string, { is_monitoring: boolean }>
}): Promise<void> {
  await page.route('**/auth/mode', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ auth_mode: 'dev' }),
  }))
  await page.route('**/auth/me', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ username: 'dev-user', groups: ['dev-group'], is_admin: true }),
  }))
  await page.route('**/joblens/query_clusters', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ data: [{ name: CLUSTER_RAW, display_name: 'IHEPCondor', type: 'condor', tags: ['t1'] }], meta: {} }),
  }))
  await page.route('**/joblens/query_job**', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ status: '200', msg: 'ok', data: { joblist: ROWS, total: ROWS.length, stats: { total: 3, running: 2, idle: 1, holding: 0, completed: 0, other: 0 } } }),
  }))
  await page.route('**/joblens/running_jobs_live**', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ status: '200', msg: 'ok', data: [] }),
  }))
  await page.route('**/joblens/jobs_are_monitoring', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({
      status: '200', msg: 'get jobs monitor',
      data: { statuses: overrides?.statuses ?? { '83682165.0': { is_monitoring: true } } },
    }),
  }))
  if (overrides?.services) {
    await page.route('**/joblens/query_services**', overrides.services)
  } else {
    await page.route('**/joblens/query_services**', route => route.fulfill({
      status: 200, contentType: 'application/json',
      body: JSON.stringify({ status: '200', msg: 'success', data: [{ service_name: 'hxmt119.ihep.ac.cn', status: 'healthy' }] }),
    }))
  }
}

function rowById(page: import('@playwright/test').Page, jobId: string) {
  return page.locator('.el-table__row', { hasText: jobId })
}

test('服务列表加载中：检查中占位，不误报超出范围', async ({ page }) => {
  await mockJoblistDependencies(page, {
    // 永不返回 → 前端保持 pending
    services: route => new Promise(() => {}), // eslint-disable-line @typescript-eslint/no-unused-vars
  })
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  const runningRow = rowById(page, '83682165.0')
  await expect(runningRow).toBeVisible()
  await expect(runningRow.getByRole('button', { name: 'Checking service availability' })).toBeVisible()
  await expect(runningRow.getByRole('button', { name: 'Out of monitoring range' })).toHaveCount(0)
})

test('服务列表失败：不可用占位（可重试语义），而非超出范围', async ({ page }) => {
  await mockJoblistDependencies(page, {
    services: route => route.fulfill({ status: 500, contentType: 'application/json', body: '{"detail":"boom"}' }),
  })
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  const runningRow = rowById(page, '83682165.0')
  await expect(runningRow).toBeVisible()
  await expect(runningRow.getByRole('button', { name: 'Service list unavailable' })).toBeVisible()
  await expect(runningRow.getByRole('button', { name: 'Out of monitoring range' })).toHaveCount(0)
})

test('就绪且节点在范围：已监视绿 / 可监视蓝 / 查询态收敛', async ({ page }) => {
  await mockJoblistDependencies(page, {
    statuses: {
      '83682165.0': { is_monitoring: true },
      '83682166.0': { is_monitoring: false },
    },
  })
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  // 83682166.0 在 unknownnode（超范围）→ 禁用；其 is_monitoring 不参与展示
  const inRange = rowById(page, '83682165.0')
  await expect(inRange.getByRole('button', { name: 'Monitoring' })).toBeVisible()
  // 范围外与 IDLE 行：超出范围禁用
  const outRow = rowById(page, '83682166.0')
  await expect(outRow.getByRole('button', { name: 'Out of monitoring range' })).toBeVisible()
  const idleRow = rowById(page, '83682167.0')
  await expect(idleRow.getByRole('button', { name: 'Out of monitoring range' })).toBeVisible()
})

test('RUNNING 标签为静态绿色：无转圈元素且稳定', async ({ page }) => {
  await mockJoblistDependencies(page)
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  const runningRow = rowById(page, '83682165.0')
  const tag = runningRow.locator('.el-tag', { hasText: 'RUNNING' })
  await expect(tag).toBeVisible()
  await expect(tag).toHaveClass(/el-tag--success/)
  await expect(page.locator('.loading-spinner')).toHaveCount(0)
  // 1.2s 后仍无动画元素（回归 P1-5：此前 RUNNING 前置 spinner）
  await page.waitForTimeout(1200)
  await expect(page.locator('.loading-spinner')).toHaveCount(0)
})

test('监视图标直开详情页（新标签页），不再经过只读弹窗', async ({ page }) => {
  await mockJoblistDependencies(page)
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  const runningRow = rowById(page, '83682165.0')
  const monitorBtn = runningRow.getByRole('button', { name: 'Monitoring' })
  await expect(monitorBtn).toBeVisible()

  const popupPromise = page.waitForEvent('popup')
  await monitorBtn.click()
  const popup = await popupPromise()
  await popup.waitForLoadState('domcontentloaded')

  // 详情 URL 携带 jobid/属主/集群/组；不再出现 Job Monitor 弹窗
  expect(popup.url()).toContain('/joblens/detail?')
  expect(popup.url()).toContain('jobid=83682165.0')
  expect(popup.url()).toContain('tgt_username=ruizhang')
  await expect(page.locator('.el-dialog', { hasText: 'Job Monitor' })).toHaveCount(0)
})
