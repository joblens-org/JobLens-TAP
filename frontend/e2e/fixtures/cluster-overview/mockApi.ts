/**
 * cluster-overview 验收专用 fixture（Task 4 A/B 套件）。
 *
 * 职责：
 * - 在浏览器网络层拦截 /joblens/api/v2/joblens/**，按端点分发确定性 fixture
 *   （与后端 wire 契约同源：{status:'200',data:...} envelope）；
 * - 捕获真实请求（method/path/query/body）供断言（如 A06 预算参数、A12 首请求集群）；
 * - 支持按端点注入 HTTP 错误与延迟（defer）响应（A09/A10/A11 故障注入）；
 * - 提供生产 dist 的真实 ECharts 实例提取（不 mock 绘图，只读取 chart.getOption()）。
 *
 * 边界：本文件只服务 cluster-overview*.spec.ts 验收规格，不改业务源码；
 * fixture 请求一律在本层 fulfill，不触达任何真实上游。
 */
import type { Page, Route } from '@playwright/test'
import fs from 'node:fs'

/** 捕获的 API 请求（无任何凭据内容，仅 URL/path/query/body） */
export interface CapturedRequest {
  method: string
  path: string
  endpoint: string
  params: Record<string, string>
  body: unknown
  at: number
}

/** Go duration（s/m/h）解析，仅覆盖本验收用到的粒度字面量 */
export function parseGoDurationMs(value: string): number {
  const match = /^(\d+)([smh])$/.exec(value)
  if (!match) throw new Error(`unsupported duration literal: ${value}`)
  const unitMs = { s: 1_000, m: 60_000, h: 3_600_000 }[match[2] as 's' | 'm' | 'h']
  return Number(match[1]) * unitMs
}

/** 与 useClusterOverview RANGE_WINDOWS 同源的档位窗长/缺省粒度（源码只读复制，防止误抄） */
export const RANGE_WINDOWS = {
  '1h': { windowMs: 3_600_000, intervalMs: 60_000 },
  '6h': { windowMs: 21_600_000, intervalMs: 300_000 },
  '24h': { windowMs: 86_400_000, intervalMs: 900_000 },
} as const

export type RangeKey = keyof typeof RANGE_WINDOWS

/** cluster_overview 数据体构造（ClusterOverview 契约：无 partial 键 = 完整口径；
 * Task2 组维度新键可选注入，缺省不输出（旧后端响应形态，消费层走 legacy 标注）） */
export function overviewFixture(options: {
  cluster: string
  total: number
  stats?: Partial<{ total: number; running: number; idle: number; holding: number; completed: number; other: number }>
  byJobType?: Array<{ name: string; count: number }>
  byHost?: Array<{ name: string; count: number }>
  byGroup?: Array<{ name: string; count: number }>
  partial?: boolean
  /** Task2 组维度：scheduler_type / default_group_dimension / group_dimensions */
  schedulerType?: string
  defaultGroupDimension?: string
  groupDimensions?: Array<Record<string, unknown>>
}): Record<string, unknown> {
  const total = options.total
  const stats = {
    total,
    running: options.stats?.running ?? total,
    idle: options.stats?.idle ?? 0,
    holding: options.stats?.holding ?? 0,
    completed: options.stats?.completed ?? 0,
    other: options.stats?.other ?? 0,
  }
  const body: Record<string, unknown> = {
    total,
    stats,
    by_job_type: options.byJobType ?? [{ name: 'sim', count: Math.max(1, Math.floor(total * 0.9)) }],
    by_host: options.byHost ?? [{ name: `node-01`, count: Math.max(1, Math.floor(total / 2)) }, { name: `node-02`, count: Math.max(1, total - Math.floor(total / 2)) }],
    by_group: options.byGroup ?? [{ name: 'physics', count: Math.max(1, Math.floor(total * 0.8)) }, { name: 'chem', count: Math.max(1, total - Math.floor(total * 0.8)) }],
  }
  if (options.partial === true) body.partial = true
  if (options.schedulerType !== undefined) body.scheduler_type = options.schedulerType
  if (options.defaultGroupDimension !== undefined) body.default_group_dimension = options.defaultGroupDimension
  if (options.groupDimensions !== undefined) body.group_dimensions = options.groupDimensions
  return body
}

/** JobLiveRow 构造（契约：键恒返回；采样时间为空串 = 无样本） */
export function liveRow(overrides: Partial<Record<string, unknown>> = {}): Record<string, unknown> {
  return {
    job_id: '100.0',
    cluster_tag: 'tag-default',
    owner: 'alice',
    job_type: 'sim',
    group: 'physics',
    host: 'node-01',
    job_start_time: '2026-11-03 08:00:00',
    cpu_percent: 12.5,
    mem_mb: 440.39453125,
    connections: 3,
    pid: '12345',
    cpu_sample_time: '2026-11-04T09:59:30+08:00',
    net_sample_time: '2026-11-04T09:59:30+08:00',
    ...overrides,
  }
}

/** 确定性时序值生成：含周期性 null（断线桶）与实测 0，按 cluster/series 派生基值 */
function syntheticSeries(seed: number, count: number, gapEvery = 7): Array<number | null> {
  const values: Array<number | null> = []
  for (let i = 0; i < count; i++) {
    if (gapEvery > 0 && i > 0 && i % gapEvery === 0) values.push(null)
    else values.push(Math.round((seed + i * 0.5) * 100) / 100)
  }
  return values
}

function isoAt(ms: number): string {
  // 固定 +08:00 偏移渲染（后端统一 Asia/Shanghai 口径）
  return new Date(ms).toISOString().replace('Z', '').replace(/\.000$/, '') + '+08:00'
}

/** cluster_timeseries 数据体构造（契约：metrics[metric][seriesKey]，null = 无样本） */
export function timeseriesFixture(options: {
  cluster: string
  collector: string
  groupBy: string
  from: string
  to: string
  interval: string
  hosts?: string[]
}): Record<string, unknown> {
  const start = Date.parse(options.from)
  const end = Date.parse(options.to)
  const intervalMs = parseGoDurationMs(options.interval)
  const count = Math.max(2, Math.ceil((end - start) / intervalMs) + 1)
  const timestamps = Array.from({ length: count }, (_, i) => isoAt(start + i * intervalMs))
  const seed = options.cluster.split('').reduce((acc, ch) => acc + ch.charCodeAt(0), 0)
  const metrics: Record<string, Record<string, Array<number | null>>> = {}
  if (options.collector === 'gpu') {
    // 真实 INK 无 GPU 采集索引同型：合法空数据
    return { timestamps, metrics }
  }
  if (options.collector === 'cpumem') {
    metrics.cpu_percent = options.groupBy === 'host'
      ? Object.fromEntries((options.hosts ?? ['node-01', 'node-02']).map((host, idx) => [host, syntheticSeries(seed + idx * 10, count)]))
      : { total: syntheticSeries(seed, count) }
    metrics.mem_mb = options.groupBy === 'host'
      ? Object.fromEntries((options.hosts ?? ['node-01', 'node-02']).map((host, idx) => [host, syntheticSeries(seed + 100 + idx * 10, count)]))
      : { total: syntheticSeries(seed + 100, count) }
  } else {
    metrics.connections = { total: syntheticSeries(seed + 200, count, 9) }
  }
  return { timestamps, metrics }
}

const API_PATTERN = '**/joblens/api/v2/joblens/**'

/**
 * 端点级 mock 分发器。用法：
 *   const hub = new OverviewApiHub({ clusters, overviewByCluster, liveByCluster })
 *   await hub.install(page)
 *   ... hub.requests / hub.counts / hub.holdEndpoint('cluster_overview') / hub.releaseAll()
 */
export class OverviewApiHub {
  readonly requests: CapturedRequest[] = []
  readonly counts: Record<string, number> = {}
  readonly responseStatuses: Array<{ endpoint: string; status: number }> = []
  /** 端点 → 已收到响应数（配合 counts 判定请求全部落地） */
  readonly responseCounts: Record<string, number> = {}
  clusters: unknown[]
  overviewByCluster: Record<string, unknown>
  liveByCluster: Record<string, unknown[]>
  /** cluster → query_job 数据体（A12 跳作业列表用；缺省空列表） */
  queryJobByCluster: Record<string, Record<string, unknown>> = {}
  /** query_services 服务列表（joblist 监视范围判定消费；缺省空） */
  services: Array<Record<string, unknown>> = []
  /** combo 'collector|groupBy' → 自定义数据体（覆盖默认生成器） */
  tsByCombo: Record<string, unknown> = {}
  /** combo → 注入 HTTP 状态（500/502 等） */
  tsStatusByCombo: Record<string, number> = {}
  /** 端点名（cluster_timeseries 可带 ':collector|groupBy' 后缀）→ 注入 HTTP 状态 */
  statusByEndpoint: Record<string, number> = {}
  /** 挂起中的请求：claimed=已被请求消费等待释放；done=已释放。resolve 后按当时 fixture 回复 */
  private holds = new Map<string, Array<{ promise: Promise<void>; resolve: () => void; claimed: boolean; done: boolean }>>()

  constructor(options: {
    clusters?: unknown[]
    overviewByCluster?: Record<string, unknown>
    liveByCluster?: Record<string, unknown[]>
    queryJobByCluster?: Record<string, Record<string, unknown>>
  } = {}) {
    this.clusters = options.clusters ?? []
    this.overviewByCluster = options.overviewByCluster ?? {}
    this.liveByCluster = options.liveByCluster ?? {}
    this.queryJobByCluster = options.queryJobByCluster ?? {}
  }

  /**
   * 挂起下一批（batch 次）指定端点请求；cluster_timeseries 可用
   * `cluster_timeseries:net|none` 只挂某一组合，否则挂整个端点。
   * 释放（releaseEndpoint/releaseOne）后，被挂起请求继续以【当时的】fixture 状态回复。
   */
  holdEndpoint(endpoint: string, batch = 1): void {
    const entry = this.holds.get(endpoint) ?? []
    for (let i = 0; i < batch; i++) {
      let resolve!: () => void
      const promise = new Promise<void>((resolvePromise) => { resolve = resolvePromise })
      entry.push({ promise, resolve, claimed: false, done: false })
    }
    this.holds.set(endpoint, entry)
  }

  /** 请求侧消费一个挂起名额（ts 组合键优先于端点键，FIFO）；返回待等待的 entry 或 null */
  private claimHold(endpoint: string) {
    const keys = endpoint === 'cluster_timeseries'
      ? [...[...this.holds.keys()].filter((key) => key.startsWith('cluster_timeseries:')), 'cluster_timeseries']
      : [endpoint]
    for (const key of keys) {
      const list = this.holds.get(key)
      const entry = list?.find((candidate) => !candidate.claimed && !candidate.done)
      if (entry && list) {
        entry.claimed = true
        return { key, list, entry }
      }
    }
    return null
  }

  /** 释放指定 key 的全部挂起请求 */
  releaseEndpoint(endpoint: string): void {
    const list = this.holds.get(endpoint)
    if (!list) return
    this.holds.delete(endpoint)
    list.forEach((deferred) => {
      deferred.done = true
      deferred.resolve()
    })
  }

  /** 按 FIFO 释放指定 key 最早挂起的 1 个请求（A10：先放 A 迟到响应，再放 B） */
  releaseOne(endpoint: string): void {
    const list = this.holds.get(endpoint)
    if (!list) return
    const deferred = list.find((candidate) => !candidate.done)
    if (!deferred) return
    deferred.done = true
    deferred.resolve()
    if (list.every((candidate) => candidate.done)) this.holds.delete(endpoint)
  }

  /** 释放全部挂起请求 */
  releaseAll(): void {
    for (const key of [...this.holds.keys()]) this.releaseEndpoint(key)
  }

  private endpointOf(path: string): string {
    const segments = path.split('/').filter(Boolean)
    const last = segments[segments.length - 1]
    // job_monitor_data/stream 等子路径归并到主端点名
    return last === 'stream' ? segments[segments.length - 2] : last
  }

  private async respond(route: Route, status: number, body: unknown): Promise<void> {
    this.responseStatuses.push({ endpoint: this.endpointOf(new URL(route.request().url()).pathname), status })
    await route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  }

  private async fulfillOk(route: Route, data: unknown): Promise<void> {
    await this.respond(route, 200, { status: '200', msg: 'ok', data })
  }

  /** 页面级响应跟踪：判定某端点全部请求均已落地（owner 释放） */
  attachResponseTracking(page: Page): void {
    page.on('response', (response) => {
      const url = new URL(response.url())
      if (!url.pathname.includes('/joblens/api/v2/joblens/')) return
      const endpoint = this.endpointOf(url.pathname)
      this.responseCounts[endpoint] = (this.responseCounts[endpoint] ?? 0) + 1
    })
  }

  async install(page: Page): Promise<void> {
    await page.route(API_PATTERN, async (route) => {      const request = route.request()
      const url = new URL(request.url())
      const endpoint = this.endpointOf(url.pathname)
      const params = Object.fromEntries(url.searchParams.entries())
      this.requests.push({
        method: request.method(),
        path: url.pathname,
        endpoint,
        params,
        body: request.method() === 'GET' ? undefined : request.postDataJSON?.() ?? undefined,
        at: Date.now(),
      })
      this.counts[endpoint] = (this.counts[endpoint] ?? 0) + 1

      // 挂起机制：命中端点（或 ts 具体组合）的请求等待 release，再以当时 fixture 状态回复
      const combo = `${params.collector ?? ''}|${params.group_by ?? ''}`
      const claimed = endpoint === 'cluster_timeseries'
        ? this.claimHold(`cluster_timeseries:${combo}`) ?? this.claimHold('cluster_timeseries')
        : this.claimHold(endpoint)
      if (claimed) {
        await claimed.entry.promise
        if (claimed.list.every((candidate) => candidate.done)) this.holds.delete(claimed.key)
      }

      const injected = this.statusByEndpoint[endpoint]
      if (injected !== undefined) {
        await this.respond(route, injected, { status: String(injected), msg: 'injected failure', data: null })
        return
      }

      switch (endpoint) {
        case 'query_clusters':
          await this.fulfillOk(route, this.clusters)
          return
        case 'cluster_overview': {
          const cluster = params.cluster_name ?? ''
          const body = this.overviewByCluster[cluster]
          if (body === undefined) {
            await this.respond(route, 404, { status: '404', msg: `unknown fixture cluster ${cluster}`, data: null })
            return
          }
          await this.fulfillOk(route, body)
          return
        }
        case 'running_jobs_live': {
          const cluster = params.cluster_name ?? ''
          const jobs = this.liveByCluster[cluster]
          if (jobs === undefined) {
            await this.respond(route, 404, { status: '404', msg: `unknown fixture cluster ${cluster}`, data: null })
            return
          }
          await this.fulfillOk(route, { jobs })
          return
        }
        case 'cluster_timeseries': {
          const status = this.tsStatusByCombo[combo]
          if (status !== undefined) {
            await this.respond(route, status, { status: String(status), msg: 'injected ts failure', data: null })
            return
          }
          const custom = this.tsByCombo[combo]
          const body = custom ?? timeseriesFixture({
            cluster: params.cluster_name ?? '',
            collector: params.collector ?? '',
            groupBy: params.group_by ?? '',
            from: params.from ?? new Date().toISOString(),
            to: params.to ?? new Date().toISOString(),
            interval: params.interval ?? '60s',
          })
          await this.fulfillOk(route, body)
          return
        }
        case 'query_job': {
          const jobs = this.queryJobByCluster[params.cluster_name ?? '']
          await this.fulfillOk(route, jobs ?? {
            joblist: [],
            total: 0,
            stats: { total: 0, running: 0, idle: 0, holding: 0, completed: 0, other: 0 },
            partial: false,
          })
          return
        }
        case 'jobs_are_monitoring': {
          const body = (request.postDataJSON?.() ?? {}) as { jobs?: Array<{ jobId: string }> }
          const statuses: Record<string, { is_monitoring: boolean }> = {}
          for (const job of body.jobs ?? []) statuses[job.jobId] = { is_monitoring: false }
          await this.fulfillOk(route, { statuses })
          return
        }
        case 'user_groups':
          await this.fulfillOk(route, [])
          return
        case 'query_services':
          await this.fulfillOk(route, { services: this.services })
          return
        default:
          // 未显式声明的端点：确定性空数据 + 记录（测试可对 unknown 端点断言）
          await this.fulfillOk(route, {})
          return
      }
    })
  }

  /** 过滤捕获请求 */
  ofEndpoint(endpoint: string): CapturedRequest[] {
    return this.requests.filter((request) => request.endpoint === endpoint)
  }

  hostRequests(): CapturedRequest[] {
    return this.requests.filter((request) => request.endpoint === 'cluster_timeseries' && request.params.group_by === 'host')
  }

  tsCombosRequests(): CapturedRequest[] {
    return this.requests.filter((request) => request.endpoint === 'cluster_timeseries')
  }
}

/** 本地临时凭据读取（只允许程序读取；任何调用方禁止打印/落盘内容） */
export function readLocalAuth(): { username: string; password: string; origin: string } {
  const path = '/tmp/opencode/cluster-overview-acceptance-20261104-native/private/local-auth.json'
  return JSON.parse(fs.readFileSync(path, 'utf8')) as { username: string; password: string; origin: string }
}

/** 通过真实本地 passwd 端点登录 harness（唯一允许的写操作：临时 authDB） */
export async function loginHarness(page: Page): Promise<void> {
  const auth = readLocalAuth()
  const response = await page.request.post(`${auth.origin}/joblens/auth/passwd/login`, {
    data: { username: auth.username, password: auth.password },
    headers: { Origin: auth.origin },
  })
  if (response.status() !== 200) {
    throw new Error(`harness passwd login failed with HTTP ${response.status()}`)
  }
  await response.dispose()
}

export interface ConsoleTrack {
  pageErrors: string[]
  consoleErrors: string[]
  requestFailed: Array<{ url: string; method: string; failure: string }>
  apiBadStatuses: Array<{ url: string; status: number }>
}

/** 收集 pageerror/console.error/requestfailed/非 2xx API 响应，供逐条判定 */
export function trackConsole(page: Page): ConsoleTrack {
  const track: ConsoleTrack = { pageErrors: [], consoleErrors: [], requestFailed: [], apiBadStatuses: [] }
  page.on('pageerror', (error) => track.pageErrors.push(String(error)))
  page.on('console', (message) => {
    if (message.type() === 'error') track.consoleErrors.push(message.text())
  })
  page.on('requestfailed', (request) => {
    track.requestFailed.push({ url: request.url(), method: request.method(), failure: request.failure()?.errorText ?? 'unknown' })
  })
  page.on('response', (response) => {
    const url = response.url()
    if (url.includes('/joblens/api/v2/') && response.status() >= 400) {
      track.apiBadStatuses.push({ url, status: response.status() })
    }
  })
  return track
}

/**
 * 生产 dist 真实 ECharts 实例 option 提取。
 * 组件 EchartsLine defineExpose(getInstance)；生产构建无 __vueParentComponent，
 * 从 #app.__vue_app__._container._vnode 递归 component/subTree/children 找 exposed.getInstance。
 * 只读取 chart.getOption()，不 mock 绘图、不注入业务 testhook。
 */
export async function collectChartOptions(page: Page): Promise<Array<Record<string, any>>> {
  return page.evaluate(() => {
    const out: Array<Record<string, any>> = []
    const seen = new Set<unknown>()
    const appEl = document.querySelector('#app') as { __vue_app__?: { _container?: { _vnode?: unknown } } } | null
    const root = appEl?.__vue_app__?._container?._vnode
    const visit = (vnode: unknown): void => {
      if (!vnode || typeof vnode !== 'object' || seen.has(vnode)) return
      seen.add(vnode)
      const v = vnode as Record<string, any>
      if (v.component) {
        const exposed = v.component.exposed
        if (exposed && typeof exposed.getInstance === 'function') {
          try {
            const instance = exposed.getInstance()
            if (instance && !instance.isDisposed()) out.push(instance.getOption())
          } catch { /* 实例回收竞态：跳过 */ }
        }
        visit(v.component.subTree)
      }
      const children = v.children
      if (Array.isArray(children)) {
        children.forEach(visit)
      } else if (children && typeof children === 'object') {
        for (const key of Object.keys(children)) {
          const slot = (children as Record<string, unknown>)[key]
          if (Array.isArray(slot)) slot.forEach(visit)
          else if (slot && typeof slot === 'object') visit(slot)
        }
      }
      if (v.suspense) visit(v.suspense.activeBranch)
      if (Array.isArray(v.dynamicChildren)) v.dynamicChildren.forEach(visit)
    }
    visit(root)
    return out
  })
}

/** getOption 会把单实例组件也归一为数组形态（ECharts 5 内部行为），统一取首项 */
export function axisOf(axis: unknown): Record<string, any> {
  return (Array.isArray(axis) ? axis[0] : axis) as Record<string, any>
}

/** 等待总览页首轮数据落地（stats 卡渲染 = overview 已应用） */
export async function waitOverviewLoaded(page: Page): Promise<void> {
  await page.locator('.stats-container .stat-card-total .stat-number').first().waitFor({ state: 'visible' })
}
