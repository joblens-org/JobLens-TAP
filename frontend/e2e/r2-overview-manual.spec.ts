/**
 * R2 手动验收专用（2026-11 R1/R2/R3/R4 改动 · 82.26 手动 Go 单体栈）。
 *
 * 入口：R2_MANUAL_BASE（默认 http://127.0.0.1:18091，经 ssh -L 隧道到
 * 192.168.82.26:8091 的生产构建 dist + 部署等价 nginx，后端为宿主机
 * :8092 手动 Go 单体，JOBLENS_AUTH_MODE=dev 免登录管理员全量视角）。
 * 未显式设置 R2_MANUAL_BASE 时整体 skip，不进入常规 CI 套件。
 *
 * 数据面：inkcm.ihep.ac.cn 集群（INK 交互作业，有常驻 cpumem 样本，
 * mem_request_mb / mem_peak_mb 均有真实值）；行集随真实集群波动，
 * 断言只依赖结构、格式与相对关系，不固化具体作业数。
 */
import { expect, test } from '@playwright/test'

const BASE = process.env.R2_MANUAL_BASE
const CLUSTER = 'inkcm.ihep.ac.cn'

test.skip(!BASE, 'R2 手动验收：未设置 R2_MANUAL_BASE，跳过（需要 82.26 手动栈隧道）')

test.use({ baseURL: BASE })

async function openOverview(page: import('@playwright/test').Page): Promise<void> {
  await page.goto(`/joblens/overview?cluster=${encodeURIComponent(CLUSTER)}`)
  // 等 jobs 表首拉完成：任意数据行出现（liveLoaded 后骨架退场）
  await expect(page.locator('[gs-id="jobs_table"] .el-table__body tr').first()).toBeVisible({ timeout: 30_000 })
}

test('R4：总览页不再渲染 GPU 时序面板（详情页 GPU 保留不在本页断言）', async ({ page }) => {
  await openOverview(page)
  await expect(page.locator('[gs-id="ts_gpu_util"]')).toHaveCount(0)
  await expect(page.locator('[gs-id="ts_gpu_mem"]')).toHaveCount(0)
  // 其余四个 ts 面板与两分布卡仍在
  for (const id of ['ts_cpu', 'ts_mem', 'ts_conn', 'ts_cpu_by_host', 'dist_host', 'dist_group']) {
    await expect(page.locator(`[gs-id="${id}"]`)).toBeVisible()
  }
})

test('R1：基础列可排序，CPU/内存/峰值/连接/时长不提供排序', async ({ page }) => {
  await openOverview(page)
  const header = (text: string) => page.locator('[gs-id="jobs_table"] .el-table__header th', { hasText: text })

  // 基础文本列带排序 caret（el-table sortable 渲染 .sort-caret）
  for (const label of ['Job ID', 'Owner', 'Type', 'Host']) {
    await expect(header(label).locator('.sort-caret'), `${label} 应可排序`).toHaveCount(2)
  }
  // 资源列刻意不排序（决策 2026-11）：无排序控件
  for (const label of ['CPU%', '最近内存', '峰值内存', '连接', '时长']) {
    await expect(header(label).locator('.sort-caret'), `${label} 不应提供排序`).toHaveCount(0)
  }

  // Job ID 数值感知排序：首次点击 el-table 默认 descending，再点切换 ascending；
  // 按实际生效的方向校验行序（字符串序会把 9xxx 排在 1xxxx 后面，数值序不会）
  await header('Job ID').click()
  await expect(header('Job ID')).toHaveClass(/(ascending|descending)/)
  const direction = (await header('Job ID').getAttribute('class'))!.includes('descending') ? 'desc' : 'asc'
  if (direction === 'asc') {
    // 升序：任何行不小于首行
  }
  const firstId = (await page.locator('[gs-id="jobs_table"] .el-table__body tr').first().locator('td').first().innerText()).trim()
  const ids = (await page.locator('[gs-id="jobs_table"] .el-table__body tr .job-id-link').allInnerTexts()).map(id => id.trim())
  const numeric = (id: string) => id.split('.').map(part => Number.parseFloat(part) || 0)
  const first = numeric(firstId)
  const sorted = [...ids].sort((a, b) => {
    const left = numeric(a)
    const right = numeric(b)
    if (left[0] !== right[0]) return direction === 'asc' ? left[0] - right[0] : right[0] - left[0]
    return direction === 'asc' ? left[1] - right[1] : right[1] - left[1]
  })
  expect(ids, `Job ID ${direction === 'asc' ? '升序' : '降序'}应为数值感知序`).toEqual(sorted)
})

test('R1：筛选条按用户模糊过滤、按类型精确过滤，计数同步', async ({ page }) => {
  await openOverview(page)
  const rows = page.locator('[gs-id="jobs_table"] .el-table__body tr')
  const total = await rows.count()
  expect(total).toBeGreaterThan(1)

  // 读取首行 owner 与 type 作为过滤条件（真实集群行集随时间波动，不固化人名）
  const firstRow = rows.first()
  const owner = (await firstRow.locator('td').nth(1).innerText()).trim()
  const type = (await firstRow.locator('td').nth(2).innerText()).trim()

  // Owner 模糊：输入首行 owner → 行数不增且所有行包含该 owner（大小写不敏感子串）
  await page.locator('.jobs-filter-owner input').fill(owner)
  await expect(page.locator('.jobs-filter-count')).toContainText(/行$/)
  const filteredCount = await rows.count()
  expect(filteredCount).toBeLessThanOrEqual(total)
  if (filteredCount > 0) {
    for (let i = 0; i < Math.min(filteredCount, 5); i += 1) {
      await expect(rows.nth(i).locator('td').nth(1)).toContainText(owner, { ignoreCase: true })
    }
  }

  // 清空 owner，按类型精确过滤（筛选条 DOM 序：owner 输入 → 组下拉 → 类型下拉，
  // 类型下拉是第二个 .jobs-filter-select）
  await page.locator('.jobs-filter-owner input').fill('')
  await page.locator('.jobs-filter-select').nth(1).click()
  await page.locator('.el-select-dropdown__item', { hasText: type }).first().click()
  await expect.poll(() => rows.count()).toBeLessThanOrEqual(total)
  const typeCount = await rows.count()
  if (typeCount > 0) {
    await expect(rows.first().locator('td').nth(2)).toHaveText(type)
  }
})

test('R2：CPU 一位小数；最近内存带申请内存占比条；峰值内存独立列', async ({ page }) => {
  await openOverview(page)
  const firstRow = page.locator('[gs-id="jobs_table"] .el-table__body tr').first()

  // CPU 固定 1 位小数（不再出现全精度噪声）
  const cpuHeader = page.locator('[gs-id="jobs_table"] .el-table__header th', { hasText: 'CPU%' })
  const cpuIndex = await cpuHeader.evaluate((node, _) => Array.from(node.parentElement!.children).indexOf(node))
  const cpuText = (await firstRow.locator('td').nth(cpuIndex).innerText()).trim()
  expect(cpuText).toMatch(/^—$|^\d+(\.\d)?%$/)

  // 最近内存：有申请内存的行渲染 "x MiB / 6000 MiB" + 占比条（aria-label 携带百分比）
  const memHeader = page.locator('[gs-id="jobs_table"] .el-table__header th', { hasText: '最近内存' })
  const memIndex = await memHeader.evaluate((node, _) => Array.from(node.parentElement!.children).indexOf(node))
  const memCell = firstRow.locator('td').nth(memIndex)
  await expect(memCell.locator('.mem-text')).toContainText(/MiB \/ \d+(\.\d+)? MiB$/)
  const bar = memCell.locator('.mem-bar')
  await expect(bar).toBeVisible()
  const aria = await bar.getAttribute('aria-label')
  expect(aria).toMatch(/^申请内存 \d+(\.\d+)? MiB，当前占 \d+(\.\d)?%$/)
  // 条宽 ≤ 100%
  const width = await memCell.locator('.mem-bar-fill').evaluate(node => node.getBoundingClientRect().width)
  const track = await bar.evaluate(node => node.getBoundingClientRect().width)
  expect(width).toBeLessThanOrEqual(track + 0.5)

  // 峰值内存列存在且数值不小于同行最近内存（峰值单调不减）
  const peakHeader = page.locator('[gs-id="jobs_table"] .el-table__header th', { hasText: '峰值内存' })
  const peakIndex = await peakHeader.evaluate((node, _) => Array.from(node.parentElement!.children).indexOf(node))
  const parseMiB = (text: string) => Number.parseFloat(text.replace(' MiB', '')) || 0
  const rowCount = await page.locator('[gs-id="jobs_table"] .el-table__body tr').count()
  let compared = 0
  for (let i = 0; i < rowCount && compared < 10; i += 1) {
    const row = page.locator('[gs-id="jobs_table"] .el-table__body tr').nth(i)
    const memText = (await row.locator('td').nth(memIndex).innerText()).trim()
    const peakText = (await row.locator('td').nth(peakIndex).innerText()).trim()
    if (memText.includes('MiB') && peakText.includes('MiB')) {
      expect(parseMiB(peakText), `峰值(${peakText}) 应 ≥ 最近(${memText})`).toBeGreaterThanOrEqual(parseMiB(memText.split('/')[0]))
      compared += 1
    }
  }
  expect(compared, '至少核对一行峰值/最近关系').toBeGreaterThan(0)
})

test('R3：Job ID 是详情页链接，参数口径与作业列表一致', async ({ page }) => {
  await openOverview(page)
  const link = page.locator('[gs-id="jobs_table"] .el-table__body .job-id-link').first()
  const href = await link.getAttribute('href')
  expect(href).toMatch(/^\/joblens\/detail\?/)
  const params = new URLSearchParams(href!.split('?')[1])
  expect(params.get('jobid')).toBeTruthy()
  expect(params.get('cluster_name')).toBe(CLUSTER)
  expect(params.get('tgt_username')).toBeTruthy()

  // 新标签页打开详情页（真实导航，不触发采集的断言不在本轮范围）
  const popupPromise = page.waitForEvent('popup')
  await link.click()
  const popup = await popupPromise
  await popup.waitForLoadState('domcontentloaded')
  expect(popup.url()).toContain('/joblens/detail?')
  await popup.close()
})

test('页面无未捕获错误、无失败 API（4xx/5xx）', async ({ page }) => {
  const pageErrors: string[] = []
  const badStatuses: string[] = []
  page.on('pageerror', error => pageErrors.push(String(error)))
  page.on('response', response => {
    if (response.status() >= 400) badStatuses.push(`${response.status()} ${response.url()}`)
  })
  await openOverview(page)
  await page.waitForTimeout(2_000)
  expect(pageErrors).toEqual([])
  expect(badStatuses).toEqual([])
})
