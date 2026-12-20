import { test, expect } from '@playwright/test'

const CLUSTER = process.env.E2E_CLUSTER || 'IHEPCondor'
const JOB = process.env.E2E_JOB || '73992885.0'
const API = '/api/v2'

function collectPageErrors(page: import('@playwright/test').Page): string[] {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(String(error)))
  return errors
}

test('应用启动：/joblens/ 渲染且无未捕获异常', async ({ page }) => {
  const errors = collectPageErrors(page)
  await page.goto('/joblens/')
  await expect(page.locator('#app')).toBeVisible()
  await page.waitForLoadState('networkidle')
  expect(errors, errors.join('\n')).toHaveLength(0)
})

test('前端代理链路：经 vite 代理访问 query_clusters 返回 200', async ({ page }) => {
  await page.goto('/joblens/')
  const response = await page.request.get(`${API}/joblens/query_clusters`)
  expect(response.status()).toBe(200)
  const body = await response.text()
  expect(body).toContain(CLUSTER)
})

test('前端代理链路：query_job（dev 身份）返回 200', async ({ page }) => {
  await page.goto('/joblens/')
  const response = await page.request.get(
    `${API}/joblens/query_job?cluster_name=${encodeURIComponent(CLUSTER)}&page=1&limit=5`,
  )
  expect(response.status()).toBe(200)
})

test('仪表盘路由：页面渲染且 dashboards 经代理返回 200', async ({ page }) => {
  const errors = collectPageErrors(page)
  await page.goto('/joblens/dashboard-layout')
  await expect(page.locator('#app')).toBeVisible()
  const response = await page.request.get(`${API}/joblens/dashboards`)
  expect(response.status()).toBe(200)
  expect(errors, errors.join('\n')).toHaveLength(0)
})

test('详情路由：页面渲染且无未捕获异常', async ({ page }) => {
  const errors = collectPageErrors(page)
  await page.goto(
    `/joblens/detail?cluster_name=${encodeURIComponent(CLUSTER)}&jobId=${encodeURIComponent(JOB)}`,
  )
  await expect(page.locator('#app')).toBeVisible()
  await page.waitForLoadState('networkidle')
  expect(errors, errors.join('\n')).toHaveLength(0)
})

test('登录页可渲染', async ({ page }) => {
  await page.goto('/joblens/login')
  await expect(page.locator('#app')).toBeVisible()
})
