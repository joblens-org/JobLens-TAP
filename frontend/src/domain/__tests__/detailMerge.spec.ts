import { expect, it } from 'vitest'
import { mergeDetailPayload } from '../detailMerge'

it('keeps newer metadata and explicit nulls when descending patches arrive', () => {
  // Given
  const recent = { timestamp: ['2026-09-12T00:00:02Z'], value: { read_iops: [null], fileMeta: { '/a': { size: 200, fs_type: 'new' } } } }
  const older = { timestamp: ['2026-09-12T00:00:01Z'], value: { read_iops: [5], fileMeta: { '/a': { size: 100, fs_type: 'old' } } } }
  // When
  const result = mergeDetailPayload(recent, older, { start: 0, end: Infinity })
  // Then
  expect(result).toMatchObject({ value: { read_iops: [5, null], fileMeta: { '/a': { size: 200, fs_type: 'new' } } } })
})

it('aligns sparse nested entities when descending duplicate patches arrive', () => {
  // Given
  const old = { timestamp: ['2026-09-12T00:00:02Z'], value: { read_iops: [7], fileIO: { '/a': { '12': { timestamp: ['2026-09-12T00:00:02Z'], rchar: [20] } } } }, devices: { GPU0: { gpu_util: [30] } } }
  const incoming = { timestamp: ['2026-09-12T00:00:01Z', '2026-09-12T00:00:02Z'], value: { read_iops: [null, 9], fileIO: { '/b': { '13': { timestamp: ['2026-09-12T00:00:01Z'], rchar: [10] } } } }, devices: { GPU1: { gpu_util: [1, 2] } } }
  // When
  const result = mergeDetailPayload(old, incoming, { start: 0, end: Infinity })
  // Then
  expect(result).toMatchObject({ timestamp: incoming.timestamp.map(t => new Date(t).toISOString()), value: { read_iops: [null, 9], fileIO: { '/a': { '12': { rchar: [20] } }, '/b': { '13': { rchar: [10] } } } }, devices: { GPU0: { gpu_util: [null, 30] }, GPU1: { gpu_util: [1, 2] } } })
})
it('prunes an empty batch while retaining one histogram predecessor', () => {
  // Given
  const payload = { timestamp: ['2026-09-12T00:00:01Z', '2026-09-12T00:00:02Z', '2026-09-12T00:00:03Z'], value: { read_hist: [[2], [4], [8]] } }
  // When
  const result = mergeDetailPayload(payload, { timestamp: [] }, { start: Date.parse('2026-09-12T00:00:03Z'), end: Infinity })
  // Then
  expect(result).toMatchObject({ timestamp: payload.timestamp.slice(1).map(t => new Date(t).toISOString()), value: { read_hist: [[4], [8]] } })
})
