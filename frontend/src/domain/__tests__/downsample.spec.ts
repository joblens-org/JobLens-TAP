import { describe, it, expect } from 'vitest'
import { lttb, downsampleSeries } from '@/domain/downsample'

describe('lttb', () => {
  it('returns original when under threshold', () => {
    const pts: [number, number][] = [[0, 0], [1, 1], [2, 2]]
    expect(lttb(pts, 5)).toEqual(pts)
  })

  it('downsamples to target size preserving endpoints', () => {
    const pts: [number, number][] = Array.from({ length: 100 }, (_, i) => [i, Math.sin(i)])
    const out = lttb(pts, 10)
    expect(out.length).toBe(10)
    expect(out[0]).toEqual(pts[0])
    expect(out[out.length - 1]).toEqual(pts[pts.length - 1])
  })

  it('threshold < 3 returns original', () => {
    const pts: [number, number][] = Array.from({ length: 10 }, (_, i) => [i, i])
    expect(lttb(pts, 2)).toEqual(pts)
  })
})

describe('downsampleSeries', () => {
  it('keeps series under threshold unchanged', () => {
    const series = { timestamp: ['t0', 't1'], value: [1, 2] }
    expect(downsampleSeries(series, 100)).toEqual(series)
  })

  it('downsamples timestamp+value arrays together', () => {
    const n = 5000
    const series = {
      timestamp: Array.from({ length: n }, (_, i) => `t${i}`),
      value: Array.from({ length: n }, (_, i) => i),
    }
    const out = downsampleSeries(series, 2000)
    expect(out.value.length).toBeLessThanOrEqual(2000)
    expect(out.timestamp.length).toBe(out.value.length)
  })
})
