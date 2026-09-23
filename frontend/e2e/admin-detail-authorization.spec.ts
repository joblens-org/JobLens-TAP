import { expect, test } from '@playwright/test'
import { z } from 'zod'

const JOB_ID = '75155982.0'
const TARGET_USERNAME = 'zhangjq'
const CLUSTER_NAME = 'IHEPCondor'
const USER_GROUP = 'physics'

const requestPayloadSchema = z.object({
  jobId: z.string().optional(),
  cluster_name: z.string().optional(),
  target_username: z.string().optional(),
  user_groups: z.array(z.string()).optional(),
}).readonly()

type RequestPayload = z.infer<typeof requestPayloadSchema>

function detailURL(path: 'detail' | 'debug'): string {
  const query = new URLSearchParams({
    jobid: JOB_ID,
    tgt_username: TARGET_USERNAME,
    cluster_name: CLUSTER_NAME,
    real_group: USER_GROUP,
  })
  return `/joblens/${path}?${query.toString()}`
}

async function capturePayloads(page: import('@playwright/test').Page, endpoint: string): Promise<RequestPayload[]> {
  const payloads: RequestPayload[] = []
  page.on('request', request => {
    if (request.method() !== 'POST' || !request.url().includes(endpoint)) return
    payloads.push(requestPayloadSchema.parse(request.postDataJSON()))
  })
  return payloads
}

async function mockSharedDetailDependencies(page: import('@playwright/test').Page): Promise<void> {
  await page.route('**/joblens/auth/mode', route => route.fulfill({ json: { auth_mode: 'dev' } }))
  await page.route('**/joblens/auth/me', route => route.fulfill({ json: {
    username: 'dev-user', groups: ['dev-group'], identity: ['admin', 'user'],
    permissions: ['joblens:admin', 'joblens:read', 'joblens:user'], is_admin: true,
  } }))
  await page.route('**/api/v2/joblens/dashboards/job-detail-default', route => route.fulfill({ json: {
    status: '200', msg: 'ok', data: null,
  } }))
  await page.route('**/api/v2/joblens/collectors', route => route.fulfill({ json: {
    status: '200', msg: 'success', data: { collectors: [] },
  } }))
  await page.route('**/api/v2/joblens/job_monitor_data/stream', route => route.fulfill({
    status: 200,
    contentType: 'application/x-ndjson',
    body: '{"type":"done","data":{"returned":0,"complete":true,"truncated":false,"stop_reason":"exhausted"}}\n',
  }))
}

test('详情页管理员代查会把目标用户传给监控状态与自动采集', async ({ page }) => {
  // Given
  await mockSharedDetailDependencies(page)
  const monitoringPayloads = await capturePayloads(page, '/joblens/job_is_monitoring')
  const collectPayloads = await capturePayloads(page, '/joblens/job_opt')
  const historyPayloads = await capturePayloads(page, '/joblens/monitor_record')
  await page.route('**/api/v2/joblens/job_is_exist', route => route.fulfill({ json: {
    status: '200', msg: 'job exist', data: [{
      jobId: JOB_ID, owner: TARGET_USERNAME, jobStatus: 'RUNNING',
      jobStartTime: '2026-09-20 10:40:21', JobNodeList: 'slot11@node.example',
    }],
  } }))
  await page.route('**/api/v2/joblens/job_is_monitoring', route => route.fulfill({ json: {
    status: '200', msg: 'get job monitor', data: { is_monitoring: false, time_diff: null },
  } }))
  await page.route('**/api/v2/joblens/job_opt', route => route.fulfill({ json: {
    status: '200', msg: 'collection triggered', data: { status: 'accepted' },
  } }))
  await page.route('**/api/v2/joblens/monitor_record', route => route.fulfill({ json: {
    status: '200', msg: 'Job has been record', data: null,
  } }))

  // When
  await page.goto(detailURL('detail'))
  await expect.poll(() => monitoringPayloads.length).toBeGreaterThan(0)
  await expect.poll(() => collectPayloads.length).toBeGreaterThan(0)
  await expect.poll(() => historyPayloads.length).toBe(1)

  // Then
  expect(monitoringPayloads[0]).toEqual(expect.objectContaining({
    jobId: JOB_ID,
    cluster_name: CLUSTER_NAME,
    target_username: TARGET_USERNAME,
    user_groups: [USER_GROUP],
  }))
  expect(collectPayloads[0]).toEqual(expect.objectContaining({
    jobId: JOB_ID,
    cluster_name: CLUSTER_NAME,
    target_username: TARGET_USERNAME,
    user_groups: [USER_GROUP],
  }))
})

test('管理总览只读查看及刷新详情不会启动采集或写入监控历史', async ({ page }) => {
  await mockSharedDetailDependencies(page)
  const writes: string[] = []
  const reads: Record<string, unknown>[] = []
  const monitoringPayloads = await capturePayloads(page, '/joblens/job_is_monitoring')
  const streamPayloads = await capturePayloads(page, '/joblens/job_monitor_data/stream')
  await page.route('**/api/v2/joblens/job_is_exist', route => {
    reads.push(route.request().postDataJSON())
    return route.fulfill({ json: { status: '200', msg: 'ok', data: [{
      jobId: JOB_ID, owner: TARGET_USERNAME, jobStatus: 'RUNNING',
      jobStartTime: '2026-09-20 10:40:21', JobNodeList: 'slot11@node.example',
    }] } })
  })
  await page.route('**/api/v2/joblens/job_is_monitoring', route => route.fulfill({ json: {
    status: '200', msg: 'ok', data: { is_monitoring: false, time_diff: null },
  } }))
  for (const endpoint of ['job_opt', 'monitor_record']) {
    await page.route(`**/api/v2/joblens/${endpoint}`, route => {
      writes.push(endpoint)
      return route.fulfill({ json: { status: '200', msg: 'ok', data: null } })
    })
  }
  const query = new URLSearchParams({ jobid: JOB_ID, cluster_name: CLUSTER_NAME, target_username: TARGET_USERNAME, real_group: USER_GROUP, observe_only: '1' })
  await page.goto(`/joblens/detail?${query}`)
  await expect(page.locator('.job-id-value')).toHaveText(JOB_ID)
  await expect(page.locator('.el-loading-mask')).toHaveCount(0)
  expect(writes).toEqual([])
  await expect.poll(() => streamPayloads.length).toBeGreaterThan(0)
  await page.getByTestId('full-range-btn').click()
  await expect.poll(() => monitoringPayloads.length).toBeGreaterThan(0)
  await expect(page.getByTestId('observe-only-banner')).toBeVisible()
  await page.reload()
  await expect(page.locator('.job-id-value')).toHaveText(JOB_ID)
  await expect(page.locator('.el-loading-mask')).toHaveCount(0)
  await expect.poll(() => streamPayloads.length).toBeGreaterThan(1)
  expect(reads.length).toBeGreaterThan(1)
  for (const payload of [...reads, ...monitoringPayloads, ...streamPayloads]) {
    expect(payload).toMatchObject({ jobId: JOB_ID, cluster_name: CLUSTER_NAME, target_username: TARGET_USERNAME, user_groups: [USER_GROUP] })
  }
  expect(writes).toEqual([])
})

test('调试页管理员代查会把目标用户传给手动采集', async ({ page }) => {
  // Given
  await mockSharedDetailDependencies(page)
  const collectPayloads = await capturePayloads(page, '/joblens/job_opt')
  await page.route('**/api/v2/joblens/job_opt', route => route.fulfill({ json: {
    status: '200', msg: 'collection triggered', data: { status: 'accepted' },
  } }))

  // When
  await page.goto(detailURL('debug'))
  await page.getByRole('button', { name: 'Collect' }).click()
  await expect.poll(() => collectPayloads.length).toBeGreaterThan(0)

  // Then
  expect(collectPayloads[0]).toEqual(expect.objectContaining({
    jobId: JOB_ID,
    cluster_name: CLUSTER_NAME,
    target_username: TARGET_USERNAME,
    user_groups: [USER_GROUP],
  }))
})
