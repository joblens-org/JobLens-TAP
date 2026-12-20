import { onScopeDispose, ref, shallowReactive } from 'vue'
import { streamMonitorData, type ChartRequestWire, type DetailQuery } from '@/api/detailStream'
import { DetailStreamError, type SectionPatch } from '@/domain/detailStream'
import { emptyOutput, hasTimestamp, type DetailOutput, type EntitySeries } from '@/domain/detailEntities'
import { mergeInWorker } from '@/domain/detailWorker'
import { mergeDetailFragments } from '@/domain/detailMerge'
import { trimOutputToBudget } from '@/domain/detailBudget'
import { commitInterval, evict, intersect, planQuery, requeryFloor, type Interval } from '@/domain/coverage'
import { cropPayloadToWindow, jsonEquals, spliceOutsidePayload } from '@/domain/detailSplice'

/**
 * 详情流会话（v2 重构，todo #11）：三层状态——
 * - committed：即 chartData，面板渲染的唯一来源，只在轮次成功完成时原子写入；
 * - staging：本轮完整表示的缓冲（闭包私有，绝不部分发布）；
 * - inflight：每图一个 AbortController（单在途：新轮 abort 旧轮）。
 *
 * 首载：缓冲完整表示后一次提交（complete-then-show），截断/失败 → 显式错误态
 * （含重试提示）且不显示部分数据；刷新：旧图保持，staging 完整后原子替换受影响
 * 区间；深度相等不写 chartData。失败/取消/截断不推进覆盖（coverage.ts）。
 *
 * legacy 请求（outputs/sections/max_points）内部映射为单图 mode:"auto"；
 * v2 图级请求形状（todo #13 组装）：
 *   load({
 *     jobId, cluster_name, target_username?, user_groups?,
 *     start_time, end_time,                       // 顶层窗口须包住各图 [from, to]
 *     charts: [{
 *       chart_id: 'cpu-line',                     // 面板集合键，跨请求稳定
 *       outputs: { job_cpu: 'resources' },        // output -> section 映射
 *       metrics: ['value'],
 *       from: '2026-09-12T00:00:00Z', to: '2026-09-12T01:00:00Z',
 *       mode: 'auto', bucket_width_ms: 30000, target_points: pointBudget(图宽),
 *     }],
 *   })
 * 每图一个 HTTP 请求（charts 单元素数组），响应 meta.chart_id 回显归属。
 */

/** 每图的显示/查询计划（legacy 归一化为单图）。 */
interface ChartPlan {
  readonly chartId: string
  readonly outputs: readonly string[]
  readonly window: Interval
  readonly bucketWidthMs: number | null
  readonly targetPoints: number | null
  /** 调用方显式请求的表示：raw 恒定生效，auto/bucket 首轮仍交后端重新判定。 */
  readonly mode: 'auto' | 'raw' | 'bucket'
}

interface ChartPair { readonly plan: ChartPlan; readonly chart: ChartRequestWire | null; readonly legacy: boolean }

/** 首轮响应 v2 meta 声明的表示模式；v1 响应无声明 → 全 null（后续请求只能继续 auto）。 */
interface ChartMode {
  readonly representation: 'raw' | 'bucket' | null
  readonly bucketWidthMs: number | null
  readonly targetPoints: number | null
}

interface ChartSession {
  covered: Interval[]
  mode: ChartMode
  hasCommitted: boolean
  controller: AbortController | null
  roundSeq: number
}

/** 一轮批量请求中的一个图：会话 + 图描述 + 本图缺口区间 + 是否整窗重评估。 */
interface BatchEntry {
  readonly session: ChartSession
  readonly pair: ChartPair
  readonly span: Interval
  readonly fullRebuild: boolean
}

/** 批量轮内单图的可变状态（staging / flush 队列 / 模式声明 / 收尾）。 */
interface EntryState {
  readonly entry: BatchEntry
  readonly firstLoad: boolean
  readonly stale: () => boolean
  readonly staging: Record<string, DetailOutput>
  declared: { representation: 'raw' | 'bucket' | null; bucketWidthMs: number | null; targetPoints: number | null }
  pending: SectionPatch[]
  bytes: number
  timer: ReturnType<typeof setTimeout> | undefined
  processing: Promise<void>
  completeUntil: number | null
  failure: string | undefined
}

interface RoundOutcome {
  readonly kind: 'success' | 'failure' | 'stale'
  readonly error?: string
  readonly firstLoad: boolean
  /** 本图的 output 集合（用于把失败映射为面板级错误态）。 */
  readonly outputs: readonly string[]
}

export function useDetailStream() {
  const chartData = shallowReactive<Record<string, DetailOutput>>({})
  /** 面板级错误态：output → 最近一轮失败原因，成功轮清除；无数据的失败图不再静默空态。 */
  const chartErrors = shallowReactive<Record<string, string>>({})
  const errorKind = ref('')
  const metadata = shallowReactive<Record<string, unknown>>({})
  const status = ref('')
  const loading = ref(false)
  const queue = shallowReactive({ retainedBytes: 0, peakBytes: 0, processingBatches: 0, peakBatches: 0 })
  const sessions = new Map<string, ChartSession>()
  const liveRounds = new Set<{ retainedBytes: number }>()
  let identity = ''
  let loadingCount = 0

  function sessionOf(plan: ChartPlan): ChartSession {
    const existing = sessions.get(plan.chartId)
    if (existing) return existing
    const created: ChartSession = { covered: [], mode: { representation: null, bucketWidthMs: null, targetPoints: null }, hasCommitted: false, controller: null, roundSeq: 0 }
    sessions.set(plan.chartId, created)
    return created
  }

  // 中止 = 先递增 roundSeq（旧轮立即变陈旧，绝不写 staging/覆盖/状态）再 abort。
  function abortSession(session: ChartSession) {
    session.roundSeq++
    session.controller?.abort()
  }

  function cancel() {
    for (const session of sessions.values()) abortSession(session)
    loading.value = false
    status.value = 'Cancelled · Partial data retained'
  }

  function clear() {
    cancel()
    sessions.clear()
    identity = ''
    for (const key of Object.keys(chartData)) delete chartData[key]
    for (const key of Object.keys(metadata)) delete metadata[key]
    for (const key of Object.keys(chartErrors)) delete chartErrors[key]
  }

  function settleRetained(round: { retainedBytes: number }, delta: number) {
    round.retainedBytes = Math.max(0, round.retainedBytes + delta)
    let total = 0
    for (const live of liveRounds) total += live.retainedBytes
    queue.retainedBytes = total
    if (delta > 0) queue.peakBytes = Math.max(queue.peakBytes, total)
  }

  function chartPairs(query: DetailQuery): { base: DetailQuery; pairs: ChartPair[] } {
    const base: DetailQuery = { ...query, charts: undefined, since: undefined }
    if (query.charts && query.charts.length > 0) {
      return {
        base,
        pairs: query.charts.map(chart => ({
          plan: { chartId: chart.chart_id, outputs: Object.keys(chart.outputs), window: { start: Date.parse(chart.from), end: Date.parse(chart.to) }, bucketWidthMs: chart.bucket_width_ms ?? null, targetPoints: chart.target_points ?? null, mode: chart.mode ?? 'auto' },
          chart,
          legacy: false,
        })),
      }
    }
    return {
      base,
      pairs: [{
        plan: { chartId: 'default', outputs: query.outputs ?? [], window: { start: Date.parse(query.start_time), end: Date.parse(query.end_time ?? new Date().toISOString()) }, bucketWidthMs: null, targetPoints: query.max_points ?? null, mode: 'auto' },
        chart: null,
        legacy: true,
      }],
    }
  }

  function resolutionChanged(session: ChartSession, plan: ChartPlan): boolean {
    if (session.mode.representation === null) return false
    if (plan.targetPoints !== null && session.mode.targetPoints !== null && plan.targetPoints !== session.mode.targetPoints) return true
    if (plan.bucketWidthMs !== null && session.mode.bucketWidthMs !== null && plan.bucketWidthMs !== session.mode.bucketWidthMs) return true
    return false
  }

  // 有界留存：数据与覆盖在（显示窗口 ± 回查跨度）外同步淘汰。
  function retain(session: ChartSession, plan: ChartPlan) {
    const now = Math.min(Date.now(), plan.window.end)
    const span = requeryFloor(now, session.mode.bucketWidthMs)
    const keep: Interval = { start: plan.window.start - span, end: plan.window.end + span }
    session.covered = evict(session.covered, keep)
    if (!session.hasCommitted) return
    for (const output of plan.outputs) {
      const committed = chartData[output]
      if (!committed) continue
      const entities: Record<string, EntitySeries> = {}
      let changed = false
      for (const [key, entry] of Object.entries(committed.entities)) {
        const payload = cropPayloadToWindow(entry.payload, keep)
        entities[key] = payload === entry.payload ? entry : { ...entry, payload }
        changed ||= payload !== entry.payload
      }
      if (changed) chartData[output] = { ...committed, entities }
    }
  }

  function spliceOutput(committed: DetailOutput, replace: Interval): DetailOutput {
    const entities: Record<string, EntitySeries> = {}
    for (const [key, entry] of Object.entries(committed.entities)) {
      entities[key] = { ...entry, payload: spliceOutsidePayload(entry.payload, [replace]) }
    }
    return { entities, statistics: committed.statistics, complete: true }
  }

  // 原子替换：committed 在 [replace) 内的旧点挖除后与 staging 并集——
  // 区间内全新、区间外保留；staging 无该实体时仅挖除（空结果清旧的实现点）。
  function mergeCommitted(committed: DetailOutput, staged: DetailOutput, replace: Interval, window: Interval): DetailOutput {
    const entities: Record<string, EntitySeries> = {}
    for (const [key, stagedEntry] of Object.entries(staged.entities)) {
      const prior = committed.entities[key]
      let payload = stagedEntry.payload
      if (prior) {
        const merged = mergeDetailFragments(spliceOutsidePayload(prior.payload, [replace]), [stagedEntry.payload], window)
        if (hasTimestamp(merged)) payload = merged
      }
      entities[key] = { ...stagedEntry, payload }
    }
    for (const [key, prior] of Object.entries(committed.entities)) {
      if (key in entities) continue
      entities[key] = { ...prior, payload: spliceOutsidePayload(prior.payload, [replace]) }
    }
    return { entities, statistics: { ...committed.statistics, ...staged.statistics }, complete: true }
  }

  function commitRound(
    session: ChartSession,
    plan: ChartPlan,
    staging: Record<string, DetailOutput>,
    commit: Interval,
    fullRebuild: boolean,
    declared: ChartMode,
  ) {
    // 表示切换 = entity 形状不兼容（bucket：host:""/aggregation:"raw"；raw：
    // min|max/真实 host），必须整窗清空重建，禁止把两种 entity 合入同一个
    // DetailOutput（否则 EntityPanel.projected 只取 groups[0] 导致图表塌缩）。
    const modeChanged = session.hasCommitted && declared.representation !== null && (
      declared.representation !== session.mode.representation
      || (declared.representation === 'bucket' && declared.bucketWidthMs !== session.mode.bucketWidthMs)
    )
    // 提交前按图表 target_points 收敛时间轴：raw 载荷轴是"请求窗口的等分网格"，
    // 不做这一步时每次增量刷新都会把整张网格并进 committed（轴单调增长 → 10001
    // 点上限 → 该图永久失败）。预算来自图级请求，legacy 退化为 max_points。
    const budgeted = (candidate: DetailOutput): DetailOutput => {
      const budget = plan.targetPoints ?? 0
      return budget >= 2 ? trimOutputToBudget(candidate, budget) : candidate
    }
    if (fullRebuild || modeChanged) {
      for (const output of plan.outputs) {
        const staged = staging[output]
        const candidate = budgeted(staged ? { ...staged, complete: true } : emptyOutput())
        if (!jsonEquals(candidate, chartData[output])) chartData[output] = candidate
      }
      session.covered = commitInterval([], commit, true)
      session.mode = declared
    } else {
      for (const output of plan.outputs) {
        const staged = staging[output]
        const committed = chartData[output]
        let candidate: DetailOutput | undefined
        if (staged && committed) candidate = mergeCommitted(committed, staged, commit, plan.window)
        else if (staged) candidate = { ...staged, complete: true }
        else if (committed) candidate = spliceOutput(committed, commit)
        if (candidate) {
          const trimmed = budgeted(candidate)
          if (!jsonEquals(trimmed, chartData[output])) chartData[output] = trimmed
        }
      }
      session.covered = commitInterval(session.covered, commit, true)
      if (declared.representation !== null) session.mode = declared
    }
    session.hasCommitted = true
  }

  // 单请求承载当前 tab 的全部图（决策 D1）：一次 HTTP 即全部 charts[]，
  // 既不触发 subject 准入上限，也让上游 TAP 分支复用；legacy 平铺请求保持单图。
  function wireBody(base: DetailQuery, entries: readonly BatchEntry[]): DetailQuery {
    const legacyEntry = entries.find(entry => entry.pair.legacy)
    if (legacyEntry) {
      const since = legacyEntry.span.start > legacyEntry.pair.plan.window.start ? new Date(legacyEntry.span.start).toISOString() : undefined
      return since ? { ...base, since } : base
    }
    const windows = entries.map(entry => entry.pair.plan.window)
    return {
      ...base,
      start_time: new Date(Math.min(...windows.map(window => window.start))).toISOString(),
      end_time: new Date(Math.max(...windows.map(window => window.end))).toISOString(),
      charts: entries.map(entry => {
        const chart = entry.pair.chart
        if (!chart) throw new DetailStreamError('invalid_request', 'v2 round without chart descriptor')
        const mode = roundMode(entry.session, entry.pair.plan, entry.fullRebuild)
        return {
          ...chart,
          from: new Date(entry.span.start).toISOString(),
          to: new Date(entry.span.end).toISOString(),
          mode: mode.mode,
          ...(mode.bucketWidthMs !== null ? { bucket_width_ms: mode.bucketWidthMs } : {}),
          ...(mode.targetPoints !== null ? { target_points: mode.targetPoints } : {}),
        }
      }),
    }
  }

  function roundMode(session: ChartSession, plan: ChartPlan, fullRebuild: boolean): { mode: 'auto' | 'raw' | 'bucket'; bucketWidthMs: number | null; targetPoints: number | null } {
    if (plan.mode === 'raw') return { mode: 'raw', bucketWidthMs: null, targetPoints: plan.targetPoints }
    if (fullRebuild || session.mode.representation === null) return { mode: 'auto', bucketWidthMs: plan.bucketWidthMs, targetPoints: plan.targetPoints }
    if (session.mode.representation === 'raw') return { mode: 'raw', bucketWidthMs: null, targetPoints: session.mode.targetPoints }
    return { mode: 'bucket', bucketWidthMs: session.mode.bucketWidthMs, targetPoints: session.mode.targetPoints }
  }

  // 批量轮：一个 HTTP 请求承载 entries 里的全部图；每图保留独立的
  // staging / flush / 模式声明 / 收尾状态，按 section 帧的 chart_id 路由。
  async function runRounds(entries: readonly BatchEntry[], base: DetailQuery): Promise<RoundOutcome[]> {
    const controller = new AbortController()
    const signal = controller.signal
    const round = { retainedBytes: 0 }
    liveRounds.add(round)
    loadingCount++
    const states = new Map<string, EntryState>()
    for (const entry of entries) {
      const { session, pair } = entry
      session.controller = controller
      const seq = ++session.roundSeq
      states.set(pair.plan.chartId, {
        entry,
        firstLoad: !session.hasCommitted,
        stale: () => session.roundSeq !== seq,
        staging: {},
        declared: { representation: null, bucketWidthMs: null, targetPoints: null },
        pending: [],
        bytes: 0,
        timer: undefined,
        processing: Promise.resolve(),
        completeUntil: null,
        failure: undefined,
      })
    }
    // v2 多图流统一带 chart_id；legacy 与单图替身帧无该键时回落到唯一图。
    const route = (data: SectionPatch): EntryState | undefined => {
      const chartId = typeof data.chart_id === 'string' ? data.chart_id : entries.length === 1 ? entries[0].pair.plan.chartId : undefined
      return chartId === undefined ? undefined : states.get(chartId)
    }
    const request = wireBody(base, entries)
    const outcomes: RoundOutcome[] = []
    const fail = (error: unknown) => {
      const message = error instanceof Error ? error.message : 'Stream failed'
      for (const state of states.values()) {
        const { firstLoad } = state
        const outputs = state.entry.pair.plan.outputs
        outcomes.push(state.stale() ? { kind: 'stale', firstLoad, outputs } : { kind: 'failure', error: message, firstLoad, outputs })
      }
    }
    const flush = (state: EntryState) => {
      clearTimeout(state.timer)
      state.timer = undefined
      const batch = state.pending
      const batchBytes = state.bytes
      state.pending = []
      state.bytes = 0
      state.processing = state.processing.then(async () => {
        if (!batch.length || state.stale()) return
        queue.processingBatches++
        queue.peakBatches = Math.max(queue.peakBatches, queue.processingBatches)
        try {
          const updates = await mergeInWorker({ prior: state.staging, patches: batch, window: state.entry.pair.plan.window }, signal)
          if (state.stale()) return
          Object.assign(state.staging, updates)
        } finally {
          settleRetained(round, -batchBytes)
          queue.processingBatches--
        }
      })
      return state.processing
    }
    try {
      for await (const event of streamMonitorData(request, signal)) {
        await Promise.all([...states.values()].map(state => state.processing))
        switch (event.type) {
          case 'meta': {
            // meta 刻意不携带 representation（后端 detail_metadata.py 文档化：
            // 表示由流式管线在 section/done 帧决定），仅存档诊断。
            for (const state of states.values()) {
              if (state.stale()) continue
              metadata[state.entry.pair.plan.chartId] = event.data
            }
            break
          }
          case 'section': {
            const state = route(event.data)
            if (!state) throw new DetailStreamError('unexpected_section')
            const { plan, legacy } = { plan: state.entry.pair.plan, legacy: state.entry.pair.legacy }
            if (!plan.outputs.includes(event.data.output)) throw new DetailStreamError('unexpected_section')
            if (legacy && !(base.sections ?? []).includes(event.data.section)) throw new DetailStreamError('unexpected_section')
            // 表示声明的真实来源：v2 后端在 section 帧顶层携带
            // representation/bucket_width_ms（BLOCKER-1）。
            const representation = event.data.representation
            if (representation === 'raw' || representation === 'bucket') {
              state.declared.representation = representation
              const width = event.data.bucket_width_ms
              state.declared.bucketWidthMs = typeof width === 'number' && Number.isFinite(width) ? width : null
            }
            // 诊断（只读）：尾批 tail_incomplete 标记提升到 metadata，仅状态翻转时写；
            // 陈旧世代不得写诊断（LOW-11）。
            if (!state.stale()) {
              const tail = event.data.tail_incomplete === true
              const priorMeta = metadata[plan.chartId] as Record<string, unknown> | undefined
              if (!priorMeta || priorMeta.tail_incomplete !== tail) metadata[plan.chartId] = { ...(priorMeta ?? {}), tail_incomplete: tail }
            }
            state.pending.push(event.data)
            const frameBytes = JSON.stringify(event.data).length * 2
            state.bytes += frameBytes
            settleRetained(round, frameBytes)
            if (state.pending.length >= 128 || state.bytes >= 1024 * 1024) await flush(state)
            else if (!state.timer) state.timer = setTimeout(() => { void flush(state).catch(error => { if (!state.stale()) controller.abort(error) }) }, 100)
            break
          }
          case 'done': {
            await Promise.all([...states.values()].map(state => flush(state)))
            for (const state of states.values()) {
              if (event.data.complete && !event.data.truncated && event.data.covered_until) state.completeUntil = Date.parse(event.data.covered_until)
              else state.failure = event.data.stop_reason || 'incomplete'
              // 表示声明的权威来源之一：done.resolution 携带 representation/
              // bucket_width_ms/target_points（meta 不发）。section 逐图更精确，
              // 故仅在无 section 的图上用 done 兜底；raw 无桶轴，宽度归 null。
              const resolution = event.data.resolution
              if (resolution) {
                if (state.declared.representation === null) {
                  const representation = resolution.representation
                  if (representation === 'raw' || representation === 'bucket') {
                    state.declared.representation = representation
                    const width = resolution.bucket_width_ms
                    state.declared.bucketWidthMs = representation === 'bucket' && typeof width === 'number' && Number.isFinite(width) ? width : null
                  }
                }
                if (state.declared.targetPoints === null) {
                  const target = resolution.target_points
                  if (typeof target === 'number' && Number.isFinite(target)) state.declared.targetPoints = target
                }
              }
              // 诊断（只读）：per-chart resolution 与 covered_until 并入 metadata 供调试页展示。
              if (!state.stale()) {
                const chartId = state.entry.pair.plan.chartId
                const priorMeta = metadata[chartId] as Record<string, unknown> | undefined
                metadata[chartId] = {
                  ...(priorMeta ?? {}),
                  ...(event.data.covered_until ? { covered_until: event.data.covered_until } : {}),
                  ...(event.data.resolution ? { resolution: event.data.resolution } : {}),
                }
              }
            }
            break
          }
          case 'error': throw new DetailStreamError(event.data.kind, event.data.message)
          default: { const unreachable: never = event; return unreachable }
        }
      }
      await Promise.all([...states.values()].map(state => state.processing))
      for (const state of states.values()) {
        const { session, pair, span, fullRebuild } = state.entry
        if (state.stale()) {
          outcomes.push({ kind: 'stale', firstLoad: state.firstLoad, outputs: pair.plan.outputs })
          continue
        }
        if (state.failure === undefined && state.completeUntil !== null && Number.isFinite(state.completeUntil)) {
          const commitEnd = Math.min(span.end, state.completeUntil)
          if (commitEnd > span.start) {
            commitRound(session, pair.plan, state.staging, { start: span.start, end: commitEnd }, fullRebuild, state.declared)
            outcomes.push({ kind: 'success', firstLoad: state.firstLoad, outputs: pair.plan.outputs })
            continue
          }
          state.failure = 'server coverage precedes the queried interval'
        }
        outcomes.push({ kind: 'failure', error: state.failure ?? 'stream ended without coverage', firstLoad: state.firstLoad, outputs: pair.plan.outputs })
      }
    } catch (error) {
      fail(error)
      if ([...states.values()].some(state => !state.stale())) errorKind.value = error instanceof DetailStreamError ? error.kind : ''
    } finally {
      for (const state of states.values()) {
        clearTimeout(state.timer)
        state.pending = []
        if (state.entry.session.controller === controller) state.entry.session.controller = null
      }
      settleRetained(round, -round.retainedBytes)
      liveRounds.delete(round)
      loadingCount--
      if (loadingCount <= 0) {
        loadingCount = 0
        loading.value = false
      }
    }
    return outcomes
  }

  async function load(query: DetailQuery, incremental = false): Promise<void> {
    const { base, pairs } = chartPairs(query)
    const scope = JSON.stringify([base.jobId, base.cluster_name, base.target_username, base.user_groups])
    if (identity !== scope) {
      for (const session of sessions.values()) abortSession(session)
      sessions.clear()
      for (const key of Object.keys(chartData)) delete chartData[key]
      for (const key of Object.keys(metadata)) delete metadata[key]
      // 作业身份切换：上一作业的面板错误态必须一并清除（LOW-11）。
      for (const key of Object.keys(chartErrors)) delete chartErrors[key]
      identity = scope
    }
    // 面板切换：本轮未涉及的图中止并丢弃
    const active = new Set(pairs.map(pair => pair.plan.chartId))
    for (const [chartId, session] of sessions) {
      if (!active.has(chartId)) {
        abortSession(session)
        sessions.delete(chartId)
      }
    }
    const entries: BatchEntry[] = []
    for (const pair of pairs) {
      const { plan } = pair
      if (!Number.isFinite(plan.window.start) || !(plan.window.end > plan.window.start)) continue
      const session = sessionOf(plan)
      abortSession(session) // 单在途：新刷新 abort 该图旧请求
      const fullRebuild = !session.hasCommitted || resolutionChanged(session, plan)
      retain(session, plan)
      const now = Math.min(Date.now(), plan.window.end)
      const planned = incremental && !fullRebuild
        ? intersect(planQuery(plan.window, session.covered, [], session.mode.bucketWidthMs, now), [plan.window])
        : [{ start: plan.window.start, end: plan.window.end }]
      if (!planned.length) continue // 无缺口无回查 → 本图 no-op（不发请求、不写状态）
      const span: Interval = { start: planned[0].start, end: pair.legacy ? plan.window.end : planned[planned.length - 1].end }
      entries.push({ session, pair, span, fullRebuild })
    }
    if (!entries.length) return
    loading.value = true
    errorKind.value = ''
    status.value = 'Loading monitoring data…'
    const outcomes = await runRounds(entries, base)
    if (outcomes.some(outcome => outcome.kind === 'stale')) return
    for (const outcome of outcomes) {
      for (const output of outcome.outputs) {
        if (outcome.kind === 'failure') chartErrors[output] = outcome.error ?? 'Stream failed'
        else if (outcome.kind === 'success') delete chartErrors[output]
      }
    }
    const failed = outcomes.filter(outcome => outcome.kind === 'failure')
    if (!failed.length) {
      for (const session of sessions.values()) {
        if (session.mode.representation === 'bucket' && session.mode.bucketWidthMs !== null) {
          status.value = `Complete · Bucketed (${session.mode.bucketWidthMs}ms)`
          return
        }
      }
      status.value = 'Complete · Full-resolution detail'
      return
    }
    const message = failed[failed.length - 1]?.error ?? 'Stream failed'
    const allFirstLoad = failed.length === outcomes.length && failed.every(outcome => outcome.firstLoad)
    status.value = `${allFirstLoad ? 'Failed to load' : 'Partial data'} · ${message} · Retry or narrow the time range`
  }

  const visibility = () => { if (document.hidden) { cancel(); status.value = 'Paused while hidden' } }
  document.addEventListener('visibilitychange', visibility)
  onScopeDispose(() => { clear(); document.removeEventListener('visibilitychange', visibility) })
  return { chartData, chartErrors, status, loading, errorKind, metadata, queue, load, clear, cancel }
}
