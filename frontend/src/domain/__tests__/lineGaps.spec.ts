import { expect, it } from 'vitest'
import { alignedTimeAxis } from '../alignedTimeAxis'

const start = Date.parse('2026-09-14T10:00:00Z')

it.each([
  { name: '正常空桶与零值', times: [0, 10, 20, 30, 40], values: [0, null, 2, null, 3], expected: [[0, 0], [20, 2], [40, 3]] },
  { name: '长缺口及两侧正常间隔', times: [0, 10, 20, 30, 40, 50, 150, 160, 170], values: [1, null, 2, null, 3, null, 4, null, 5], expected: [[0, 1], [20, 2], [40, 3], [50, null], [150, 4], [170, 5]] },
  { name: '首尾缺失不外推', times: [0, 10, 20, 30, 40, 50, 60], values: [null, 1, null, 2, null, 3, null], expected: [[0, null], [10, 1], [30, 2], [50, 3], [60, null]] },
  { name: '两点证据不足', times: [0, 10, 20], values: [1, null, 2], expected: [[0, 1], [10, null], [20, 2]] },
  { name: '没有空槽的长缺口', times: [0, 20, 40, 160], values: [1, 2, 3, 4], expected: [[0, 1], [20, 2], [40, 3], [100, null], [160, 4]] },
  { name: '采样抖动', times: [0, 10, 19, 30, 41], values: [1, null, 2, null, 3], expected: [[0, 1], [19, 2], [41, 3]] },
])('$name', ({ times, values, expected }) => {
  const result = alignedTimeAxis({
    xAxis: { type: 'category', data: times.map(t => new Date(start + t * 1000).toISOString()) },
    series: [{ type: 'line', data: values }],
  }, [start, start + 180000])
  expect(result.series).toMatchObject([{ connectNulls: false, data: expected.map(([t, value]) => [start + Number(t) * 1000, value]) }])
})
