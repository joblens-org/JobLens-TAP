import { describe, expect, it } from 'vitest'

import type { EChartsOption } from 'echarts'

import { buildDistributionOption } from '../distributionOption'

/** 输入为后端契约形态：count 降序、同数 name 升序（top20） */
const DESC_DATA = [
  { name: 'node01', count: 12 },
  { name: 'node02', count: 3 },
  { name: 'node03', count: 7 },
]

function singleOption(option: EChartsOption) {
  const series = option.series as Array<Record<string, unknown>>
  return { series: series[0], yAxis: option.yAxis as Record<string, unknown>, xAxis: option.xAxis as Record<string, unknown> }
}

describe('buildDistributionOption - 总览分布水平条形', () => {
  it('yAxis category 为 name 倒序（category 索引 0 在最下方 → 最大计数置顶）', () => {
    const { yAxis } = singleOption(buildDistributionOption(DESC_DATA))
    expect(yAxis.type).toBe('category')
    expect(yAxis.data).toEqual(['node03', 'node02', 'node01'])
  })

  it('series 条形数据与倒序 name 对齐（count 跟随 name 同步倒序）', () => {
    const { series } = singleOption(buildDistributionOption(DESC_DATA))
    expect(series.type).toBe('bar')
    expect(series.data).toEqual([7, 3, 12])
  })

  it('label 显示数值（show + 右侧位置）', () => {
    const { series } = singleOption(buildDistributionOption(DESC_DATA))
    const label = series.label as Record<string, unknown>
    expect(label.show).toBe(true)
    expect(label.position).toBe('right')
  })

  it('xAxis 为 value 轴且从 0 起（计数语义不允许负值与截断轴）', () => {
    const { xAxis } = singleOption(buildDistributionOption(DESC_DATA))
    expect(xAxis.type).toBe('value')
    expect(xAxis.min).toBe(0)
  })

  it('空数据返回合法空 option（组件侧此时渲染骨架，不渲染图）', () => {
    const { yAxis, series } = singleOption(buildDistributionOption([]))
    expect(yAxis.data).toEqual([])
    expect(series.data).toEqual([])
  })
})
