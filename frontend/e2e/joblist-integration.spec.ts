import { expect, test } from '@playwright/test'

// joblist-integration.spec.ts — 针对真实集成环境（E2E_BACKEND_TARGET 指向
// 82.26 dev 栈）的端到端验证：真实调度器数据 + 真实 jobs_are_monitoring 快照
// 路径 + Agent token 到期展示。仅做查询类操作，不触发采集（不打开 RUNNING
// 作业的详情页）。
//
// 环境变量：
//   E2E_REAL_USER — 被查询的真实生产用户（默认 ruizhang，schedd06 上有
//                   持续的 RUNNING 作业，经 RESTD 核实）
//   E2E_REAL_JOB  — 用于精确搜索的作业号（默认 83682165.0）

const CLUSTER_RAW = 'cm01.ihep.ac.cn, schedd04.ihep.ac.cn'
const REAL_USER = process.env.E2E_REAL_USER || 'ruizhang'
const REAL_JOB = process.env.E2E_REAL_JOB || '83682165.0'

test('真实作业列表：admin 代查渲染 RUNNING 行且状态按钮收敛', async ({ page }) => {
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  // admin 代查：填目标用户并搜索
  const search = page.getByPlaceholder('username')
  await expect(search).toBeVisible()
  await search.fill(REAL_USER)
  await page.keyboard.press('Enter')

  // 等待真实数据行出现（RESTD 跨 6 个 schedd，给足余量）
  const firstRow = page.locator('.el-table__row').first()
  await expect(firstRow).toBeVisible({ timeout: 60_000 })
  await expect(page.locator('.el-table__row')).not.toHaveCount(0)

  // 默认按提交时间倒序，首页多为新提交的 IDLE：加 RUNNING 状态筛选后才是可监视行
  await expect(page.locator('.el-loading-mask')).toHaveCount(0, { timeout: 60_000 })
  await page.locator('.advanced-filter-toggle').click()
  await page.locator('.advanced-filter-row .el-select').first().click()
  await page.locator('.el-select-dropdown__item', { hasText: 'RUNNING' }).first().click()
  await expect(
    page.locator('.el-table__row', { hasText: new RegExp('^\\d+\\.\\d+') }).first(),
  ).toBeVisible({ timeout: 30_000 })

  // RUNNING 行的静态标签：无转圈动画元素（P1-5 回归）
  await expect(page.locator('.loading-spinner')).toHaveCount(0)

  // 批量状态收敛：Operation 列不再有 Querying spinner（P0-1 快照路径应秒级返回）
  await expect(
    page.locator('.el-table__row .operation-buttons .is-loading'),
  ).toHaveCount(0, { timeout: 30_000 })

  // 至少一个可交互（非禁用）监视按钮：蓝色可监视或绿色已监视
  const clickable = page.locator('.el-table__row button[title="Start Monitoring"], .el-table__row button[title="Monitoring"]')
  await expect(clickable.first()).toBeVisible({ timeout: 30_000 })
})

test('JobID 精确搜索：真实作业可定位', async ({ page }) => {
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  const search = page.getByPlaceholder('username')
  await search.fill(REAL_USER)
  await page.keyboard.press('Enter')
  await expect(page.locator('.el-table__row').first()).toBeVisible({ timeout: 60_000 })

  // 展开高级筛选，填 JobID（先等加载遮罩消散，避免点击被拦截）
  await expect(page.locator('.el-loading-mask')).toHaveCount(0, { timeout: 60_000 })
  await page.locator('.advanced-filter-toggle').click()
  await page.getByPlaceholder('Search Job ID').fill(REAL_JOB)
  await page.waitForTimeout(800) // 防抖

  await expect(page.locator('.el-table__row', { hasText: REAL_JOB })).toBeVisible({ timeout: 30_000 })
})

test('Agent API 弹窗：token 到期为本地时间 + 相对描述', async ({ page }) => {
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  await page.getByTestId('agent-api-btn').click()
  const dialog = page.locator('.el-dialog', { hasText: 'Agent Token' })
  await expect(dialog).toBeVisible({ timeout: 30_000 })

  // 等 loadToken 完成（loading 遮罩消失）再分支：避免 Create 按钮在点击中被
  // 「已有 token」视图换掉（元素卸载导致 click 永久等待）
  await expect(dialog.locator('.el-loading-mask')).toHaveCount(0, { timeout: 30_000 })

  const createBtn = dialog.getByTestId('create-agent-token')
  const expiresText = dialog.locator('.expires')
  if (await createBtn.isVisible()) {
    // 空态：创建 dev 用户自己的 token（dev 环境，无副作用）
    await createBtn.click()
  }
  await expect(expiresText).toBeVisible({ timeout: 30_000 })
  // P2-8：格式为「本地绝对时间 (相对描述)」，不再是裸 ISO 串
  await expect(expiresText).toContainText(/\(in \d+ days?\)|\(expires in <1 day\)|\(expired\)/)
  // 轮换/撤销操作存在（单一 locator，避免 strict mode 歧义）
  await expect(dialog.getByTestId('rotate-agent-token')).toBeVisible()
  await expect(dialog.getByTestId('revoke-agent-token')).toBeVisible()
  await expect(dialog.getByTestId('mcp-endpoint')).toHaveValue(
    new URL('/joblens/api/v2/joblens/mcp', page.url()).href
  )
})

test('renew 端到端：dev 身份续期 token，expires_at 前移且不轮换', async ({ page }) => {
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)
  const API = '/api/v2'

  // 取（或建）dev 用户 token；renew 前记录 expires_at
  const before = (await (await page.request.get(`${API}/joblens/agent-token`)).json()).data
  let token = before?.token as string | undefined
  if (!token) {
    const created = (await (await page.request.post(`${API}/joblens/agent-token`)).json()).data
    token = created.token
  }

  const renewResp = await page.request.post(`${API}/agent/${token}/renew`)
  expect(renewResp.status()).toBe(200)
  const body = await renewResp.json()
  expect(body.status).toBe('renewed')
  expect(typeof body.expires_at).toBe('string')

  // 续期不轮换：同 token 仍有效（guide 200），且库中 expires_at == 响应值
  const guideResp = await page.request.get(`${API}/agent/${token}/guide`)
  expect(guideResp.status()).toBe(200)
  const after = (await (await page.request.get(`${API}/joblens/agent-token`)).json()).data
  expect(after.token).toBe(token)
  expect(after.expires_at).toBe(body.expires_at)
})

test('监视图标直开真实作业详情页（新标签页，含 URL 参数）', async ({ page }) => {
  await page.goto(`/joblens/?cluster=${encodeURIComponent(CLUSTER_RAW)}`)

  const search = page.getByPlaceholder('username')
  await search.fill(REAL_USER)
  await page.keyboard.press('Enter')
  await expect(page.locator('.el-table__row').first()).toBeVisible({ timeout: 60_000 })

  // RUNNING 筛选出可监视行，等批量状态收敛出可点击按钮
  await page.locator('.advanced-filter-toggle').click()
  await page.locator('.advanced-filter-row .el-select').first().click()
  await page.locator('.el-select-dropdown__item', { hasText: 'RUNNING' }).first().click()
  const monitorBtn = page
    .locator('.el-table__row button[title="Start Monitoring"], .el-table__row button[title="Monitoring"]')
    .first()
  await expect(monitorBtn).toBeVisible({ timeout: 30_000 })

  const popupPromise = page.waitForEvent('popup')
  await monitorBtn.click()
  const popup = await popupPromise
  await popup.waitForLoadState('domcontentloaded')

  // 直开详情：URL 含 jobid 与集群；列表页不再弹 Job Monitor 对话框
  expect(popup.url()).toContain('/joblens/detail?')
  expect(popup.url()).toMatch(/jobid=\d+\.\d+/)
  expect(popup.url()).toContain('cluster_name=')
  await expect(page.locator('.el-dialog', { hasText: 'Job Monitor' })).toHaveCount(0)
})
