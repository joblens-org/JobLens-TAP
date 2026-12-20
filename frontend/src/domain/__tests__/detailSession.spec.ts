import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { effectScope, watch } from 'vue'
import { useDetailStream } from '../../views/joblens/detail/composables/useDetailStream'
import * as worker from '../detailWorker'

const streams: ReadableStreamDefaultController<Uint8Array>[] = []
const queries: Record<string, unknown>[] = []
const signals: AbortSignal[] = []
const encode = (type: string, data: unknown) => new TextEncoder().encode(JSON.stringify({ type, data }) + '\n')
const query = { jobId: '123', cluster_name: 'test', start_time: '2026-09-12T00:00:00Z', end_time: '2026-09-12T01:00:00Z', sections: ['fileio'], outputs: ['job_io'], max_points: 1200 }
// v2 图级请求形状（todo #13 组装的形态；本套件用它驱动模式持久化场景）
const v2query = {
  jobId: '123', cluster_name: 'test',
  start_time: '2026-09-12T00:00:00Z', end_time: '2026-09-12T01:00:00Z',
  charts: [{ chart_id: 'cpu', outputs: { job_io: 'fileio' }, metrics: ['read_iops'], from: '2026-09-12T00:00:00Z', to: '2026-09-12T01:00:00Z', mode: 'auto' as const, bucket_width_ms: 30000, target_points: 120 }],
}
let scope = effectScope()
beforeEach(() => {
  streams.length = 0; queries.length = 0; signals.length = 0
  scope = effectScope()
  vi.stubGlobal('document', new EventTarget())
  vi.stubGlobal('window', { __csrfToken: 'csrf-test' })
  vi.stubGlobal('fetch', vi.fn((_url: string, init: RequestInit) => {
    queries.push(JSON.parse(String(init.body)))
    if (init.signal) signals.push(init.signal)
    expect(init.credentials).toBe('include')
    expect(init.headers).toMatchObject({ 'X-CSRF-Token': 'csrf-test' })
    return Promise.resolve(new Response(new ReadableStream<Uint8Array>({ start(controller) { streams.push(controller) } }), { headers: { 'Content-Type': 'application/x-ndjson' } }))
  }))
})
afterEach(() => { scope.stop(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

// —— 帧构造辅助：固定窗口 [00:00, 01:00)，所有 since/from 断言均可确定性推导 ——
type Frame = { type: string; data: unknown }
const metaV1 = (): Frame => ({ type: 'meta', data: { protocol_version: 1, from: query.start_time, to: query.end_time } })
const metaV2 = (extra: Record<string, unknown> = {}): Frame => ({ type: 'meta', data: { protocol_version: 2, from: query.start_time, to: query.end_time, ...extra } })
const sectionFrame = (times: readonly string[], values: readonly number[]): Frame => ({ type: 'section', data: { output: 'job_io', section: 'fileio', mode: 'merge', entity: { collector: 'new_io_usage', cluster: 'c', host: 'node-a' }, payload: { timestamp: [...times], value: { read_iops: [...values] } } } })
const chartSection = (chartId: string, output: string, section: string): Frame => ({ type: 'section', data: { chart_id: chartId, output, section, mode: 'merge', entity: { collector: 'cpumem', cluster: 'c', host: 'node-a' }, payload: { timestamp: ['2026-09-12T00:10:00Z'], value: { read_iops: [7] } } } })
// 真实 v2 帧形态：表示只在 section 顶层（representation/bucket_width_ms）与
// done.resolution 上，meta 刻意不发（见 backend/services/detail_metadata.py）。
const chartSectionMode = (chartId: string, output: string, section: string, representation: 'raw' | 'bucket', bucketWidthMs?: number): Frame => ({
  type: 'section',
  data: {
    chart_id: chartId, output, section, mode: 'merge',
    representation,
    ...(bucketWidthMs !== undefined ? { bucket_width_ms: bucketWidthMs } : {}),
    entity: { collector: 'cpumem', cluster: 'c', host: representation === 'bucket' ? '' : 'node-a' },
    aggregation: representation === 'bucket' ? 'raw' : 'min',
    payload: representation === 'bucket'
      ? { timestamp: ['2026-09-12T00:10:00Z'], value: { read_iops: [{ min: 7, max: 7 }] } }
      : { timestamp: ['2026-09-12T00:10:00Z'], value: { read_iops: [7] } },
  },
})
const doneResolved = (coveredUntil: string, representation: 'raw' | 'bucket', bucketWidthMs: number | null, targetPoints: number, complete = true): Frame => ({
  type: 'done',
  data: { complete, truncated: !complete, stop_reason: '', returned: 1, covered_until: coveredUntil, resolution: { representation, bucket_width_ms: bucketWidthMs, target_points: targetPoints } },
})
const doneFrame = (coveredUntil: string, complete = true, returned = 1): Frame => ({ type: 'done', data: { complete, truncated: !complete, stop_reason: '', returned, covered_until: coveredUntil } })
function write(index: number, frame: Frame) { streams[index].enqueue(encode(frame.type, frame.data)) }
function send(index: number, frames: readonly Frame[]) {
  for (const frame of frames) write(index, frame)
  streams[index].close()
}
type Session = ReturnType<typeof useDetailStream>
function count(session: Session): number {
  const output = session.chartData.job_io
  if (!output) return 0
  return Object.values(output.entities).reduce((total, entity) => total + entity.payload.timestamp.length, 0)
}
function values(session: Session): number[] {
  const entity = Object.values(session.chartData.job_io?.entities ?? {})[0]
  const value = entity?.payload.value
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return []
  const series = value.read_iops
  return Array.isArray(series) ? series.filter((item): item is number => typeof item === 'number') : []
}

it('backpressures timed frames while a worker takes two seconds', async () => {
  const original = worker.mergeInWorker
  vi.spyOn(worker, 'mergeInWorker').mockImplementation(async (input, signal) => {
    await new Promise(resolve => setTimeout(resolve, 2000))
    return original(input, signal)
  })
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const load = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  write(0, metaV1())
  for (let i = 0; i < 25; i++) {
    streams[0].enqueue(encode('section', { output: 'job_io', section: 'fileio', mode: 'merge', entity: { collector: 'io', cluster: 'c', host: 'a' }, payload: { timestamp: ['2026-09-12T00:59:00Z'], value: [i], padding: 'x'.repeat(100 * 1024) } }))
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  write(0, doneFrame(query.end_time))
  streams[0].close()
  await load
  expect(session.queue.peakBatches).toBe(1)
  expect(session.queue.peakBytes).toBeLessThan(1300000)
  expect(session.queue.retainedBytes).toBe(0)
}, 20000)

it('zero-clear: committed point count never drops to zero across a multi-frame refresh', async () => {
  const observed: number[] = []
  const session = scope.run(() => {
    const created = useDetailStream()
    watch(() => created.chartData.job_io, () => observed.push(count(created)), { flush: 'sync' })
    return created
  })
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z', '2026-09-12T00:58:00Z'], [7, 7]), doneFrame('2026-09-12T00:59:00Z')])
  await first
  expect(count(session)).toBe(2)
  // When：多帧刷新（覆盖缺口 [00:59, 01:00)），期间逐帧采样已提交点数
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  write(1, metaV1())
  write(1, sectionFrame(['2026-09-12T00:59:30Z'], [8]))
  observed.push(count(session))
  write(1, sectionFrame(['2026-09-12T00:59:45Z'], [9]))
  observed.push(count(session))
  write(1, doneFrame('2026-09-12T01:00:00Z'))
  streams[1].close()
  observed.push(count(session))
  await second
  observed.push(count(session))
  // Then：任何观察步（含每次真实写入后的同步采样）点数都严格大于零
  expect(observed.length).toBeGreaterThanOrEqual(4)
  expect(observed.every(total => total > 0)).toBe(true)
  expect(count(session)).toBe(4)
})

it('mid-stream error preserves committed data and does not advance coverage', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T00:59:00Z')])
  await first
  // When：刷新轮中途收到 error 帧
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  send(1, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), { type: 'error', data: { kind: 'tap_upstream', message: 'upstream failed' } }])
  await second
  // Then：旧数据原样保留，覆盖未推进（第三次增量仍从 00:59:00 起查）
  expect(values(session)).toEqual([7])
  expect(session.errorKind.value).toBe('tap_upstream')
  expect(session.status.value).toContain('Partial data')
  const third = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  expect(queries[2].since).toBe('2026-09-12T00:59:00.000Z')
  send(2, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), doneFrame('2026-09-12T01:00:00Z')])
  await third
  expect(values(session)).toEqual([7, 8])
})

it('external cancel preserves committed data and does not advance coverage', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T00:59:00Z')])
  await first
  // When：刷新轮进行中外部分流
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  write(1, metaV1())
  write(1, sectionFrame(['2026-09-12T00:59:30Z'], [8]))
  session.cancel()
  await second
  // Then：旧数据保留、覆盖未推进、状态为取消
  expect(values(session)).toEqual([7])
  expect(session.status.value).toContain('Cancelled')
  const third = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  expect(queries[2].since).toBe('2026-09-12T00:59:00.000Z')
  send(2, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), doneFrame('2026-09-12T01:00:00Z')])
  await third
  expect(values(session)).toEqual([7, 8])
})

// 语义改写决策：v2 约定"成功的空响应 = 该区间已覆盖 + 清除区间内旧数据"，
// 取代旧断言"空增量响应保留历史"（决策固化见 coverage.spec.ts 顶部注释与 task-9 learnings）。
it('empty-result clears stale data only inside its interval and marks it covered', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z', '2026-09-12T00:30:00Z'], [7, 8]), doneFrame('2026-09-12T00:20:00Z')])
  await first
  expect(values(session)).toEqual([7, 8])
  // When：刷新轮覆盖 [00:20:00, 01:00:00)（缺口 ∪ 回查跨度），响应为空（returned 0）
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  expect(queries[1].since).toBe('2026-09-12T00:20:00.000Z')
  send(1, [metaV1(), doneFrame('2026-09-12T01:00:00Z', true, 0)])
  await second
  // Then：区间内的 00:30 被清除，区间外的 00:10 保留
  expect(values(session)).toEqual([7])
  expect(count(session)).toBe(1)
  // 且空成功把该区间记为覆盖：下一次增量的起点收窄为纯回查跨度（00:59:00），
  // 而非仍停在缺口起点（00:20:00）——覆盖是否推进的直接可观察证据
  const third = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  expect(queries[2].since).toBe('2026-09-12T00:59:00.000Z')
  send(2, [metaV1(), doneFrame('2026-09-12T01:00:00Z', true, 0)])
  await third
  expect(values(session)).toEqual([7])
})

it('atomic swap: old representation stays committed until staging completes, swapping exactly once', async () => {
  const writes: number[] = []
  const session = scope.run(() => {
    const created = useDetailStream()
    watch(() => created.chartData.job_io, () => writes.push(count(created)), { flush: 'sync' })
    return created
  })
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T00:59:00Z')])
  await first
  expect(writes).toEqual([1])
  // When：刷新轮 staging 进行中（已收到新帧但未完成）
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  write(1, metaV1())
  write(1, sectionFrame(['2026-09-12T00:59:30Z'], [8]))
  await new Promise(resolve => setTimeout(resolve, 150))
  // Then：committed 仍是旧表示，期间零次写入
  expect(values(session)).toEqual([7])
  expect(writes).toEqual([1])
  write(1, doneFrame('2026-09-12T01:00:00Z'))
  streams[1].close()
  await second
  // 完成后恰好一次交换（首次提交 1 点 + 新帧 1 点 = 2 点）
  expect(writes).toEqual([1, 2])
  expect(values(session)).toEqual([7, 8])
})

it('no-op refresh: identical data produces no chartData write', async () => {
  const writes: number[] = []
  const session = scope.run(() => {
    const created = useDetailStream()
    watch(() => created.chartData.job_io, () => writes.push(count(created)), { flush: 'sync' })
    return created
  })
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z', '2026-09-12T00:59:30Z'], [7, 8]), doneFrame('2026-09-12T00:59:30Z')])
  await first
  expect(writes).toEqual([2])
  // When：刷新轮返回与已提交内容完全相同的数据
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  send(1, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), doneFrame('2026-09-12T01:00:00Z')])
  await second
  // Then：深度相等 → 不写 chartData（写入计数停在首次提交）
  expect(writes).toEqual([2])
  expect(values(session)).toEqual([7, 8])
})

it('mode persistence: section/done declaration carries into later requests; resolution change re-evaluates from auto', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(v2query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  // meta 不含 representation（真实契约）；表示只在 section 顶层与 done.resolution。
  send(0, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'bucket', 30000), doneResolved('2026-09-12T00:59:00Z', 'bucket', 30000, 120)])
  await first
  // When：同分辨率增量请求
  const second = session.load(v2query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  const carried = (queries[1] as { charts: { mode: string; bucket_width_ms: number; target_points: number; from: string; to: string }[] }).charts[0]
  // Then：显式携带首轮声明的模式与参数（bucket 保持 bucket 及其宽度）
  expect(carried.mode).toBe('bucket')
  expect(carried.bucket_width_ms).toBe(30000)
  expect(carried.target_points).toBe(120)
  expect(carried.from).toBe('2026-09-12T00:59:00.000Z')
  expect(carried.to).toBe('2026-09-12T01:00:00.000Z')
  send(1, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'bucket', 30000), doneResolved('2026-09-12T01:00:00Z', 'bucket', 30000, 120)])
  await second
  // When：分辨率变化（target_points 120 → 60）
  const changed = { ...v2query, charts: [{ ...v2query.charts[0], target_points: 60 }] }
  const third = session.load(changed, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  const reevaluated = (queries[2] as { charts: { mode: string; target_points: number; from: string }[] }).charts[0]
  // Then：回到 auto、整窗重评估
  expect(reevaluated.mode).toBe('auto')
  expect(reevaluated.target_points).toBe(60)
  expect(reevaluated.from).toBe('2026-09-12T00:00:00.000Z')
  send(2, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T01:00:00Z', 'raw', null, 60)])
  await third
  // 表示 bucket→raw：整窗重建后只剩 raw entity，状态回到全分辨率
  expect(session.status.value).toContain('Full-resolution')
})

it('representation change clears committed entity shapes instead of merging them', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(v2query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'bucket', 30000), doneResolved('2026-09-12T00:59:00Z', 'bucket', 30000, 120)])
  await first
  const before = Object.keys(session.chartData.job_io?.entities ?? {})
  expect(before).toHaveLength(1)
  // When：同分辨率增量轮请求携带 bucket，但服务端改发 raw 形状
  const second = session.load(v2query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  send(1, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T01:00:00Z', 'raw', null, 120)])
  await second
  const after = Object.keys(session.chartData.job_io?.entities ?? {})
  // Then：整窗清空重建——只剩 raw entity，bucket entity 不残留
  expect(after).toHaveLength(1)
  expect(after).not.toEqual(before)
})

it('polling refresh issues a genuine delta request that includes the requery span', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(v2query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  const firstChart = (queries[0] as { charts: { from: string; to: string }[] }).charts[0]
  // 首载整窗
  expect(firstChart.from).toBe('2026-09-12T00:00:00.000Z')
  expect(firstChart.to).toBe('2026-09-12T01:00:00.000Z')
  send(0, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T00:59:00Z', 'raw', null, 120)])
  await first
  // When：轮询式增量刷新（coverage 已覆盖 [00:00, 00:59]）
  const second = session.load(v2query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  const delta = (queries[1] as { charts: { from: string; to: string; mode: string }[] }).charts[0]
  // Then：from 晚于窗口起点（真增量，非整窗重取），且回查跨度（raw=60s）被包含
  expect(delta.mode).toBe('raw')
  expect(delta.from).toBe('2026-09-12T00:59:00.000Z')
  expect(delta.to).toBe('2026-09-12T01:00:00.000Z')
  expect(Date.parse(delta.from)).toBeGreaterThan(Date.parse(firstChart.from))
  expect(Date.parse(delta.from)).toBeLessThanOrEqual(Date.parse(delta.to) - 60_000)
  send(1, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T01:00:00Z', 'raw', null, 120)])
  await second
  // 覆盖补全后仍包含回查跨度：下一次请求 from 仍是 now − 60s，而非整窗
  const third = session.load(v2query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  const requery = (queries[2] as { charts: { from: string; to: string }[] }).charts[0]
  expect(requery.from).toBe('2026-09-12T00:59:00.000Z')
  expect(requery.to).toBe('2026-09-12T01:00:00.000Z')
  send(2, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T01:00:00Z', 'raw', null, 120)])
  await third
})

it('raw representation ignores the bucket width echoed in done.resolution', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  // 真实后端在 done.resolution 回显请求桶宽（即使 raw 表示）；raw 无桶轴，
  // 回查跨度必须仍为固定 60s，而不是 2×该宽度。
  const wideQuery = { ...v2query, charts: [{ ...v2query.charts[0], bucket_width_ms: 180000, target_points: 20 }] }
  const first = session.load(wideQuery)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T00:59:00Z', 'raw', 180000, 20)])
  await first
  const second = session.load(wideQuery, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  const delta = (queries[1] as { charts: { from: string; to: string; mode: string }[] }).charts[0]
  expect(delta.mode).toBe('raw')
  // now = 窗口终点 01:00 → raw 回查 60s → from 00:59:00（而非 2×180s 的 00:54:00）
  expect(delta.from).toBe('2026-09-12T00:59:00.000Z')
  send(1, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T01:00:00Z', 'raw', 180000, 20)])
  await second
})

it('failed incremental refresh does not advance coverage, so the same delta is retried', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(v2query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T00:59:00Z', 'raw', null, 120)])
  await first
  const second = session.load(v2query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  expect((queries[1] as { charts: { from: string }[] }).charts[0].from).toBe('2026-09-12T00:59:00.000Z')
  send(1, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), { type: 'error', data: { kind: 'tap_upstream', message: 'upstream failed' } }])
  await second
  expect(values(session)).toEqual([7])
  expect(session.status.value).toContain('Partial data')
  // 覆盖未推进：下一次增量仍从同一 from 重试
  const third = session.load(v2query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  expect((queries[2] as { charts: { from: string }[] }).charts[0].from).toBe('2026-09-12T00:59:00.000Z')
  send(2, [metaV2(), chartSectionMode('cpu', 'job_io', 'fileio', 'raw'), doneResolved('2026-09-12T01:00:00Z', 'raw', null, 120)])
  await third
  expect(values(session)).toEqual([7])
})

it('batches every chart of a tab into one request and routes sections by chart_id', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const multi = {
    ...v2query,
    charts: [
      { ...v2query.charts[0], chart_id: 'cpu', outputs: { job_cpu: 'resources' } as Record<string, string> },
      { ...v2query.charts[0], chart_id: 'net', outputs: { job_net: 'network' } as Record<string, string> },
    ],
  }
  const load = session.load(multi)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  // 首载只发一次 HTTP，且携带该 tab 的全部图描述
  expect(queries[0].charts).toHaveLength(2)
  send(0, [
    metaV2({ representation: 'raw' }),
    chartSection('cpu', 'job_cpu', 'resources'),
    chartSection('net', 'job_net', 'network'),
    doneFrame('2026-09-12T01:00:00Z'),
  ])
  await load
  const cpu = Object.values(session.chartData.job_cpu?.entities ?? {})[0]
  const net = Object.values(session.chartData.job_net?.entities ?? {})[0]
  expect(cpu?.payload.timestamp).toEqual(['2026-09-12T00:10:00.000Z'])
  expect(net?.payload.timestamp).toEqual(['2026-09-12T00:10:00.000Z'])
  expect(session.chartErrors).toEqual({})
})

it('single in flight: a second load aborts exactly one previous request and the aborted generation never commits', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const aborts: number[] = []
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  signals[0].addEventListener('abort', () => aborts.push(1))
  // 被中止世代已 staging 的数据：不得进入 committed
  write(0, metaV1())
  write(0, sectionFrame(['2026-09-12T00:10:00Z'], [8]))
  // When：同一图发起新一轮加载
  const second = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  // Then：恰好 abort 一次
  expect(signals[0].aborted).toBe(true)
  expect(aborts.length).toBe(1)
  send(1, [metaV1(), sectionFrame(['2026-09-12T00:20:00Z'], [9]), doneFrame('2026-09-12T01:00:00Z')])
  await Promise.all([first, second])
  // 被中止世代的 00:10/v8 从未提交，committed 只含新轮数据
  expect(values(session)).toEqual([9])
  expect(session.status.value).toContain('Complete')
  expect(session.loading.value).toBe(false)
})

it('retention: data and coverage outside the retained window are dropped together', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T01:00:00Z')])
  await first
  expect(count(session)).toBe(1)
  // When：窗口收缩到 [00:30, 01:00)（保留窗口 = 显示窗口 ± 60s 回查跨度）。
  // 收缩轮仍会回查尾部 [00:59, 01:00)（回查跨度不因已覆盖而免除），需应答。
  const shrunk = { ...query, start_time: '2026-09-12T00:30:00Z' }
  const shrinkLoad = session.load(shrunk, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  // Then：保留窗口外的数据（00:10）已被淘汰
  expect(count(session)).toBe(0)
  send(1, [metaV1(), doneFrame('2026-09-12T01:00:00Z', true, 0)])
  await shrinkLoad
  // When：窗口扩回 [00:00, 01:00)
  const third = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  // Then：覆盖已随数据一起被淘汰——扩窗后 [00:00, 00:29) 重新成为缺口并发起补查
  send(2, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T01:00:00Z')])
  await third
  expect(count(session)).toBe(1)
  expect(values(session)).toEqual([7])
})

// 语义改写（v2）：整窗手动刷新失败 → 覆盖保持失败前状态；
// 旧断言"queries[2] 无 since"依赖 v1 水位清零语义，v2 下失败轮不清覆盖、
// 成功轮才推进，故断言改为"下一次增量起点仍由成功轮的 covered_until 决定"。
it('invalidates coverage when a full replacement fails', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T00:59:00Z')])
  await first
  // When：手动整窗刷新被截断
  const second = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  send(1, [metaV1(), sectionFrame(['2026-09-12T00:30:00Z'], [9]), doneFrame('2026-09-12T01:00:00Z', false)])
  await second
  // Then：旧数据保留、覆盖未推进
  expect(values(session)).toEqual([7])
  const third = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  expect(queries[2].since).toBe('2026-09-12T00:59:00.000Z')
  send(2, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), doneFrame('2026-09-12T01:00:00Z')])
  await third
  expect(values(session)).toEqual([7, 8])
})

// 语义改写（v2）：增量起点由"缺口 ∪ 60s 回查跨度"决定（raw 回查下限 60s，
// 桶起点对齐），取代 v1 的"最早水位 − 30s"语义。
it('advances only completed server coverage when polling', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T00:59:00Z')])
  await first
  // When：一次被截断的增量轮
  const second = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  expect(queries[1].since).toBe('2026-09-12T00:59:00.000Z')
  send(1, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), doneFrame('2026-09-12T01:00:00Z', false)])
  await second
  // Then：未完成轮不推进覆盖、不提交数据，状态提示部分数据
  expect(values(session)).toEqual([7])
  expect(session.status.value).toContain('Partial data')
  const third = session.load(query, true)
  await vi.waitFor(() => expect(streams).toHaveLength(3))
  expect(queries[2].since).toBe('2026-09-12T00:59:00.000Z')
  send(2, [metaV1(), sectionFrame(['2026-09-12T00:59:30Z'], [8]), doneFrame('2026-09-12T01:00:00Z')])
  await third
  expect(values(session)).toEqual([7, 8])
})

// 语义改写（v2）：首载缺少 done → 缺失终止帧按失败处理：
// 显式错误态（含重试提示）、不显示部分数据；旧"保留部分图"语义仅适用于已有旧图的刷新。
// todo #13 语义：图级请求显式 mode:"raw" 必须在首轮 wire 上生效（raw 开关路径），
// 且 v2 诊断字段（representation/target_points/covered_until/tail_incomplete）可从 metadata 读出。
it('honors an explicit raw chart mode on the wire and captures v2 diagnostics', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const rawQuery = { ...v2query, charts: [{ ...v2query.charts[0], mode: 'raw' as const }] }
  const load = session.load(rawQuery)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  const wire = (queries[0] as { charts: { mode: string; bucket_width_ms?: number }[] }).charts[0]
  // raw 强制生效：wire 上显式 raw（后端 raw 模式忽略随附桶宽）
  expect(wire.mode).toBe('raw')
  send(0, [
    metaV2({ representation: 'raw', bucket_width_ms: null, target_points: 120 }),
    sectionFrame(['2026-09-12T00:10:00Z'], [7]),
    { type: 'done', data: { complete: true, truncated: false, stop_reason: '', returned: 1, covered_until: '2026-09-12T01:00:00Z', resolution: { representation: 'raw', bucket_width_ms: null, target_points: 120 } } },
  ])
  await load
  expect(session.status.value).toContain('Full-resolution')
  const diagnostics = session.metadata.cpu as Record<string, unknown>
  expect(diagnostics.tail_incomplete).toBe(false)
  expect(diagnostics.covered_until).toBe('2026-09-12T01:00:00Z')
  expect((diagnostics.resolution as Record<string, unknown>).target_points).toBe(120)
})

it('first load without done surfaces an error state and displays no partial data', async () => {
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const first = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  write(0, metaV1())
  write(0, sectionFrame(['2026-09-12T00:10:00Z'], [7]))
  streams[0].close()
  await first
  // Then：错误态 + 重试提示 + 零部分数据；失败图暴露面板级错误态（不静默空态）
  expect(Object.keys(session.chartData)).toEqual([])
  expect(count(session)).toBe(0)
  expect(session.errorKind.value).toBe('missing_done')
  expect(session.chartErrors.job_io).toBeTruthy()
  expect(session.status.value).toContain('Retry')
  expect(session.loading.value).toBe(false)
  // When：重试（覆盖为空 → 整窗重查，无 since）
  const second = session.load(query)
  await vi.waitFor(() => expect(streams).toHaveLength(2))
  expect(queries[0]).not.toHaveProperty('since')
  expect(queries[1]).not.toHaveProperty('since')
  send(1, [metaV1(), sectionFrame(['2026-09-12T00:10:00Z'], [7]), doneFrame('2026-09-12T01:00:00Z')])
  await second
  expect(values(session)).toEqual([7])
})


// GPU raw 载荷的时间轴是"本轮请求窗口的 target_points/2 等分网格"；每次增量刷新
// 都会带来一批与已提交轴不重合的时间戳。若原样并集，轴会单调增长（每轮 +target/2），
// 触达 detailMerge 的 10001 点上限后该图永久失败、只能整页刷新恢复。提交轮必须
// 按图表 target_points 收敛时间轴（只保留有观测的点）。
it('raw 密集网格刷新按 target_points 收敛时间轴，不触发 point_budget', async () => {
  const chartId = 'job_gpu:gpu'
  const gpuQuery = {
    jobId: '123', cluster_name: 'test',
    start_time: '2026-09-12T00:00:00Z', end_time: '2026-09-12T00:10:00Z',
    charts: [{ chart_id: chartId, outputs: { job_gpu: 'gpu' }, from: '2026-09-12T00:00:00Z', to: '2026-09-12T00:10:00Z', mode: 'auto' as const, bucket_width_ms: 30000, target_points: 60 }],
  }
  const gpuMeta = (from: string, to: string): Frame => ({ type: 'meta', data: { protocol_version: 2, from, to } })
  const gpuDone = (coveredUntil: string): Frame => ({ type: 'done', data: { complete: true, truncated: false, stop_reason: 'exhausted', returned: 3, covered_until: coveredUntil, resolution: { representation: 'raw', bucket_width_ms: null, target_points: 60 } } })
  const at = (ms: number) => new Date(ms).toISOString()
  /** 一轮 raw 帧：min/max 实体（gauge 包络）+ raw 稀疏树（devices），网格 100 点/5 个观测。 */
  const gpuFrames = (from: number, to: number): Frame[] => {
    const count = 100
    const times = Array.from({ length: count }, (_, index) => at(from + ((to - from) * index) / count))
    const series = (base: number) => times.map((_, index) => (index % 20 === 0 ? base + index : null))
    const frame = (aggregation: string, payload: unknown): Frame => ({
      type: 'section',
      data: {
        chart_id: chartId, output: 'job_gpu', section: 'gpu', mode: 'merge', representation: 'raw',
        entity: { collector: 'gpu', cluster: 'c', host: 'gpu036' }, aggregation, payload,
      },
    })
    return [
      frame('min', { timestamp: times, value: { avg_gpu_util: series(10), avg_sm_util: series(10) } }),
      frame('max', { timestamp: times, value: { avg_gpu_util: series(12), avg_sm_util: series(12) } }),
      frame('raw', {
        timestamp: times,
        summary: { timestamp: times, gpu_count: 2 },
        devices: { GPU0: { timestamp: times, gpu_name: 'H100', gpu_util: series(90) } },
      }),
    ]
  }
  const session = scope.run(() => useDetailStream())
  if (!session) throw new Error('scope stopped')
  const start = Date.parse(gpuQuery.start_time)
  let end = Date.parse(gpuQuery.end_time)
  const first = session.load(gpuQuery)
  await vi.waitFor(() => expect(streams).toHaveLength(1))
  send(0, [gpuMeta(at(start), at(end)), ...gpuFrames(start, end), gpuDone(at(end))])
  await first
  const axisOf = (): { axis: string[]; entities: number } => {
    const entities = Object.values(session.chartData.job_gpu?.entities ?? {})
    return { axis: entities[0]?.payload.timestamp ?? [], entities: entities.length }
  }
  expect(axisOf().entities).toBe(3)
  for (let round = 1; round <= 20; round++) {
    end += 10_000
    const load = session.load({ ...gpuQuery, end_time: at(end), charts: [{ ...gpuQuery.charts[0], to: at(end) }] }, true)
    await vi.waitFor(() => expect(streams).toHaveLength(round + 1))
    const chart = (queries[round] as { charts: { from: string; to: string }[] }).charts[0]
    send(round, [gpuMeta(at(start), at(end)), ...gpuFrames(Date.parse(chart.from), Date.parse(chart.to)), gpuDone(at(end))])
    await load
    const { axis } = axisOf()
    // 提交后的轴必须落在图表预算内（修复前每轮并进 100 个空桶网格点，会持续增长）
    expect(axis.length).toBeLessThanOrEqual(60)
    const payloads = Object.values(session.chartData.job_gpu?.entities ?? {}).map(entry => entry.payload)
    for (const payload of payloads) expect(payload.timestamp).toEqual(axis)
    const bands = (payloads[0]?.value as Record<string, unknown> | undefined)?.avg_gpu_util as (number | null)[] | undefined
    expect(bands?.some(entry => entry !== null)).toBe(true)
  }
  expect(axisOf().axis.length).toBeGreaterThan(5)
  expect(session.status.value).toContain('Complete')
  expect(session.status.value).not.toContain('Too many points')
  expect(session.chartErrors.job_gpu).toBeUndefined()
})
