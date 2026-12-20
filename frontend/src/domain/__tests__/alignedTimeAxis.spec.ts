import { expect, it } from 'vitest'
import { alignedTimeAxis, isTimeWindowPatchable } from '../alignedTimeAxis'
import { alignedHeatmap } from '../alignedHeatmap'

const start = Date.parse('2026-09-14T10:00:00Z')
const end = start + 3600000

it('不同采样范围的折线统一到所选边界，不丢失缺口', () => {
  for (const offset of [10000, 60000]) {
    const result = alignedTimeAxis({
      xAxis: { type: 'category', data: [new Date(start + offset).toISOString(), new Date(end - offset).toISOString()] },
      yAxis: { type: 'value', min: 2, max: 10 },
      series: [{ type: 'line', data: [5, null] }],
    }, [start, end])
    expect(result.xAxis).toMatchObject({ type: 'time', min: start, max: end })
    expect(result.yAxis).toMatchObject({ min: 2, max: 10 })
    expect(result.series).toMatchObject([{ data: [[start + offset, 5], [end - offset, null]] }])
  }
})

it('热力图保持计数维度与时间桶坐标', () => {
  const result = alignedTimeAxis({
    xAxis: { type: 'category', data: [new Date(start).toISOString(), new Date(end - 1000).toISOString()] },
    yAxis: { type: 'category', data: ['slow', 'fast'] },
    visualMap: { min: 0, max: 7 },
    series: [{ type: 'heatmap', data: [[0, 1, 7, start, end - 1000]] }],
  }, [start, end])
  expect(result.xAxis).toMatchObject({ type: 'time', min: start, max: end })
  expect(result.visualMap).toMatchObject({ dimension: 2 })
  expect(result.series).toMatchObject([{ type: 'custom', data: [[start, 1, 7, end - 1000, 0]] }])
})

it('空折线也保留所选时间范围', () => {
  expect(alignedTimeAxis({ xAxis: { type: 'category', data: [] }, series: [{ type: 'line', data: [] }] }, [start, end]).xAxis)
    .toMatchObject({ type: 'time', min: start, max: end })
})

it('热力图保留不等间隔周期以及恰好结束于选择器上界的周期', () => {
  const result = alignedHeatmap({ type: 'heatmap', data: [
    [0, 1, 3, start - 1000, start + 10000],
    [1, 1, 5, start + 10000, end],
  ] }, [start + 10000, end], [start, end])
  expect(result.data).toEqual([
    [start - 1000, 1, 3, start + 10000, 0],
    [start + 10000, 1, 5, end, 1],
  ])
})

it('单点热力图不推算未来时间区间', () => {
  expect(alignedHeatmap({ type: 'heatmap', data: [[0, 1, 2]] }, [start], [start, end]).data)
    .toEqual([[start, 1, 2, start, 0]])
})

it('时间窗补丁仅对无 custom series 的 time 轴开放', () => {
  const line = alignedTimeAxis({
    xAxis: { type: 'category', data: [new Date(start).toISOString(), new Date(end).toISOString()] },
    series: [{ type: 'line', data: [1, 2] }],
  }, [start, end])
  expect(isTimeWindowPatchable(line)).toBe(true)

  const heatmap = alignedTimeAxis({
    xAxis: { type: 'category', data: [new Date(start).toISOString()] },
    series: [{ type: 'heatmap', data: [[0, 1, 2]] }],
  }, [start, end])
  expect(isTimeWindowPatchable(heatmap)).toBe(false)

  expect(isTimeWindowPatchable({ xAxis: { type: 'value' }, series: [{ type: 'line', data: [] }] })).toBe(false)
  expect(isTimeWindowPatchable({ xAxis: { type: 'time', min: start, max: end }, series: [{ type: 'line', data: [] }] })).toBe(true)
})
