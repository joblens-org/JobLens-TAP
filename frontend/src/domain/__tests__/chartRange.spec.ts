import { describe, expect, it } from 'vitest'
import { adaptiveChartRange } from '../chartRange'

describe('时序图坐标轴自适应', () => {
  it('裁去首尾空桶，但保留零值和内部缺口', () => {
    const option = { xAxis: { type: 'category' as const, data: ['a', 'b', 'c', 'd', 'e'] }, yAxis: { type: 'value' as const, min: 0 }, series: [{ type: 'line' as const, data: [null, 0, null, 10, null] }] }
    const result = adaptiveChartRange(option)
    expect(result.xAxis).toMatchObject({ min: 1, max: 3 })
    expect(result.yAxis).toMatchObject({ min: 0, max: 11 })
    expect(result.series).toEqual(option.series)
    expect(option.xAxis).not.toHaveProperty('min')
  })

  it.each([
    { values: [100, 100], min: 0, max: 110 },
    { values: [0, 0], min: 0, max: 1 },
    { values: [-10, -5], min: -10.5, max: -4.5 },
    { values: [98, 102], min: 0, max: 102.4 },
  ])('为常量、零值和负数提供非退化范围 $values', ({ values, min, max }) => {
    const result = adaptiveChartRange({ xAxis: { type: 'category', data: ['a', 'b'] }, yAxis: { type: 'value' }, series: [{ type: 'line', data: values }] })
    expect(result.yAxis).toMatchObject({ min, max })
  })

  it('合并多系列范围，忽略非有限值，并在更新后重新计算', () => {
    const base = { xAxis: { type: 'category' as const, data: ['a', 'b', 'c'] }, yAxis: { type: 'value' as const } }
    const first = adaptiveChartRange({ ...base, series: [{ type: 'line', data: [null, 5, null] }] })
    expect(first.xAxis).toMatchObject({ min: 1, max: 1, boundaryGap: true })
    const next = adaptiveChartRange({ ...base, series: [{ type: 'line', data: [NaN, 5, Infinity] }, { type: 'line', data: [2, null, 8] }] })
    expect(next.xAxis).toMatchObject({ min: 0, max: 2 })
    expect(next.yAxis).toMatchObject({ min: 0, max: 8.6 })
  })

  it('空数据恢复完整分类范围和默认数值范围', () => {
    const result = adaptiveChartRange({ xAxis: { type: 'category', data: ['a', 'b'] }, yAxis: { type: 'value' }, series: [{ type: 'line', data: [null, null] }] })
    expect(result.xAxis).toMatchObject({ min: 0, max: 1 })
    expect(result.yAxis).toMatchObject({ min: 0, max: 1 })
  })
})
