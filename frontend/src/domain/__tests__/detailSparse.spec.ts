import { expect, it } from 'vitest'
import { isJsonObject, mergeDetailPayload } from '../detailMerge'
import { mergeInWorker } from '../detailWorker'
import type { JsonObject, SectionPatch } from '../detailStream'

const t = (n: number) => new Date(1800000000000 + n * 1000).toISOString()
const window = { start: 0, end: Infinity }
const patch = (payload: JsonObject & { timestamp: string[] }): SectionPatch => ({
  output: 'job_io', section: 'io', mode: 'merge', statistics_only: false,
  aggregation: 'raw', entity: { collector: 'io', cluster: 'c', host: 'h' }, payload,
})

it('shares untouched independent axes when a sibling arrives', () => {
  // 给定：已经标准化的独立 PID。
  const before = mergeDetailPayload({}, { timestamp: [t(1)], processes: { a: { timestamp: [t(1)], cpu: [1] } } }, window)
  // 当：另一个 PID 更新根轴。
  const after = mergeDetailPayload(before, { timestamp: [t(2)], processes: { b: { timestamp: [t(2)], cpu: [2] } } }, window)
  // 则：未修改的 PID 不克隆。
  if (!isJsonObject(before.processes) || !isJsonObject(after.processes)) throw new Error('fixture')
  expect(after.processes.a).toBe(before.processes.a)
})

it('prunes untouched independent axes when the window changes', () => {
  // 给定
  const before = mergeDetailPayload({}, { timestamp: [t(1)], processes: { a: { timestamp: [t(1), t(2), t(3)], cpu: [1, 2, 3] } } }, window)
  // 当
  const after = mergeDetailPayload(before, { timestamp: [] }, { start: Date.parse(t(3)), end: Infinity })
  // 则
  expect(after.processes).toEqual({ a: { timestamp: [t(2), t(3)], cpu: [2, 3] } })
})

it('unions paths and lets explicit null overwrite arrays and objects', () => {
  // 给定
  const before = { timestamp: [t(1)], paths: ['/a'], value: [1], metadata: { size: 1 } }
  // 当
  const after = mergeDetailPayload(before, { timestamp: [t(2)], paths: ['/b', '/a'], value: null, metadata: null }, window)
  // 则
  expect(after).toMatchObject({ paths: ['/a', '/b'], value: null, metadata: null })
})

it('retains split same-axis fields and sparse PID axes in the actual driver', async () => {
  // 给定：每个 PID 拆为两个同轴字段。
  const patches = Array.from({ length: 10000 }, (_, i) => patch({ timestamp: [t(i % 4)], processes: { [i]: { timestamp: [t(i % 4)], cpu: [i] } } }))
  patches.push(patch({ timestamp: [t(0)], processes: { 0: { timestamp: [t(0)], rss: [9] } } }))
  // 当
  const result = await mergeInWorker({ prior: {}, patches, window }, new AbortController().signal)
  // 则
  const payload = Object.values(result.job_io.entities)[0]?.payload
  expect(payload?.processes).toMatchObject({ 0: { timestamp: [t(0)], cpu: [0], rss: [9] }, 9999: { timestamp: [t(3)], cpu: [9999] } })
  expect(isJsonObject(payload?.processes) && Object.keys(payload.processes).length).toBe(10000)
}, 15000)

it('enforces the retained byte budget across outputs on the local path', async () => {
  // 给定：各输出单独未超限，总量超限。
  const large = patch({ timestamp: [], metadata: '中'.repeat(9 * 1024 * 1024) })
  // 当 / 则
  await expect(mergeInWorker({ prior: {}, patches: [large, { ...large, output: 'job_cpu' }], window }, new AbortController().signal)).rejects.toMatchObject({ kind: 'cache_budget' })
})

it('counts actual nested array cells rather than merge calls', async () => {
  // 给定
  const large = patch({ timestamp: [t(1)], histogram: [Array(2000001).fill(0)] })
  // 当 / 则
  await expect(mergeInWorker({ prior: {}, patches: [large], window }, new AbortController().signal)).rejects.toMatchObject({ kind: 'state_budget' })
})

it('rejects an already aborted local merge', async () => {
  // 给定
  const controller = new AbortController()
  controller.abort(new Error('cancelled'))
  // 当 / 则
  await expect(mergeInWorker({ prior: {}, patches: [], window }, controller.signal)).rejects.toBe(controller.signal.reason)
})

it('yields to cancellation during a large local batch without mutating prior state', async () => {
  // 给定
  const controller = new AbortController()
  const patches = Array.from({ length: 10000 }, (_, i) => patch({ timestamp: [t(1)], processes: { [i]: { timestamp: [t(1)], cpu: [i] } } }))
  const timer = setTimeout(() => controller.abort(new Error('cancelled')), 0)
  // 当 / 则
  try { await expect(mergeInWorker({ prior: {}, patches, window }, controller.signal)).rejects.toMatchObject({ message: 'cancelled' }) }
  finally { clearTimeout(timer) }
})

it('prunes retained outputs even when the local batch is empty', async () => {
  // 给定
  const prior = await mergeInWorker({ prior: {}, patches: [patch({ timestamp: [t(1), t(2), t(3)], value: [1, 2, 3] })], window }, new AbortController().signal)
  // 当
  const result = await mergeInWorker({ prior, patches: [], window: { start: Date.parse(t(3)), end: Infinity } }, new AbortController().signal)
  // 则
  expect(Object.values(result.job_io.entities)[0]?.payload).toEqual({ timestamp: [t(2), t(3)], value: [2, 3] })
})

it('normalizes equivalent timestamps and retains missing shared-axis fields', () => {
  // 给定
  const before = { timestamp: ['2026-09-12T00:00:01Z'], value: { cpu: [1], rss: [2] } }
  // 当
  const result = mergeDetailPayload(before, { timestamp: ['2026-09-12T08:00:01+08:00', '2026-09-12T00:00:02Z'], value: { cpu: [null, 3] } }, window)
  // 则
  expect(result).toEqual({ timestamp: ['2026-09-12T00:00:01.000Z', '2026-09-12T00:00:02.000Z'], value: { cpu: [null, 3], rss: [2, null] } })
})

it('rejects more than 10001 retained points on an independent axis', () => {
  // 给定
  const payload = { timestamp: [], processes: { a: { timestamp: Array.from({ length: 10002 }, (_, i) => t(i)), cpu: [] } } }
  // 当 / 则
  expect(() => mergeDetailPayload({}, payload, window)).toThrowError(expect.objectContaining({ kind: 'point_budget' }))
})
