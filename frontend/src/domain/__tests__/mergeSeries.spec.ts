import { describe, it, expect } from 'vitest'
import { mergeTimestampsSeries, hasPreservedPayload } from '@/domain/mergeSeries'

describe('hasPreservedPayload', () => {
  it('false for empty array', () => {
    expect(hasPreservedPayload([])).toBe(false)
  })
  it('true for non-empty array', () => {
    expect(hasPreservedPayload([1])).toBe(true)
  })
  it('true for non-empty object', () => {
    expect(hasPreservedPayload({ a: 1 })).toBe(true)
  })
  it('false for empty object', () => {
    expect(hasPreservedPayload({})).toBe(false)
  })
  it('false for null', () => {
    expect(hasPreservedPayload(null)).toBe(false)
  })
})

describe('mergeTimestampsSeries', () => {
  it('returns incoming when existing empty', () => {
    const incoming = { timestamp: ['2026-05-03 09:00:00'], value: [1] }
    const out = mergeTimestampsSeries(undefined, incoming, null, null)
    expect(out).toEqual(incoming)
  })

  it('merges flat value series by timestamp', () => {
    const existing = { timestamp: ['2026-05-03 09:00:00'], value: [1] }
    const incoming = { timestamp: ['2026-05-03 09:01:00'], value: [2] }
    const out = mergeTimestampsSeries(existing, incoming, null, null)
    expect(out.timestamp).toEqual(['2026-05-03 09:00:00', '2026-05-03 09:01:00'])
    expect(out.value).toEqual([1, 2])
  })

  it('incoming overrides existing at same timestamp', () => {
    const existing = { timestamp: ['2026-05-03 09:00:00'], value: [1] }
    const incoming = { timestamp: ['2026-05-03 09:00:00'], value: [9] }
    const out = mergeTimestampsSeries(existing, incoming, null, null)
    expect(out.timestamp).toEqual(['2026-05-03 09:00:00'])
    expect(out.value).toEqual([9])
  })

  it('filters by time window', () => {
    const existing = { timestamp: ['2026-05-03 09:00:00'], value: [1] }
    const incoming = { timestamp: ['2026-05-03 10:00:00'], value: [2] }
    const out = mergeTimestampsSeries(existing, incoming, '2026-05-03 09:30:00', null)
    expect(out.timestamp).toEqual(['2026-05-03 10:00:00'])
    expect(out.value).toEqual([2])
  })
})
