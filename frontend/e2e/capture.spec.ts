import { test, expect } from '@playwright/test'
import { writeFileSync } from 'node:fs'

const CLUSTER = process.env.E2E_CLUSTER || 'IHEPCondor'
const JOB = process.env.E2E_JOB || '73992885.0'
const OUT = process.env.E2E_CAPTURE_OUT || '/tmp/joblens-test/real-bodies.json'

type Capture = { tab: string; url: string; body: unknown }

test('抓取详情页各 tab 的真实 charts[] 请求体', async ({ page }) => {
  const captures: Capture[] = []
  let currentTab = '(initial)'
  const seen: string[] = []

  page.on('request', (req) => {
    if (req.url().includes('/api/') || req.url().includes('/auth/')) {
      seen.push(`${req.method()} ${req.url().replace(/^https?:\/\/[^/]+/, '')}`)
    }
    if (req.method() !== 'POST' || !req.url().includes('/joblens/job_monitor_data/stream')) return
    let body: unknown = null
    try {
      body = req.postDataJSON()
    } catch {
      body = req.postData()
    }
    captures.push({ tab: currentTab, url: req.url(), body })
  })
  page.on('response', async (resp) => {
    if (resp.url().includes('/auth/') || resp.url().includes('/job_monitor_data/stream')) {
      seen.push(`  <- ${resp.status()} ${resp.url().replace(/^https?:\/\/[^/]+/, '')}`)
    }
  })
  page.on('requestfailed', (req) => {
    seen.push(`  !! requestfailed ${req.method()} ${req.url().replace(/^https?:\/\/[^/]+/, '')} :: ${req.failure()?.errorText}`)
  })
  page.on('console', (msg) => {
    if (msg.type() === 'error' || msg.type() === 'warning') seen.push(`console.${msg.type()}: ${msg.text().slice(0, 200)}`)
  })
  page.on('pageerror', (err) => seen.push(`pageerror: ${String(err).slice(0, 200)}`))

  await page.goto(
    `/joblens/detail?cluster_name=${encodeURIComponent(CLUSTER)}&jobid=${encodeURIComponent(JOB)}`,
  )
  await expect(page.locator('#app')).toBeVisible()
  await page.waitForTimeout(6000)
  await page.screenshot({ path: '/tmp/joblens-test/detail-page.png', fullPage: false })
  writeFileSync('/tmp/joblens-test/detail-page.txt', (await page.locator('body').innerText()).slice(0, 4000), 'utf-8')

  const tabTexts = await page.locator('.el-tabs__item').allInnerTexts()
  console.log('tabs =', JSON.stringify(tabTexts))
  for (let i = 0; i < tabTexts.length; i++) {
    const tab = page.locator('.el-tabs__item').nth(i)
    currentTab = `${i}:${tabTexts[i].trim()}`
    await tab.scrollIntoViewIfNeeded().catch(() => {})
    await tab.click({ force: true }).catch(() => {})
    await page.waitForTimeout(4000)
  }

  writeFileSync('/tmp/joblens-test/detail-requests.txt', seen.join('\n'), 'utf-8')
  writeFileSync(OUT, JSON.stringify(captures, null, 2), 'utf-8')
  console.log(`captured ${captures.length} stream request(s) -> ${OUT}`)
  console.log(`--- 观察到 ${seen.length} 条 API 请求, 明细见 detail-requests.txt ---`)
  captures.forEach((c, i) =>
    console.log(
      `  [${i}] tab=${c.tab} charts=${Array.isArray((c.body as { charts?: unknown[] })?.charts) ? (c.body as { charts: unknown[] }).charts.length : 0}`,
    ),
  )
  expect(captures.length).toBeGreaterThan(0)
})
