import { expect, test, type Page } from '@playwright/test'

test.use({ timezoneId: 'Europe/Paris' })

async function mockAuth(page: Page) {
  await page.route('**/joblens/auth/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/mode')) return route.fulfill({ json: { auth_mode: 'dev' } })
    if (path.endsWith('/me')) return route.fulfill({ json: { username: 'alice', groups: ['group-a'], is_admin: false, identity: ['user'], permissions: [] } })
    return route.fulfill({ json: { csrf_token: 'test' } })
  })
}

for (const { name, day, offset } of [
  { name: 'summer', day: '2026-08-23', offset: '+02:00' },
  { name: 'winter', day: '2026-01-15', offset: '+01:00' },
]) {
  test(`job list sends Paris ${name} offsets for submit and start filters`, async ({ page }) => {
    let params = new URLSearchParams()
    await mockAuth(page)
    await page.route('**/api/v2/joblens/**', route => {
      const url = new URL(route.request().url())
      if (url.pathname.endsWith('/query_clusters')) return route.fulfill({ json: { data: [{ name: 'cluster-a', display_name: 'Cluster A' }], meta: {} } })
      if (url.pathname.endsWith('/query_job')) {
        params = url.searchParams
        return route.fulfill({ json: { status: '200', data: { joblist: [], total: 0, stats: {} } } })
      }
      return route.fulfill({ json: { status: '200', data: [] } })
    })
    await page.goto('/joblens/')
    await page.getByText('Advanced Filters', { exact: true }).click()
    for (const [label, prefix] of [['Submit', 'submit_time'], ['Start', 'start_time']] as const) {
      await page.getByPlaceholder(`${label} From`, { exact: true }).fill(`${day} 04:00:00`)
      await page.getByPlaceholder(`${label} To`, { exact: true }).fill(`${day} 07:00:00`)
      await page.getByPlaceholder(`${label} To`, { exact: true }).press('Enter')
      await expect.poll(() => params.get(`${prefix}_start`)).toBe(`${day}T04:00:00${offset}`)
      await expect.poll(() => params.get(`${prefix}_end`)).toBe(`${day}T07:00:00${offset}`)
    }
  })
}

test('recent Beijing job start is parsed correctly in Paris before querying detail', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-08-23T04:30:00Z'))
  await mockAuth(page)
  let window: { start_time?: string; end_time?: string } = {}
  await page.route('**/api/v2/joblens/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/job_is_exist')) return route.fulfill({ json: { status: '200', data: [{ jobId: '123.0', owner: 'alice', jobStatus: 'RUNNING', jobStartTime: '2026-08-23 12:10:00' }] } })
    if (path.endsWith('/job_is_monitoring')) return route.fulfill({ json: { status: '200', data: { is_monitoring: true, first_seen: null, last_seen: null } } })
    if (path.endsWith('/dashboards/job-detail-default')) return route.fulfill({ json: { status: '200', data: null } })
    if (path.endsWith('/collectors')) return route.fulfill({ json: { status: '200', data: { collectors: [] } } })
    if (path.endsWith('/job_monitor_data/stream')) {
      window = route.request().postDataJSON()
      return route.fulfill({ contentType: 'application/x-ndjson', body: '{"type":"done"}\n' })
    }
    return route.fulfill({ json: { status: '200', data: [] } })
  })
  await page.goto('/joblens/detail?jobid=123.0&cluster_name=cluster-a&observe_only=1')
  await expect.poll(() => window.start_time).toBe('2026-08-23T04:10:00.000Z')
  expect(Date.parse(window.end_time!) - Date.parse(window.start_time!)).toBe(20 * 60 * 1000)
  await expect(page.locator('.time-range-picker input').first()).toHaveValue('2026-08-23 06:10:00')
})
