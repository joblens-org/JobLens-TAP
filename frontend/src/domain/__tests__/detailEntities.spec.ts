import { expect, it } from 'vitest'
import { applyEntityPatch, emptyOutput, pointBudget } from '../detailEntities'
import { modeBadgeText } from '../representation'
import type { SectionPatch } from '../detailStream'

const timestamp = '2026-09-12T00:00:00Z'
const window = { start: Date.parse(timestamp) + 500, end: Date.parse(timestamp) + 60000 }
function patch(host: string, aggregation: 'min' | 'max' | 'raw', value: number): SectionPatch {
  return { output: 'job_cpu', section: 'resources', mode: 'merge', entity: { collector: 'cpumem', cluster: 'c:g', host }, aggregation, statistics_only: false, payload: { timestamp: [timestamp], value: [value] } }
}
it('isolates same-time hosts and extrema when frames arrive', () => {
  // Given
  let output = emptyOutput()
  // When
  for (const frame of [patch('a', 'min', 2), patch('a', 'max', 8), patch('b', 'min', 20), patch('b', 'max', 80)]) output = applyEntityPatch(output, frame, window)
  // Then
  expect(Object.values(output.entities).map(entity => entity.payload.value)).toEqual([[2], [8], [20], [80]])
  expect(Object.values(output.entities).every(entity => entity.payload.timestamp.length === 1)).toBe(true)
})
it('preserves curves when a scoped statistics-only frame arrives', () => {
  // Given
  const existing = applyEntityPatch(emptyOutput(), patch('a', 'max', 8), window)
  // When
  const output = applyEntityPatch(existing, { ...patch('', 'raw', 0), statistics_only: true, payload: { timestamp: [], value: [], stats: { global_max: 80, global_avg: 25 }, stats_scope: 'all_hosts', snapshot_atomic: false } }, window)
  // Then
  expect(output.entities).toBe(existing.entities)
  expect(Object.values(output.statistics)[0]).toMatchObject({ stats: { global_max: 80 }, stats_scope: 'all_hosts' })
  expect(Object.keys(output.entities)).toHaveLength(1)
})
it('reads representation from the section frame top level so the mode badge matches the wire', () => {
  // 后端 section header 顶层发 representation/bucket_width_ms（无内嵌 resolution）：
  // EntityPanel 把 entity.resolution 投影为载荷顶层字段，徽标读取的即该字段。
  const bucketed = applyEntityPatch(emptyOutput(), { ...patch('a', 'raw', 5), representation: 'bucket', bucket_width_ms: 30000 }, window)
  const bucketEntity = Object.values(bucketed.entities)[0]
  expect(bucketEntity.resolution).toMatchObject({ representation: 'bucket', bucket_width_ms: 30000 })
  expect(modeBadgeText(bucketEntity.resolution)).toBe('BUCKET(30s)')

  const raw = applyEntityPatch(emptyOutput(), { ...patch('a', 'raw', 5), representation: 'raw' }, window)
  const rawEntity = Object.values(raw.entities)[0]
  expect(rawEntity.resolution).toMatchObject({ representation: 'raw' })
  expect(modeBadgeText(rawEntity.resolution)).toBe('RAW')
})
it('uses clamped actual panel width when budgeting points', () => {
  // Given / When / Then
  expect([1, 320, 1100, 20000].map(pointBudget)).toEqual([2, 320, 1100, 10000])
})
it('replaces only one entity boundary across batches and preserves distinct tags', () => {
  let output = emptyOutput()
  for (const frame of [patch('a', 'min', 2), patch('a', 'max', 8), patch('b', 'min', 20)]) output = applyEntityPatch(output, frame, window)
  output = applyEntityPatch(output, { ...patch('a', 'min', 29), entity: { collector: 'cpumem', cluster: 'c:other', host: 'a' } }, window)
  output = applyEntityPatch(output, { ...patch('a', 'min', 0), mode: 'replace', payload: { timestamp: ['2026-09-12T00:00:01Z'], value: [0] } }, window)
  expect(Object.values(output.entities).map(item => [item.entity.cluster, item.entity.host, item.aggregation, item.payload.value])).toEqual([
    ['c:g', 'a', 'min', [0]], ['c:g', 'a', 'max', [8]], ['c:g', 'b', 'min', [20]], ['c:other', 'a', 'min', [29]],
  ])
  expect(Object.values(output.entities)[0].payload.timestamp).toEqual(['2026-09-12T00:00:01.000Z'])
})
