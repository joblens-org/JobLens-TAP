/**
 * Task 4 — C 新构建接 INK 只读 live（生产 dist + 前缀兼容 harness）。
 *
 * 边界（与 live-environment.md 一致）：
 * - 唯一 live 集群 inkcm.ihep.ac.cn（tag scheduler@inkcm.ihep.ac.cn），已有采集，零新触发；
 * - RESTD/ES 为真实只读上游；管理元数据为本地只读快照（不称 live 管理 API）；
 * - 登录走 harness 真实本地 passwd 端点（唯一允许写：临时 authDB，凭据仅程序读取）；
 * - 浏览器网络层 deny：GET/HEAD 放行；POST 仅语义读白名单（job_is_exist /
 *   job_is_monitoring / jobs_are_monitoring / job_monitor_data[/stream]）；其余写全部
 *   abort 并计数（预期 0；harness 层再兜底 405）；
 * - 有限次读取，不做长轮询/故障注入/压测；ES 数值核对在测试内完成，凭据不落日志。
 */
import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'

import { loginHarness, trackConsole } from './fixtures/cluster-overview/mockApi'
import { planHostParams } from '../src/views/joblens/overview/composables/hostParams'
import { collectChartOptions, axisOf } from './fixtures/cluster-overview/mockApi'
import { runEsCrosscheck, type TimeseriesCapture } from './fixtures/cluster-overview/liveEsCheck'

const RUN_ROOT = '/tmp/opencode/cluster-overview-acceptance-20261104-native/task-4'
/** task-5 sparse followup 交付图目录（真实 INK desktop/mobile，非 fixture 冒充） */
const FIX_SHOTS = '/tmp/opencode/cluster-overview-acceptance-20261104-native/visual-fix/screenshots'
const AUDIT_PATH = '/tmp/opencode/cluster-overview-acceptance-20261104-native/live-request-audit.jsonl'
const CLUSTER = 'inkcm.ihep.ac.cn'

/** 跨测试共享的浏览器 pass 捕获（workers=1 顺序执行） */
const capture: {
  clusters: any
  overview: any
  liveRows: any[]
  host1h: TimeseriesCapture | null
  none1h: TimeseriesCapture | null
  hostSwitched: Array<{ params: Record<string, string> }>
  unexpectedBrowserWrites: Array<{ method: string; path: string }>
  apiBadStatuses: Array<{ path: string; status: number }>
  requests: Array<{ path: string; params: Record<string, string>; body?: unknown }>
} = {
  clusters: null,
  overview: null,
  liveRows: [],
  host1h: null,
  none1h: null,
  hostSwitched: [],
  unexpectedBrowserWrites: [],
  apiBadStatuses: [],
  requests: [],
}

function auditBaselineLines(): number {
  try {
    return fs.readFileSync(AUDIT_PATH, 'utf8').split('\n').filter((line) => line.trim() !== '').length
  } catch {
    return 0
  }
}

/** 浏览器只读 deny 层：非语义读 POST 一律 abort 并计数 */
async function installReadOnlyGuard(page: Page): Promise<void> {
  await page.route('**/joblens/api/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname
    const method = request.method()
    if (method === 'GET' || method === 'HEAD') return route.continue()
    const semanticRead = method === 'POST' && (
      path.endsWith('/job_is_exist') ||
      path.endsWith('/job_is_monitoring') ||
      path.endsWith('/jobs_are_monitoring') ||
      path.endsWith('/job_monitor_data') ||
      path.endsWith('/job_monitor_data/stream')
    )
    if (semanticRead) return route.continue()
    capture.unexpectedBrowserWrites.push({ method, path })
    return route.abort('blockedbyclient')
  })
}

/** 捕获 API 响应体与请求参数（真实数据，不 mock） */
async function attachCapture(page: Page): Promise<void> {
  page.on('response', (response) => {
    const url = new URL(response.url())
    if (!url.pathname.includes('/joblens/api/v2/joblens/')) return
    if (response.status() >= 400) {
      capture.apiBadStatuses.push({ path: url.pathname, status: response.status() })
      return
    }
    const path = url.pathname
    const push = (raw: unknown): void => {
      // 解开 {status,msg,data} 信封（与 api/_envelope unwrapValue 同语义）
      let body = raw
      while (body && typeof body === 'object' && 'data' in (body as Record<string, unknown>)) {
        body = (body as Record<string, unknown>).data
      }
      if (path.endsWith('/query_clusters')) capture.clusters = body
      else if (path.endsWith('/cluster_overview')) capture.overview = body
      else if (path.endsWith('/running_jobs_live')) capture.liveRows = (body as { jobs: unknown[] })?.jobs ?? []
      else if (path.endsWith('/cluster_timeseries')) {
        const params = Object.fromEntries(url.searchParams.entries())
        const entry: TimeseriesCapture = { params, body: body as TimeseriesCapture['body'] }
        if (params.group_by === 'host' && Date.parse(params.to) - Date.parse(params.from) === 3_600_000) capture.host1h = entry
        if (params.group_by === 'none' && params.collector === 'cpumem' && Date.parse(params.to) - Date.parse(params.from) === 3_600_000) capture.none1h = entry
        if (params.group_by === 'host' && Date.parse(params.to) - Date.parse(params.from) !== 3_600_000) capture.hostSwitched.push({ params })
      }
    }
    void response.json().then(push).catch(() => {})
  })
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (!url.pathname.includes('/joblens/api/v2/joblens/')) return
    // POST body 一并捕获（postDataJSON）：C3 真实 jobid 业务绑定断言消费
    const body = request.method() === 'GET' || request.method() === 'HEAD'
      ? undefined
      : request.postDataJSON?.() ?? undefined
    capture.requests.push({ path: url.pathname, params: Object.fromEntries(url.searchParams.entries()), body })
  })
}

let auditBaseline = 0

test.beforeAll(() => {
  auditBaseline = auditBaselineLines()
})

test('C1 INK总览live：默认集群/真实统计/真实表格/1h-6h-24h切换/真实图表/GPU真实无样本', async ({ page }) => {
  test.setTimeout(300_000) // live ES 聚合往返较慢；仅本用例放宽，不动全局配置
  await installReadOnlyGuard(page)
  await attachCapture(page)
  await loginHarness(page)
  const track = trackConsole(page)

  // 冷进入（不带 query）：快照里唯一 INK 集群默认选中
  await page.goto('/joblens/overview')
  await expect(page.locator('.cluster-select')).toContainText(/ink|INK/i, { timeout: 30_000 })
  await expect(page).toHaveURL(new RegExp(`cluster=${CLUSTER}$`))
  await expect(page.locator('.stats-container .stat-card-total .stat-number').first()).toBeVisible({ timeout: 60_000 })

  // 真实 query_clusters 行契约 + 唯一集群
  await expect.poll(() => capture.clusters, { timeout: 30_000 }).toBeTruthy()
  const clusterRows = capture.clusters as Array<Record<string, unknown>>
  expect(Array.isArray(clusterRows)).toBe(true)
  expect(clusterRows).toHaveLength(1)
  expect(clusterRows[0]).toMatchObject({ name: CLUSTER })
  expect(typeof clusterRows[0]!.display_name === 'string' && clusterRows[0]!.display_name).toBeTruthy()

  // 真实 cluster_overview：页面统计与 API 响应一致（非硬编码数字）
  await expect.poll(() => capture.overview, { timeout: 60_000 }).toBeTruthy()
  const overview = (capture.overview ?? {}) as { total: number; stats?: { running?: number }; partial?: boolean }
  expect(overview.total).toBeGreaterThan(0)
  expect(overview.partial).not.toBe(true)
  await expect(page.locator('.stats-container .stat-card-total .stat-number')).toHaveText(String(overview.total))
  if (typeof overview.stats?.running === 'number') {
    await expect(page.locator('.stats-container .stat-running')).toHaveText(String(overview.stats.running))
  }

  // 真实 host 时序（1h）：多序列、非空 CPU、窗口 1h、13 个 5m 桶、y 轴 %
  await expect.poll(() => capture.host1h !== null, { timeout: 60_000 }).toBe(true)
  const host1h = capture.host1h!
  expect(host1h.params.cluster_name).toBe(CLUSTER)
  expect(host1h.params.collector).toBe('cpumem')
  expect(host1h.params.interval).toBe(planHostParams(3_600_000, 60_000, overview.total).interval)
  expect(host1h.body.timestamps.length).toBe(13)
  const hostCpuSeries = Object.entries(host1h.body.metrics.cpu_percent ?? {})
  expect(hostCpuSeries.length).toBeGreaterThanOrEqual(1)
  const nonNullPoints = hostCpuSeries.flatMap(([, values]) => values).filter((value) => value !== null)
  expect(nonNullPoints.length).toBeGreaterThanOrEqual(1)
  // 真实新鲜度：最后一个桶落在近 1h 窗内（由 C3 ES 复核文档级证据）
  expect(new Date(host1h.params.to).getTime() - Date.now()).toBeLessThan(3_600_000)

  // 真实 ECharts 实例：等待渲染后提取，host 图序列与响应一致
  // （series id 形如 'cpu_percent:<host>'；none 模式 id 键为空串 'cpu_percent:'）
  const isHostChart = (option: Record<string, any>): boolean => {
    const first = ((option.series ?? []) as Array<{ id?: unknown }>)[0]
    if (typeof first?.id !== 'string') return false
    if (!String(first.id).startsWith('cpu_percent:')) return false
    return String(first.id).slice('cpu_percent:'.length) !== ''
  }
  let options: Array<Record<string, any>> = []
  await expect.poll(async () => {
    options = await collectChartOptions(page)
    return options.some(isHostChart)
  }, { timeout: 30_000 }).toBe(true)
  const hostOption = options.find(isHostChart)
  expect(hostOption).toBeTruthy()
  const hostSeries = hostOption!.series as Array<{ id: string; data: Array<number | null> }>
  for (const [host, values] of hostCpuSeries) {
    const rendered = hostSeries.find((entry) => entry.id === `cpu_percent:${host}`)
    expect(rendered, `series for host ${host}`).toBeTruthy()
    expect(rendered!.data).toEqual(values)
  }
  expect(axisOf(hostOption!.yAxis).name).toBe('%')

  // GPU 真实无样本（task-5 语义纠正）：显式「暂无数据」空态且不渲染假空坐标。
  // 旧断言期待"GPU 空时也有空 chart"，固化的是 0..1 假空坐标缺陷，按正确语义修正
  const gpuPanel = page.locator('[data-panel-id="ts_gpu_util"]')
  await expect(gpuPanel).toContainText(/无.*数据|暂无|No data/)
  await expect(gpuPanel.locator('canvas')).toHaveCount(0)

  // 真实实时表：行数=live 响应、真实资源、start/duration 非全 —
  await expect.poll(() => capture.liveRows.length).toBeGreaterThan(0)
  await expect(page.locator('.cluster-overview .el-table__body tr')).toHaveCount(capture.liveRows.length)
  const firstRow = capture.liveRows[0] as Record<string, unknown>
  const sampledRow = capture.liveRows.find((row) => String((row as Record<string, unknown>).cpu_sample_time ?? '') !== '')
  expect(sampledRow).toBeTruthy()
  const cpuText = `${(sampledRow as Record<string, unknown>).cpu_percent}%`
  await expect(page.locator('.cluster-overview .el-table__body')).toContainText(cpuText)
  expect(String(firstRow.job_start_time ?? '').length).toBeGreaterThan(0)

  // 档位切换 6h/24h：请求窗长与规划器一致、无 4xx/5xx、无时序告警
  await page.getByText('近 6 小时', { exact: true }).click()
  const plan6h = planHostParams(21_600_000, 300_000, overview.total)
  await expect.poll(() => capture.hostSwitched.some((entry) =>
    Date.parse(entry.params.to) - Date.parse(entry.params.from) === 21_600_000)).toBe(true, { timeout: 60_000 })
  expect(capture.hostSwitched.find((entry) => Date.parse(entry.params.to) - Date.parse(entry.params.from) === 21_600_000)!.params.interval).toBe(plan6h.interval)
  await page.getByText('近 24 小时', { exact: true }).click()
  const plan24h = planHostParams(86_400_000, 900_000, overview.total)
  await expect.poll(() => capture.hostSwitched.some((entry) =>
    Date.parse(entry.params.to) - Date.parse(entry.params.from) === 86_400_000)).toBe(true, { timeout: 60_000 })
  expect(capture.hostSwitched.find((entry) => Date.parse(entry.params.to) - Date.parse(entry.params.from) === 86_400_000)!.params.top_n).toBe(String(plan24h.topN))
  await expect(page.getByText('时序加载失败')).toHaveCount(0)
  await expect(page.getByText('数据不完整')).toHaveCount(0)
  await expect(page.getByText('集群总览加载失败')).toHaveCount(0)

  // 交付截图（真实 INK 数据，非 fixture 冒充）：desktop + mobile 全页。
  // 本轮 live 明示 GPU 无数据：GPU 面板按语义显示「暂无数据」，不为截图伪造 GPU 值。
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.waitForTimeout(500)
  await page.screenshot({ path: `${RUN_ROOT}/screenshots/c1-live-overview-desktop.png`, fullPage: false })
  await page.screenshot({ path: `${FIX_SHOTS}/c1-live-ink-desktop.png`, fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(page.locator('.stats-container .stat-card-total .stat-number').first()).toBeVisible()
  await page.waitForTimeout(800)
  await page.screenshot({ path: `${FIX_SHOTS}/c1-live-ink-mobile.png`, fullPage: true })
  await page.setViewportSize({ width: 1280, height: 800 })

  // 跳作业列表保留 INK
  await page.getByRole('button', { name: '在作业列表中查看' }).click()
  await expect(page).toHaveURL(new RegExp(`cluster=${CLUSTER}$`))
  await expect.poll(() => capture.requests.some((request) =>
    request.path.endsWith('/query_job') && request.params.cluster_name === CLUSTER)).toBe(true)
  await expect(page.locator('.htcondor-monitor')).toContainText(/ink/i)

  // 未预期写请求：0；API 4xx/5xx：0；pageerror：0
  expect(capture.unexpectedBrowserWrites).toEqual([])
  expect(track.pageErrors).toEqual([])
})

test('C2 INK live 数值核对：后端聚合值 == 独立 ES 复算（none/host、KiB→MiB、null/0 分开）', async () => {
  // 复用 C1 捕获（同一 browser pass 的固定绝对窗口），本测试无页面操作
  test.skip(capture.none1h === null || capture.host1h === null || capture.liveRows.length === 0, 'C1 捕获不可用')
  const result = await runEsCrosscheck({
    clusterName: CLUSTER,
    clusterTag: (capture.liveRows[0] as Record<string, unknown>).cluster_tag as string,
    liveJobIds: capture.liveRows.map((row) => String((row as Record<string, unknown>).job_id)),
    cpumemNone: capture.none1h!,
    cpumemHost: capture.host1h!,
    intervalMs: 60_000,
  })
  fs.writeFileSync(`${RUN_ROOT}/reports/live-es-crosscheck.json`, JSON.stringify(result, null, 2))
  // 新鲜度：最新样本文档距 now < 2h（已有采集持续运行证据）
  expect(result.freshnessAgeSeconds).toBeGreaterThanOrEqual(0)
  expect(result.freshnessAgeSeconds).toBeLessThan(7_200)
  // 三个方向（none CPU / none Mem / host CPU）独立复算全部一致（完成桶；KiB→MiB 同源）
  expect(result.directions.noneCpu, JSON.stringify(result.bucketChecks.filter((c) => c.mode === 'none'))).toBe(true)
  expect(result.directions.noneMem).toBe(true)
  expect(result.directions.hostCpu, JSON.stringify(result.bucketChecks.filter((c) => c.mode === 'host'))).toBe(true)
  expect(result.allMatched).toBe(true)
})

test('C3 observe_only详情只读：语义读放行、写端点零请求', async ({ page }) => {
  test.skip(capture.liveRows.length === 0, 'C1 捕获不可用')
  await installReadOnlyGuard(page)
  await attachCapture(page)
  await loginHarness(page)
  const track = trackConsole(page)

  const sampled = capture.liveRows.find((row) => String((row as Record<string, unknown>).cpu_sample_time ?? '') !== '') as Record<string, unknown>
  const jobId = String(sampled.job_id)
  const before = capture.requests.length
  await page.goto(`/joblens/detail?jobid=${encodeURIComponent(jobId)}&cluster_name=${encodeURIComponent(CLUSTER)}&observe_only=1`)
  // 只读 banner 可见（observe_only=1 语义：不启动采集、不加监控历史）
  await expect(page.getByTestId('observe-only-banner')).toBeVisible({ timeout: 30_000 })
  // 真实 jobid 的业务身份：该 jobid 的存在性语义读 + 页面渲染出真实作业状态（非 '-' 占位）
  await expect(page.locator('.info-panel .status-value')).not.toHaveText('-', { timeout: 30_000 })
  // stream 读成功的业务终态：真实作业历史渲染出监控图表（业务内容可见，不止 #app/请求存在）
  await expect(page.locator('.echarts-line-container canvas, .chart-card canvas').first())
    .toBeVisible({ timeout: 60_000 })
  // stream/业务失败文案不得出现（终态是"数据已渲染"而非错误空态）
  await expect(page.getByText('Failed to load')).toHaveCount(0)
  await page.waitForTimeout(3_000)
  const detailRequests = capture.requests.slice(before)
  // 真实 jobid 业务绑定：job_is_exist 身份语义读；监视流 POST body 由页面以 route 的
  // jobid 原样发起（job_is_exist 的 body jobId 来自详情响应归一，格式可能差 '.0' 尾，
  // 不做字符串强等）
  expect(detailRequests.some((request) => request.path.endsWith('/job_is_exist'))).toBe(true)
  expect(detailRequests.some((request) =>
    request.path.endsWith('/job_monitor_data/stream') &&
    String((request.body as Record<string, unknown> | undefined)?.jobId ?? '') === jobId),
  ).toBe(true)
  // 写端点零请求（job_opt / monitor_record 等被浏览器 deny 层拦截且不计数为放行）
  expect(detailRequests.some((request) => request.path.endsWith('/job_opt'))).toBe(false)
  expect(detailRequests.some((request) => request.path.endsWith('/monitor_record'))).toBe(false)
  expect(capture.unexpectedBrowserWrites).toEqual([])
  // 本页全部 API 响应必须 2xx（捕获层逐条记录；bad status 列表恒空）
  expect(capture.apiBadStatuses).toEqual([])
  expect(track.pageErrors).toEqual([])
})

test.afterAll(async ({ request }) => {
  // 审计核对：本 browser pass 期间 harness 层不得出现新的非白名单写（blocked 或 forwarded）。
  // 白名单 = 登录（临时 authDB 例外）+ 语义读 POST（harness READ_POSTS 同表）。
  const semanticReadPaths = new Set([
    '/api/v2/joblens/job_is_exist',
    '/api/v2/joblens/job_is_monitoring',
    '/api/v2/joblens/jobs_are_monitoring',
    '/api/v2/joblens/job_monitor_data',
    '/api/v2/joblens/job_monitor_data/stream',
  ])
  const lines = fs.readFileSync(AUDIT_PATH, 'utf8').split('\n').filter((line) => line.trim() !== '')
  const newLines = lines.slice(auditBaseline)
  const parsed = newLines.map((line) => JSON.parse(line) as { method: string; path: string; status: number; blocked: boolean })
  const newNonGets = parsed.filter((entry) => entry.method !== 'GET' && entry.method !== 'HEAD')
  const newLogins = newNonGets.filter((entry) => entry.path === '/auth/passwd/login' && !entry.blocked)
  const newSemanticReads = newNonGets.filter((entry) => semanticReadPaths.has(entry.path) && !entry.blocked)
  const newTrueWrites = newNonGets.filter((entry) =>
    entry.path !== '/auth/passwd/login' && !semanticReadPaths.has(entry.path))
  const summary = {
    baselineLines: auditBaseline,
    newLines: newLines.length,
    newLogins: newLogins.length,
    newSemanticReadPosts: newSemanticReads.map((entry) => ({ path: entry.path, status: entry.status })),
    newTrueWrites: newTrueWrites.length,
    newTrueWriteDetails: newTrueWrites.map((entry) => ({ method: entry.method, path: entry.path, status: entry.status })),
    newBlocked: parsed.filter((entry) => entry.blocked).length,
    unexpectedBrowserWrites: capture.unexpectedBrowserWrites,
    apiBadStatuses: capture.apiBadStatuses,
  }
  fs.writeFileSync(`${RUN_ROOT}/reports/live-audit-delta.json`, JSON.stringify(summary, null, 2))
  expect(summary.newTrueWrites).toBe(0)
  expect(summary.newBlocked).toBe(0)
  // harness 探活收尾（不停止控制器持有的服务）
  const health = await request.get('https://127.0.0.1:18933/joblens/auth/mode', { ignoreHTTPSErrors: true })
  expect(health.status()).toBe(200)
  await health.dispose()
})
