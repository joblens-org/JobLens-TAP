import { expect, test } from '@playwright/test'

test('monitored job note, archive and restore remain visible through the history UI', async ({ page }) => {
  const rows = [{ id: 53, owner: 'dev-user', jobId: '9828915.0', cluster_name: 'IHEPCondor', startTime: '', monitorStartTime: '09-23-2026, 20:45:04', nodeIp: '', user_groups: 'dev-group', note: '', archived: false }]
  const errors: string[] = []
  page.on('pageerror', error => errors.push(String(error)))
  await page.route('**/joblens/auth/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/mode')) return route.fulfill({ json: { auth_mode: 'dev' } })
    if (path.endsWith('/me')) return route.fulfill({ json: { username: 'dev-user', groups: ['dev-group'], is_admin: false, identity: ['user'], permissions: [] } })
    return route.fulfill({ json: { csrf_token: 'test' } })
  })
  await page.route('**/api/v2/joblens/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/user_records')) return route.fulfill({ json: { status: '200', msg: 'ok', data: rows } })
    if (path.endsWith('/note') && route.request().method() === 'PATCH') {
      rows[0]!.note = (route.request().postDataJSON() as { note: string }).note
      return route.fulfill({ json: { status: '200', msg: 'ok', data: { note: rows[0]!.note } } })
    }
    if (path.endsWith('/archive') && route.request().method() === 'PATCH') {
      rows[0]!.archived = (route.request().postDataJSON() as { archived: boolean }).archived
      return route.fulfill({ json: { status: '200', msg: 'ok', data: { archived: rows[0]!.archived } } })
    }
    if (path.endsWith('/query_clusters')) return route.fulfill({ json: { data: [{ name: 'IHEPCondor', display_name: 'IHEPCondor' }], meta: {} } })
    if (path.endsWith('/query_job')) return route.fulfill({ json: { status: '200', data: { joblist: [], total: 0, stats: {} } } })
    return route.fulfill({ json: { status: '200', data: [] } })
  })

  await page.goto('/joblens/')
  await page.getByText('Monitoring / Monitored').click()
  await expect(page.getByRole('button', { name: 'Edit note for 9828915.0' })).toBeVisible()
  await page.getByRole('button', { name: 'Edit note for 9828915.0' }).click()
  await page.getByRole('dialog').getByPlaceholder('Add a note for this monitored job').fill('check output')
  await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click()
  await expect(page.getByRole('row', { name: /9828915.0/ })).toContainText('check output')
  await page.getByRole('button', { name: 'Archive 9828915.0' }).click()
  await expect(page.getByRole('button', { name: 'Archive 9828915.0' })).toHaveCount(0)
  await page.getByText('Archived', { exact: true }).click()
  await expect(page.getByRole('button', { name: 'Restore 9828915.0' })).toBeVisible()
  await page.getByRole('button', { name: 'Restore 9828915.0' }).click()
  await expect(page.getByRole('button', { name: 'Restore 9828915.0' })).toHaveCount(0)
  expect(errors).toEqual([])
})

test('historical detail sends comma-separated groups as distinct routing groups', async ({ page }) => {
  let requestGroups: unknown
  await page.route('**/joblens/auth/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/mode')) return route.fulfill({ json: { auth_mode: 'dev' } })
    if (path.endsWith('/me')) return route.fulfill({ json: { username: 'dev-user', groups: ['dev-group'], is_admin: true, identity: ['admin'], permissions: [] } })
    return route.fulfill({ json: { csrf_token: 'test' } })
  })
  await page.route('**/api/v2/joblens/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/job_is_exist')) {
      requestGroups = (route.request().postDataJSON() as { user_groups: unknown }).user_groups
      return route.fulfill({ json: { status: 'J05', msg: 'stopped', data: { jobId: '9828915.0', owner: 'wzycc', startTime: '2026-09-23 20:40:00', nodeIp: 'node01' } } })
    }
    if (path.endsWith('/job_is_monitoring')) return route.fulfill({ json: { status: '200', data: { is_monitoring: false, first_seen: null, last_seen: null } } })
    if (path.endsWith('/dashboards/job-detail-default')) return route.fulfill({ json: { status: '200', data: null } })
    if (path.endsWith('/collectors')) return route.fulfill({ json: { status: '200', data: { collectors: [] } } })
    return route.fulfill({ json: { status: '200', data: [] } })
  })
  await page.goto('/joblens/detail?jobid=9828915.0&tgt_username=wzycc&cluster_name=IHEPCondor&real_group=juno%2Cu07')
  await expect.poll(() => requestGroups).toEqual(['juno', 'u07'])
  await expect(page.getByText('node01', { exact: true })).toBeVisible()
})

test('stopped job with missing scheduler metadata labels observed time and host', async ({ page }) => {
  await page.route('**/joblens/auth/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/mode')) return route.fulfill({ json: { auth_mode: 'dev' } })
    if (path.endsWith('/me')) return route.fulfill({ json: { username: 'dev-user', groups: ['dev-group'], is_admin: true, identity: ['admin'], permissions: [] } })
    return route.fulfill({ json: { csrf_token: 'test' } })
  })
  await page.route('**/api/v2/joblens/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/job_is_exist')) return route.fulfill({ json: { status: 'J05', msg: 'stopped', data: { jobId: '9828915.0', owner: 'wzycc', startTime: '', nodeIp: '' } } })
    if (path.endsWith('/job_is_monitoring')) return route.fulfill({ json: { status: '200', data: { is_monitoring: true, first_seen: '2026-09-23T12:45:04Z', last_seen: '2026-09-23T12:51:29Z', observed_hosts: ['node-a'] } } })
    if (path.endsWith('/dashboards/job-detail-default')) return route.fulfill({ json: { status: '200', data: null } })
    if (path.endsWith('/collectors')) return route.fulfill({ json: { status: '200', data: { collectors: [] } } })
    return route.fulfill({ json: { status: '200', data: [] } })
  })
  await page.goto('/joblens/detail?jobid=9828915.0&tgt_username=wzycc&cluster_name=IHEPCondor&real_group=juno%2Cu07')
  await expect(page.getByText('First Monitored', { exact: true })).toBeVisible()
  await expect(page.getByText('Observed Node', { exact: true })).toBeVisible()
  await expect(page.getByText('node-a', { exact: true })).toBeVisible()
})
