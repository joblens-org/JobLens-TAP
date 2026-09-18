import { expect, it } from 'vitest'
import { mergeInWorker } from '../detailWorker'
import type { DetailOutput } from '../detailEntities'
import type { JsonObject, SectionPatch } from '../detailStream'

const time = (epoch: number) => new Date(epoch * 1000).toISOString()
const window = { start: 0, end: Infinity }
async function batch(prior: Record<string, DetailOutput>, payload: JsonObject, start = 0) {
  const patch: SectionPatch = {
    output: 'job_io', section: 'io', mode: 'merge', aggregation: 'raw', statistics_only: false,
    entity: { collector: 'io', cluster: 'c', host: 'h' }, payload: { timestamp: [], ...payload },
  }
  return mergeInWorker({ prior, patches: [patch], window: { ...window, start } }, new AbortController().signal)
}
function payload(state: Record<string, DetailOutput>) {
  return Object.values(state.job_io?.entities ?? {})[0]?.payload
}

it.each([false, true])('preserves each scalar epoch across three driver batches (root=%s)', async root => {
  // 给定：两个字段分别在 100 与 300 更新。
  const wrap = (value: JsonObject) => root ? value : { metadata: value }
  const first = await batch({}, wrap({ timestamp: [time(100)], size: 100 }))
  const second = await batch(first, wrap({ timestamp: [time(300)], mount_point: '/data' }))
  // 当：250 更新较旧的 size，不应被另一个字段的 300 拒绝。
  const third = await batch(second, wrap({ timestamp: [time(250)], size: 250 }))
  // 则
  expect(payload(third)).toMatchObject(wrap({ size: 250, mount_point: '/data' }))
})

it.each([50, 250, 350])('preserves scalar versions through window pruning for epoch %s', async epoch => {
  // 给定
  const first = await batch({}, { metadata: { timestamp: [time(100)], size: 100 } })
  const second = await batch(first, { metadata: { timestamp: [time(300)], mount_point: '/data' } })
  const pruned = await mergeInWorker({ prior: second, patches: [], window: { start: 300000, end: Infinity } }, new AbortController().signal)
  // 当
  const result = await batch(pruned, { metadata: { timestamp: [time(epoch)], size: epoch } }, 300000)
  // 则
  expect(payload(result)).toMatchObject({ metadata: { size: epoch < 100 ? 100 : epoch, mount_point: '/data' } })
})

it('retains the newer version when a scalar value is unchanged', async () => {
  // 给定
  const first = await batch({}, { timestamp: [time(100)], size: 1 })
  const second = await batch(first, { timestamp: [time(300)], mount_point: '/data' })
  const refreshed = await batch(second, { timestamp: [time(250)], size: 1 })
  // 当
  const result = await batch(refreshed, { timestamp: [time(200)], size: 2 })
  // 则：旧快照也不能被缓存版本更新污染。
  expect(payload(result)?.size).toBe(1)
  const fork = await batch(second, { timestamp: [time(200)], size: 2 })
  expect(payload(fork)?.size).toBe(2)
})

it('versions explicit scalar null independently from sibling metadata', async () => {
  // 给定
  const first = await batch({}, { metadata: { timestamp: [time(100)], size: 100 } })
  const second = await batch(first, { metadata: { timestamp: [time(300)], mount_point: '/data' } })
  // 当
  const result = await batch(second, { metadata: { timestamp: [time(250)], size: null } })
  // 则
  expect(payload(result)).toMatchObject({ metadata: { size: null, mount_point: '/data' } })
})

it.each([200, 400])('compares null object replacement against the object own epoch %s', async epoch => {
  // 给定
  const first = await batch({}, { timestamp: [time(100)], metadata: { timestamp: [time(300)], size: 300 } })
  // 当
  const result = await batch(first, { timestamp: [time(epoch)], metadata: null })
  // 则
  expect(payload(result)?.metadata).toEqual(epoch < 300 ? { timestamp: [time(300)], size: 300 } : null)
})

it('does not resurrect metadata from before its null replacement', async () => {
  // 给定
  const first = await batch({}, { timestamp: [time(100)], metadata: { size: 100 } })
  const second = await batch(first, { timestamp: [time(300)], metadata: null })
  // 当
  const result = await batch(second, { timestamp: [time(250)], metadata: { size: 250 } })
  // 则
  expect(payload(result)?.metadata).toBeNull()
})
