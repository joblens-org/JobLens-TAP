import { expect, test, type Page } from '@playwright/test'
import type { AdminJob, AdminNode, AdminOverview, BatchItem, CollectionBatch } from '../src/api/admin'

test.setTimeout(30_000)

const createdAt = '2026-09-23T01:00:00Z'
const nodes: AdminNode[] = [{
  id: 'registered-1', hostname: 'registered.example', cluster_names: ['cluster-a'], tags: ['cpu'], status: 'online', config_match: 'matched', scheduler_state: 'ready',
  hardware: { cpu_model: 'AMD EPYC', cpu_arch: 'x86_64', physical_cores: 32, threads: 64, memory_bytes: 137438953472, system_memory_bytes: null, gpus: [], source: 'inventory' },
  running_jobs: 1, last_sample_at: null, collection_status: 'no_samples', diagnostics: { rpc: { status: 'ok' }, collectors: { status: 'ok', data: { collectors: [] } }, writers: { status: 'unavailable', error: '接口不可用' } },
}, {
  id: 'registered-2', hostname: 'unknown.example', cluster_names: ['cluster-a'], tags: ['gpu'], status: 'unknown', config_match: 'missing',
  hardware: { cpu_model: '', cpu_arch: '', physical_cores: null, threads: null, memory_bytes: null, system_memory_bytes: null, gpus: null, source: 'unknown' },
  running_jobs: 0, last_sample_at: null, collection_status: 'unknown', diagnostics: { rpc: { status: 'unknown' }, collectors: { status: 'unknown' }, writers: { status: 'unknown' } },
}]
const jobs: AdminJob[] = [{
  key: 'a-123', job_id: '123.0', cluster_name: 'cluster-a', cluster_type: 'condor', tag: 'cpu', owner: 'alice', status: 'RUNNING', submitted_at: createdAt,
  hepjob_job_type: 'sim', hepjob_real_group: 'juno',
  nodes: ['registered.example', 'outside.example'], node_refs: [
    { hostname: 'registered.example', node_id: 'registered-1', in_scope: true, collectors: { proc: { registration: 'missing', sample_status: 'no_samples' } } },
    { hostname: 'outside.example', in_scope: false, collectors: {} },
  ], metrics: { cpu_cores: 2, rss_bytes: 1048576, io_bytes_per_second: 2048 }, batch_eligible: true,
}]
const overview: AdminOverview = {
  generated_at: createdAt, clusters: [{ name: 'cluster-a', display_name: '测试集群', type: 'condor', tags: ['cpu', 'gpu'] }], collectors: ['proc'], nodes, jobs, sources: [{ cluster_name: 'cluster-a', tag: 'cpu', status: 'ok', complete: true }],
  summary: { registered_nodes: 2, config_known_nodes: 1, physical_cores: 32, threads: 64, memory_bytes: 137438953472, system_memory_bytes: null, gpu_count: 0, status_counts: { online: 1, unknown: 1 }, cpu_models: { 'AMD EPYC': 1 }, gpu_models: {}, job_status_counts: { RUNNING: 1 }, user_counts: { alice: 1 }, in_scope_instances: 1, sampled_instances: 0, coverage_complete: true },
  top: { cpu: jobs, rss: jobs, io: jobs },
}

test('实验组直链在首屏打开作业检索并折叠来源详情', async ({ page }) => {
  await setup(page)
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.route('**/api/v2/joblens/admin/overview*', route => route.fulfill({ json: { data: {
    ...overview,
    sources: Array.from({ length: 5 }, (_, i) => ({ cluster_name: 'cluster-a', tag: `scheduler${i}`, status: 'partial', complete: false, error: `来源${i}故障` })),
    summary: { ...overview.summary, coverage_complete: false },
  }, meta: {} } }))
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  const jobTab = page.getByRole('tab', { name: '作业检索' })
  await expect(jobTab).toHaveAttribute('aria-selected', 'true')
  const panelId = await jobTab.getAttribute('aria-controls')
  expect(panelId).toBeTruthy()
  await expect(page.locator(`#${panelId}`)).toContainText('查询作业', { timeout: 2_000 })
  await expect(page.getByRole('combobox', { name: '集群', exact: true })).toBeVisible({ timeout: 2_000 })
  await expect(page.getByLabel('HepJob_RealGroup', { exact: true })).toHaveValue('juno')
  await expect(page.getByTestId('admin-job-table')).toBeInViewport({ ratio: 0.1 })
  await expect(page.getByTestId('admin-node-table')).toHaveCount(0)
  await expect(page.getByText('5 个数据源异常或不完整')).toBeVisible()
  await expect(page.getByText('来源0故障')).not.toBeVisible()
  await page.screenshot({ path: '/tmp/joblens-admin-ux-search.png', fullPage: true })
  await page.getByText('5 个数据源异常或不完整').click()
  await expect(page.getByText('来源0故障')).toBeVisible()
})

test('窄屏下作业检索保持页面宽度并可提交条件', async ({ page }) => {
  await setup(page)
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  await expect(page.getByLabel('HepJob_RealGroup', { exact: true })).toHaveValue('juno')
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
  await page.getByLabel('HepJob_JobType', { exact: true }).fill('sim')
  await page.getByRole('button', { name: '查询作业', exact: true }).click()
  await expect(page.getByTestId('admin-job-table')).toContainText('123.0')
})

test('作业检索默认暂停轮询，主动开启后仅在页面可见时刷新', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  let reads = 0
  await page.route('**/api/v2/joblens/admin/overview*', route => {
    reads++
    return route.fulfill({ json: { data: overview, meta: {} } })
  })
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  await expect(page.getByTestId('admin-job-table')).toBeVisible()
  expect(reads).toBe(1)
  await page.clock.fastForward(90_000)
  expect(reads).toBe(1)
  await page.locator('.header-actions .el-switch').click()
  await page.clock.fastForward(60_001)
  await expect.poll(() => reads).toBe(2)
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await page.clock.fastForward(120_000)
  expect(reads).toBe(2)
})

test('开启作业自动刷新后从开启时刻计满 60 秒', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  let reads = 0
  await page.route('**/api/v2/joblens/admin/overview*', route => {
    reads++
    return route.fulfill({ json: { data: overview, meta: {} } })
  })
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  await expect(page.getByTestId('admin-job-table')).toBeVisible()
  await page.clock.fastForward(15_000)
  await page.locator('.header-actions .el-switch').click()
  await page.clock.fastForward(59_999)
  expect(reads).toBe(1)
  await page.clock.fastForward(1)
  await expect.poll(() => reads).toBe(2)
})

test('作业表在常见桌面宽度下无需横向滚动，展开行仍可查看完整身份', async ({ page }) => {
  await setup(page)
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  const table = page.getByTestId('admin-job-table')
  await expect(table.getByRole('link', { name: '只读查看' })).toBeVisible()
  const sizes = await table.locator('.el-scrollbar__wrap').first().evaluate(element => ({ content: element.scrollWidth, viewport: element.clientWidth }))
  expect(sizes.content).toBeLessThanOrEqual(sizes.viewport + 1)
  await table.locator('.el-table__expand-icon').first().click()
  await expect(table.getByText('提交时间')).toBeVisible()
  await expect(table.getByText('调度器标签')).toBeVisible()
})

test('资源排名仅在管理员展开时渲染，关闭后不占用页面空间', async ({ page }) => {
  await setup(page)
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  await expect(page.getByTestId('admin-job-table').getByRole('link', { name: '只读查看' })).toBeVisible()
  await expect(page.locator('.ranking-details h3')).toHaveCount(0)
  await page.getByText('查看当前结果的 CPU、RSS 和 I/O 排名').click()
  await expect(page.getByRole('heading', { name: 'CPU 前 10' })).toBeVisible()
  await page.getByText('查看当前结果的 CPU、RSS 和 I/O 排名').click()
  await expect(page.locator('.ranking-details h3')).toHaveCount(0)
})

test('ClassAd 筛选提交后查询上游，自动刷新及节点详情保留条件，重置后恢复全部作业', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  const list: AdminJob[] = [jobs[0]!, { ...jobs[0]!, key: 'a-124', job_id: '124.0', hepjob_real_group: 'other' }, { ...jobs[0]!, key: 'a-125', job_id: '125.0', hepjob_job_type: 'analysis' }]
  const queries: URLSearchParams[] = []
  const writes: string[] = []
  page.on('request', request => {
    if (request.method() === 'POST' && request.url().includes('/admin/')) writes.push(request.url())
  })
  await page.route('**/api/v2/joblens/admin/overview*', route => {
    const query = new URL(route.request().url()).searchParams
    queries.push(query)
    const selected = list.filter(job => (!query.get('hepjob_job_type') || job.hepjob_job_type === query.get('hepjob_job_type')) && (!query.get('hepjob_real_group') || job.hepjob_real_group === query.get('hepjob_real_group')))
    return route.fulfill({ json: { data: { ...overview, jobs: selected }, meta: {} } })
  })
  let nodeQuery: URLSearchParams | undefined
  await page.route('**/api/v2/joblens/admin/nodes/registered-1*', route => {
    nodeQuery = new URL(route.request().url()).searchParams
    return route.fulfill({ json: { data: { ...nodes[0], jobs }, meta: {} } })
  })
  await page.goto('/joblens/admin/overview')
  await page.getByRole('tab', { name: '作业检索' }).click()
  await expect(page.getByLabel('HepJob_JobType', { exact: true })).toBeVisible({ timeout: 2_000 })
  const table = page.getByTestId('admin-job-table')
  await expect(table.getByRole('link', { name: '只读查看' })).toHaveCount(3)
  await page.getByRole('combobox', { name: '集群', exact: true }).press('Enter')
  await page.getByRole('option', { name: '测试集群' }).click()
  await expect.poll(() => queries.length).toBe(2)
  await page.getByLabel('选择作业 123.0').check()
  await page.getByLabel('HepJob_JobType', { exact: true }).fill(' sim ')
  await page.getByLabel('HepJob_RealGroup', { exact: true }).fill('juno')
  expect(queries).toHaveLength(2)
  await page.getByRole('button', { name: '查询作业', exact: true }).click()
  await expect(table.getByRole('link', { name: '只读查看' })).toHaveCount(1)
  expect(queries.at(-1)?.get('hepjob_job_type')).toBe('sim')
  expect(queries.at(-1)?.get('hepjob_real_group')).toBe('juno')
  await expect(table).toContainText('sim')
  await expect(table).toContainText('juno')
  await expect(table.getByRole('link', { name: '只读查看' })).toHaveAttribute('href', /real_group=cpu/)
  await expect(page.getByLabel('选择作业 123.0')).not.toBeChecked()
  await expect(page.getByTestId('admin-node-table')).toHaveCount(0)
  await expect(page).toHaveURL(/hepjob_job_type=sim/)
  const beforeRefresh = queries.length
  await page.clock.fastForward(30_001)
  expect(queries).toHaveLength(beforeRefresh)
  await page.locator('.header-actions .el-switch').click()
  await page.clock.fastForward(60_001)
  await expect.poll(() => queries.length).toBe(beforeRefresh + 1)
  expect(queries.at(-1)?.get('hepjob_real_group')).toBe('juno')
  await page.getByRole('tab', { name: '资源总览' }).click()
  await page.getByTestId('admin-node-table').locator('tr').filter({ hasText: 'registered.example' }).getByRole('button', { name: '诊断' }).click()
  await expect(page.getByRole('dialog', { name: '节点配置与诊断' }).getByRole('heading', { name: 'registered.example' })).toBeVisible()
  expect(nodeQuery?.get('hepjob_job_type')).toBe('sim')
  expect(nodeQuery?.get('hepjob_real_group')).toBe('juno')
  await page.getByRole('dialog', { name: '节点配置与诊断' }).getByRole('button', { name: /Close|关闭此对话框/ }).click()
  await page.getByRole('tab', { name: '作业检索' }).click()
  await page.getByRole('button', { name: '清空作业条件' }).click()
  await expect(table.getByRole('link', { name: '只读查看' })).toHaveCount(3)
  await expect(page.getByLabel('HepJob_JobType', { exact: true })).toHaveValue('')
  expect(queries.at(-1)?.has('hepjob_job_type')).toBe(false)
  expect(queries.at(-1)?.has('hepjob_real_group')).toBe(false)
  expect(writes).toEqual([])
})

test('ClassAd 筛选链接和整页刷新从第一次请求起保留条件', async ({ page }) => {
  await setup(page)
  const queries: URLSearchParams[] = []
  await page.route('**/api/v2/joblens/admin/overview*', route => {
    queries.push(new URL(route.request().url()).searchParams)
    return route.fulfill({ json: { data: overview, meta: {} } })
  })
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_job_type=sim&hepjob_real_group=juno')
  await expect(page.getByTestId('admin-job-table').getByRole('link', { name: '只读查看' })).toHaveCount(1)
  expect(queries[0]?.get('hepjob_job_type')).toBe('sim')
  expect(queries[0]?.get('hepjob_real_group')).toBe('juno')
  await page.reload()
  await expect(page.getByLabel('HepJob_JobType', { exact: true })).toHaveValue('sim')
  await expect.poll(() => queries.length).toBe(2)
  expect(queries.every(query => query.get('hepjob_job_type') === 'sim' && query.get('hepjob_real_group') === 'juno')).toBe(true)
})

for (const overviewPath of ['/joblens/admin/overview', '/joblens/admin/overview/']) {
  test(`同页导航与浏览器返回同步 ClassAd 条件并撤销旧作业选择（${overviewPath}）`, async ({ page }) => {
    await setup(page)
    const queries: URLSearchParams[] = []
    await page.route('**/api/v2/joblens/admin/overview*', route => {
      queries.push(new URL(route.request().url()).searchParams)
      return route.fulfill({ json: { data: overview, meta: {} } })
    })
    await page.goto(`${overviewPath}?cluster_name=cluster-a&hepjob_job_type=sim&hepjob_real_group=juno`)
    await page.getByLabel('选择作业 123.0').check()
    await page.locator('.user-info').click()
    await page.getByRole('menuitem', { name: '资源与作业总览' }).click()
    await expect(page.getByRole('tab', { name: '资源总览' })).toHaveAttribute('aria-selected', 'true')
    await page.getByRole('tab', { name: '作业检索' }).click()
    await expect(page.getByLabel('HepJob_JobType', { exact: true })).toHaveValue('', { timeout: 2_000 })
    await expect(page.getByLabel('HepJob_RealGroup', { exact: true })).toHaveValue('')
    await expect.poll(() => queries.length).toBe(2)
    expect(queries[1]?.has('hepjob_job_type')).toBe(false)
    expect(queries[1]?.has('hepjob_real_group')).toBe(false)
    await expect(page.getByLabel('选择作业 123.0')).not.toBeChecked()
    await expect(page.getByLabel('选择作业 123.0')).toBeDisabled()
    await page.goBack()
    await expect(page.getByLabel('HepJob_JobType', { exact: true })).toHaveValue('sim')
    await expect(page.getByLabel('HepJob_RealGroup', { exact: true })).toHaveValue('juno')
    await expect.poll(() => queries.length).toBe(3)
    expect(queries[2]?.get('hepjob_job_type')).toBe('sim')
    expect(queries[2]?.get('hepjob_real_group')).toBe('juno')
    await expect(page.getByLabel('选择作业 123.0')).not.toBeChecked()
  })
}

async function setup(page: Page, isAdmin = true) {
  await page.route('**/joblens/auth/mode', route => route.fulfill({ json: { auth_mode: 'passwd' } }))
  await page.route('**/joblens/auth/me', route => route.fulfill({ json: { username: 'admin', groups: [], identity: isAdmin ? ['admin'] : ['user'], permissions: [], is_admin: isAdmin } }))
  await page.route('**/joblens/auth/csrf', route => route.fulfill({ json: { csrf_token: 'csrf-test-token' } }))
  await page.route('**/api/v2/joblens/admin/overview*', route => route.fulfill({ json: { data: overview, meta: {} } }))
  await page.route('**/api/v2/joblens/admin/collection-batches', route => route.fulfill({ json: { data: { items: [] }, meta: {} } }))
  await page.route('**/api/v2/joblens/admin/nodes/registered-1', route => route.fulfill({ json: { data: { ...nodes[0], jobs }, meta: {} } }))
  await page.route('**/api/v2/joblens/dashboards/job-detail-default', route => route.fulfill({ json: { status: '200', msg: 'ok', data: null } }))
  await page.route('**/api/v2/joblens/collectors', route => route.fulfill({ json: { status: '200', msg: 'ok', data: { collectors: [] } } }))
}

test('注册节点总览、筛选和只读链接保持范围与未知配置语义', async ({ page }) => {
  await setup(page)
  await page.goto('/joblens/admin/overview')
  await expect(page.getByRole('heading', { name: '资源与作业总览' })).toBeVisible()
  const nodeTable = page.getByTestId('admin-node-table')
  await expect(nodeTable.getByText('registered.example', { exact: true })).toBeVisible()
  await expect(nodeTable.locator('tr').filter({ hasText: 'registered.example' })).toContainText('x86_64')
  await expect(nodeTable.getByText('unknown.example', { exact: true })).toBeVisible()
  await expect(nodeTable.getByText('outside.example', { exact: true })).toHaveCount(0)
  await expect(nodeTable.locator('tr').filter({ hasText: 'unknown.example' })).toContainText('未知')
  await page.getByLabel('最低内存（GiB）').fill('64')
  await expect(nodeTable.getByText('unknown.example', { exact: true })).toHaveCount(0)
  await expect(page.getByTestId('registered-nodes')).toHaveText('1')
  await page.getByRole('tab', { name: '作业检索' }).click()
  await expect(page.getByTestId('admin-job-table').getByRole('link', { name: '只读查看' })).toHaveAttribute('href', /target_username=alice.*observe_only=1/)
  await page.getByRole('tab', { name: '资源总览' }).click()
  await nodeTable.getByRole('button', { name: '诊断' }).click()
  await expect(page.getByText('接口不可用', { exact: true })).toBeVisible()
  await page.waitForFunction(() => !document.querySelector('[class*="-enter-active"], [class*="-leave-active"]'))
  await page.screenshot({ path: '/tmp/joblens-admin-work/admin-node-drawer.png' })
  await page.getByRole('button', { name: /Close|关闭此对话框/ }).click()
  await page.getByRole('button', { name: '重置筛选' }).click()
  await page.evaluate(() => window.scrollTo(0, 0))
  await page.waitForFunction(() => !document.querySelector('[class*="-enter-active"], [class*="-leave-active"]'))
  await page.screenshot({ path: '/tmp/joblens-admin-work/admin-overview.png', fullPage: true })
})

test('从资源筛选切到作业检索时展示节点范围限制并可一键清除', async ({ page }) => {
  await setup(page)
  await page.goto('/joblens/admin/overview')
  await page.getByLabel('最低内存（GiB）').fill('256')
  await page.getByRole('tab', { name: '作业检索' }).click()
  await expect(page.getByText('作业还受节点规格或已选节点的范围限制。')).toBeVisible()
  await expect(page.getByTestId('admin-job-table').getByRole('link', { name: '只读查看' })).toHaveCount(0)
  await page.getByRole('button', { name: '清除节点条件' }).click()
  await expect(page.getByTestId('admin-job-table').getByRole('link', { name: '只读查看' })).toBeVisible()
})

test('资源视图显示仍在生效的作业条件并允许清除', async ({ page }) => {
  await setup(page)
  await page.goto('/joblens/admin/overview?cluster_name=cluster-a&hepjob_real_group=juno')
  await page.getByLabel('作业用户').fill('other')
  await page.getByRole('tab', { name: '资源总览' }).click()
  await expect(page.getByText('当前作业统计范围：')).toBeVisible({ timeout: 2_000 })
  await expect(page.getByText('实验组 juno')).toBeVisible()
  await expect(page.getByText('用户 other')).toBeVisible()
  await page.getByRole('button', { name: '清除作业条件' }).click()
  await expect(page.getByText('当前作业统计范围：')).toHaveCount(0)
  await expect(page.getByTestId('registered-nodes')).toHaveText('2')
})

test('资源页清除作业条件时保留已选的节点标签', async ({ page }) => {
  await setup(page)
  await page.goto('/joblens/admin/overview')
  await page.getByRole('combobox', { name: '标签', exact: true }).press('Enter')
  await page.getByRole('option', { name: 'cpu', exact: true }).click()
  await expect(page.getByTestId('registered-nodes')).toHaveText('1')
  await page.getByRole('tab', { name: '作业检索' }).click()
  await page.getByLabel('作业用户').fill('other')
  await page.getByRole('tab', { name: '资源总览' }).click()
  await page.getByRole('button', { name: '清除作业条件' }).click()
  await expect(page.getByTestId('registered-nodes')).toHaveText('1')
  await expect(page.getByTestId('admin-node-table')).not.toContainText('unknown.example')
})

test('多节点批次先预览范围外跳过项，明确提交后重试复用幂等键并保留服务器历史', async ({ page }) => {
  await setup(page)
  const writes: { body: Record<string, unknown>, csrf: string | undefined }[] = []
  let saved: CollectionBatch | null = null
  const items: BatchItem[] = jobs[0]!.node_refs.map(ref => ({ job_id: '123.0', tag: 'cpu', submitted_at: createdAt, owner: 'alice', hostname: ref.hostname, node_id: ref.node_id, collectors: ref.in_scope ? ['proc'] : [], status: ref.in_scope ? 'ready' : 'out_of_scope', message: ref.in_scope ? '将在注册节点启动采集' : '节点不在服务注册表，已跳过' }))
  await page.route('**/api/v2/joblens/admin/collection-batches/preview', route => route.fulfill({ json: { data: { cluster_name: 'cluster-a', items }, meta: {} } }))
  await page.route('**/api/v2/joblens/admin/collection-batches', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { data: { items: saved ? [saved] : [] }, meta: {} } })
    writes.push({ body: route.request().postDataJSON(), csrf: route.request().headers()['x-csrf-token'] })
    if (writes.length === 1) return route.fulfill({ status: 503, json: { detail: '临时不可用，请重试' } })
    saved = { id: 'batch-1', cluster_name: 'cluster-a', actor: 'admin', created_at: createdAt, updated_at: createdAt, status: 'completed', items: items.map(item => item.node_id ? { ...item, status: 'sampled', sampled_at: createdAt } : item) }
    return route.fulfill({ status: 202, json: { data: saved, meta: {} } })
  })
  await page.route('**/api/v2/joblens/admin/collection-batches/batch-1', route => route.fulfill({ json: { data: saved, meta: {} } }))
  await page.goto('/joblens/admin/overview')
  await page.getByRole('combobox', { name: '集群', exact: true }).press('Enter')
  await page.getByRole('option', { name: '测试集群' }).click()
  await page.getByRole('tab', { name: '作业检索' }).click()
  await page.getByLabel('选择作业 123.0').check()
  await page.getByRole('button', { name: '预览批量采集' }).click()
  await expect(page.getByText('节点不在服务注册表，已跳过')).toBeVisible()
  expect(writes).toHaveLength(0)
  await page.getByRole('button', { name: '确认提交采集' }).click()
  await expect(page.getByText('临时不可用，请重试')).toBeVisible()
  await page.getByRole('button', { name: '确认提交采集' }).click()
  await expect(page.getByTestId('batch-status')).toContainText('已完成')
  expect(writes).toHaveLength(2)
  expect(writes[0]!.body).toEqual(writes[1]!.body)
  expect(writes[1]!.csrf).toBe('csrf-test-token')
  expect(writes[1]!.body).toMatchObject({ cluster_name: 'cluster-a', jobs: [{ tag: 'cpu', job_id: '123.0', submitted_at: createdAt }], idempotency_key: expect.any(String) })
  expect(writes[1]!.body).not.toHaveProperty('nodes')
  await page.reload()
  await page.getByRole('button', { name: '批次历史' }).click()
  await expect(page.getByRole('button', { name: 'batch-1' })).toBeVisible()
})

test('非管理员没有管理菜单且不能访问管理路由', async ({ page }) => {
  await setup(page, false)
  let overviewReads = 0
  page.on('request', request => { if (request.url().includes('/api/v2/joblens/admin/overview')) overviewReads++ })
  await page.goto('/joblens/admin/overview')
  await expect(page).toHaveURL(/\/login\?next=/)
  expect(overviewReads).toBe(0)
  await page.goto('/joblens/detail?jobid=invalid')
  await page.locator('.user-info').click()
  await expect(page.getByRole('menuitem', { name: '资源与作业总览' })).toHaveCount(0)
})

test('隐藏页面停止总览刷新，重新可见后恢复', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  let reads = 0
  await page.route('**/api/v2/joblens/admin/overview*', route => {
    reads++
    return route.fulfill({ json: { data: overview, meta: {} } })
  })
  await page.goto('/joblens/admin/overview')
  await expect(page.getByTestId('registered-nodes')).toHaveText('2')
  expect(reads).toBe(1)
  await page.clock.fastForward(30_001)
  await expect.poll(() => reads).toBe(2)
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await page.clock.fastForward(90_000)
  expect(reads).toBe(2)
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await expect.poll(() => reads).toBe(3)
})

test('快速切换集群后迟到响应不能覆盖当前集群', async ({ page }) => {
  await setup(page)
  const allClusters = [...overview.clusters, { name: 'cluster-b', display_name: '第二集群', type: 'slurm', tags: ['cpu'] }]
  let releaseA: (() => void) | undefined
  let waitingA = false
  let handledA = false
  await page.route('**/api/v2/joblens/admin/overview*', async route => {
    const cluster = new URL(route.request().url()).searchParams.get('cluster_name')
    if (cluster === 'cluster-a') {
      waitingA = true
      await new Promise<void>(resolve => { releaseA = resolve })
    }
    const data = cluster === 'cluster-b' ? { ...overview, clusters: allClusters, nodes: [{ ...nodes[0]!, id: 'node-b', hostname: 'second.example', cluster_names: ['cluster-b'] }], jobs: [] } : { ...overview, clusters: allClusters }
    await route.fulfill({ json: { data, meta: {} } })
    if (cluster === 'cluster-a') handledA = true
  })
  await page.goto('/joblens/admin/overview')
  await expect(page.getByTestId('registered-nodes')).toHaveText('2')
  await page.getByRole('combobox', { name: '集群', exact: true }).press('Enter')
  await page.getByRole('option', { name: '测试集群' }).click()
  await expect.poll(() => waitingA).toBe(true)
  await page.getByRole('combobox', { name: '集群', exact: true }).press('Enter')
  await page.getByRole('option', { name: '第二集群' }).click()
  await expect(page.getByTestId('admin-node-table')).toContainText('second.example')
  releaseA?.()
  await expect.poll(() => handledA).toBe(true)
  await expect(page.getByTestId('admin-node-table')).toContainText('second.example')
  await expect(page.getByTestId('registered-nodes')).toHaveText('1')
})

test('刷新发现作业已停止后撤销选择并关闭尚未提交的预览', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  let running = true
  await page.route('**/api/v2/joblens/admin/overview*', route => route.fulfill({ json: { data: { ...overview, jobs: running ? jobs : [{ ...jobs[0], status: 'STOP', batch_eligible: false }] }, meta: {} } }))
  await page.route('**/api/v2/joblens/admin/collection-batches/preview', route => route.fulfill({ json: { data: { cluster_name: 'cluster-a', items: [{ job_id: '123.0', tag: 'cpu', submitted_at: createdAt, owner: 'alice', hostname: 'registered.example', node_id: 'registered-1', collectors: ['proc'], status: 'ready', message: '可执行' }] }, meta: {} } }))
  await page.goto('/joblens/admin/overview')
  await expect(page.getByTestId('registered-nodes')).toHaveText('2')
  await page.getByRole('combobox', { name: '集群', exact: true }).press('Enter')
  await page.getByRole('option', { name: '测试集群' }).click()
  await page.getByRole('tab', { name: '作业检索' }).click()
  await page.locator('.header-actions .el-switch').click()
  await page.getByLabel('选择作业 123.0').check()
  await page.getByRole('button', { name: '预览批量采集' }).click()
  await expect(page.getByRole('button', { name: '确认提交采集' })).toBeEnabled()
  running = false
  await page.clock.fastForward(60_001)
  await expect(page.getByRole('dialog', { name: '批量采集' })).not.toBeVisible()
  await expect(page.getByRole('button', { name: '预览批量采集' })).toBeDisabled()
})

for (const terminal of ['completed', 'interrupted']) {
  test(`活动批次轮询直到 ${terminal} 后停止`, async ({ page }) => {
    await setup(page)
    await page.clock.install()
    let detailReads = 0
    const batch: CollectionBatch = { id: 'persisted-batch', cluster_name: 'cluster-a', actor: 'admin', created_at: createdAt, updated_at: createdAt, status: 'waiting_samples', items: [{ job_id: '123.0', tag: 'cpu', submitted_at: createdAt, owner: 'alice', hostname: 'registered.example', node_id: 'registered-1', collectors: ['proc'], status: 'waiting_samples', message: '等待新样本', registered_at: createdAt }] }
    await page.route('**/api/v2/joblens/admin/collection-batches', route => route.fulfill({ json: { data: { items: [batch] }, meta: {} } }))
    await page.route('**/api/v2/joblens/admin/collection-batches/persisted-batch', route => {
      detailReads++
      if (detailReads > 1) batch.status = terminal
      return route.fulfill({ json: { data: batch, meta: {} } })
    })
    await page.goto('/joblens/admin/overview')
    await page.getByRole('button', { name: '批次历史' }).click()
    await page.getByRole('button', { name: 'persisted-batch' }).click()
    await expect(page.getByTestId('batch-status')).toHaveText('等待样本')
    await page.clock.fastForward(5_001)
    await expect(page.getByTestId('batch-status')).toHaveText(terminal === 'completed' ? '已完成' : '已中断')
    expect(detailReads).toBe(2)
    await page.clock.fastForward(20_000)
    expect(detailReads).toBe(2)
  })
}

test('节点抽屉每 60 秒刷新，页面隐藏或抽屉关闭时暂停', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  let reads = 0
  await page.route('**/api/v2/joblens/admin/nodes/registered-1', route => {
    reads++
    return route.fulfill({ json: { data: { ...nodes[0], jobs, diagnostics: { ...nodes[0]!.diagnostics, rpc: { status: 'error', error: `诊断版本 ${reads}` } } }, meta: {} } })
  })
  await page.goto('/joblens/admin/overview')
  await page.getByTestId('admin-node-table').locator('tr').filter({ hasText: 'registered.example' }).getByRole('button', { name: '诊断' }).click()
  const drawer = page.getByRole('dialog', { name: '节点配置与诊断' })
  await expect(drawer.getByText('诊断版本 1')).toBeVisible()
  await page.clock.fastForward(60_001)
  await expect(drawer.getByText('诊断版本 2')).toBeVisible({ timeout: 5_000 })
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await page.clock.fastForward(120_000)
  expect(reads).toBe(2)
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await expect(drawer.getByText('诊断版本 3')).toBeVisible()
  await drawer.getByRole('button', { name: /Close|关闭此对话框/ }).click()
  await page.clock.fastForward(120_000)
  expect(reads).toBe(3)
})

test('节点诊断请求在隐藏后取消，迟到结果不能覆盖恢复后的诊断', async ({ page }) => {
  await setup(page)
  await page.clock.install()
  let reads = 0
  let releaseStale: (() => void) | undefined
  let staleHandled = false
  await page.route('**/api/v2/joblens/admin/nodes/registered-1', async route => {
    const read = ++reads
    if (read === 2) await new Promise<void>(resolve => { releaseStale = resolve })
    await route.fulfill({ json: { data: { ...nodes[0], jobs, diagnostics: { ...nodes[0]!.diagnostics, rpc: { status: 'error', error: `诊断版本 ${read}` } } }, meta: {} } })
    if (read === 2) staleHandled = true
  })
  await page.goto('/joblens/admin/overview')
  await page.getByTestId('admin-node-table').locator('tr').filter({ hasText: 'registered.example' }).getByRole('button', { name: '诊断' }).click()
  const drawer = page.getByRole('dialog', { name: '节点配置与诊断' })
  await expect(drawer.getByText('诊断版本 1')).toBeVisible()
  await page.clock.fastForward(60_001)
  await expect.poll(() => reads).toBe(2)
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await page.clock.fastForward(120_000)
  expect(reads).toBe(2)
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await expect(drawer.getByText('诊断版本 3')).toBeVisible()
  releaseStale?.()
  await expect.poll(() => staleHandled).toBe(true)
  await expect(drawer.getByText('诊断版本 3')).toBeVisible()
  await expect(drawer.getByText('诊断版本 2')).toHaveCount(0)
})

test('采集器操作与写入器性能使用可读表格，扩展诊断默认折叠', async ({ page }) => {
  await setup(page)
  await page.setViewportSize({ width: 1280, height: 1200 })
  await page.route('**/api/v2/joblens/admin/nodes/registered-1', route => route.fulfill({ json: { data: { ...nodes[0], jobs, collection_status: 'partial', diagnostics: {
    rpc: { status: 'ok' },
    collectors: { status: 'ok', data: { collectors: [{ name: 'cpumem_collector', scope: 'job', period_ms: 1000, state: 'scheduled', has_error: false, last_error: '', operations: {
      init: { success_count: 1, error_count: 0, active_count: 0, last_duration_ms: 0.5 },
      callback: { success_count: 9, error_count: 1, active_count: 0, last_duration_ms: 3.25 },
      collect: { success_count: 8, error_count: 2, active_count: 1, last_duration_ms: 1.75 },
      write: { success_count: 7, error_count: 3, active_count: 0, last_duration_ms: 0.25 },
    } }], future_field: '扩展证据' } },
    writers: { status: 'ok', data: { status: 'ok', writers_perf: [{ name: 'es_writer', call_cnt: 123, err_cnt: 4, mean_us: 2500, min_us: 500, max_us: 8000, variance: 100 }] } },
  } }, meta: {} } }))
  await page.goto('/joblens/admin/overview')
  await page.getByTestId('admin-node-table').locator('tr').filter({ hasText: 'registered.example' }).getByRole('button', { name: '诊断' }).click()
  const drawer = page.getByRole('dialog', { name: '节点配置与诊断' })
  await expect(drawer.getByText('部分采样', { exact: true })).toBeVisible({ timeout: 5_000 })
  const operations = drawer.getByTestId('collector-operation-table')
  await expect(operations.getByRole('row').filter({ hasText: '回调' })).toContainText('3.25')
  await expect(operations.getByRole('row').filter({ hasText: '采集' })).toContainText('1.75')
  const writer = drawer.getByTestId('writer-perf-table').getByRole('row').filter({ hasText: 'es_writer' })
  await expect(writer).toContainText('123')
  await expect(writer).toContainText('2.5')
  const raw = drawer.locator('details').filter({ hasText: '扩展证据' })
  await expect(raw.locator('pre')).not.toBeVisible()
  await raw.locator('summary').click()
  await expect(raw.locator('pre')).toBeVisible()
  await raw.locator('summary').click()
  await drawer.locator('.el-drawer__body').evaluate(element => { element.scrollTop = 0 })
  await page.screenshot({ path: '/tmp/joblens-admin-work/admin-node-performance.png' })
})
