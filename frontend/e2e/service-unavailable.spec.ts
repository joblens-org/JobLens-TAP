import { expect, test } from '@playwright/test'

const DETAIL_URL = '/joblens/detail?jobid=20231.0&tgt_username=wzycc&cluster_name=INKCondor&real_group='

async function mockDetailDependencies(page: import('@playwright/test').Page): Promise<void> {
  await page.route('**/auth/mode', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ auth_mode: 'dev' }),
  }))
  await page.route('**/auth/me', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({
      username: 'dev-user', groups: ['dev-group'], identity: ['admin', 'user'],
      permissions: ['joblens:admin', 'joblens:read', 'joblens:user'], is_admin: true,
    }),
  }))
  await page.route('**/dashboards/job-detail-default', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ status: '200', msg: 'ok', data: null }),
  }))
  await page.route('**/collectors', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ status: '200', msg: 'ok', data: { collectors: [] } }),
  }))
}

test('HTTP 503 shows the global service banner and a retryable detail error', async ({ page }) => {
  await mockDetailDependencies(page)
  await page.route('**/job_is_exist', route => route.fulfill({
    status: 503, contentType: 'application/json', body: JSON.stringify({ status: 'unready' }),
  }))

  await page.goto(DETAIL_URL)

  const banner = page.getByTestId('service-unavailable-banner')
  await expect(banner).toContainText('Service temporarily unavailable')
  await expect(banner).toContainText('Job detail')
  await expect(banner).toContainText('HTTP 503')
  await expect(banner).not.toContainText('/joblens')
  await expect(banner).not.toContainText('http://')

  const empty = page.locator('.invalid-job-container .el-empty__description')
  await expect(empty).toContainText('The service is temporarily unavailable')
  await expect(page.locator('.invalid-job-container')).not.toContainText('Invalid job ID')
})

test('J07 shows the global dependency banner without exposing details', async ({ page }) => {
  await mockDetailDependencies(page)
  await page.route('**/job_is_exist', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ status: 'J07', msg: 'Scheduler temporarily unavailable, please retry', data: null }),
  }))

  await page.goto(DETAIL_URL)

  const banner = page.getByTestId('service-unavailable-banner')
  await expect(banner).toContainText('Job detail')
  await expect(banner).toContainText('backend dependency is down')
  await expect(banner).not.toContainText('Scheduler temporarily unavailable')

  const empty = page.locator('.invalid-job-container .el-empty__description')
  await expect(empty).toContainText('The scheduler is temporarily unavailable')
  await expect(page.locator('.invalid-job-container')).not.toContainText('Invalid job ID')
})
