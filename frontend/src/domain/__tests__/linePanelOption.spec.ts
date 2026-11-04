import { expect, it } from 'vitest'
import type { EChartsOption } from 'echarts'
import { alignedTimeAxis } from '../alignedTimeAxis'
import { buildPanelLineSeries, splitPairedBand, type PanelSeriesLeaf } from '../representation'

const start = Date.parse('2026-09-17T10:00:00Z')
const times = [0, 30, 60, 90].map(seconds => new Date(start + seconds * 1000).toISOString())

it('raw 响应的相同 min/max 合为采样折线，稀疏空槽经时间轴对齐后可以连线', () => {
  const leaf = bandLeaf('CPU', 'cpu', [{ min: 0, max: 0 }, null, { min: 98, max: 98 }, null])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'job_cpu', representation: 'raw' })
  expect(series).toHaveLength(1)
  expect(series[0].data).toEqual([0, null, 98, null])
  expect(series[0].stack).toBeUndefined()
  expect(series[0].areaStyle).toBeUndefined()
  const aligned = alignedTimeAxis({ xAxis: { type: 'category', data: times }, series }, [start, start + 90000])
  expect(Array.isArray(aligned.series) && aligned.series[0].data).toEqual([[start, 0], [start + 60000, 98]])
})

it('raw 响应仍含不同极值时保留两条折线，不伪造单一原始值', () => {
  const leaf = bandLeaf('CPU', 'cpu', [{ min: 95, max: 99 }, null, { min: 96, max: 98 }, null])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'job_cpu', representation: 'raw' })
  expect(series).toHaveLength(2)
  expect(series.map(item => item.data)).toEqual([[95, null, 96, null], [99, null, 98, null]])
  expect(series.every(item => item.stack === undefined && item.areaStyle === undefined)).toBe(true)
})

/** 与 LinePanel.collectLeaves 对 band 叶子的处理一致：splitPairedBand 解包后按叶子缩放传入。 */
function bandLeaf(name: string, key: string, paired: readonly unknown[], negative = false): PanelSeriesLeaf {
  const { min, max } = splitPairedBand(paired)
  return { name, key, values: max, band: min, negative }
}

it('band：生成同 stack 双边界序列，上边界带 areaStyle，下边界为填充基线（min）', () => {
  const leaf = bandLeaf('Read', 'read_speed', [{ min: 1, max: 2 }, { min: 3, max: 6 }, { min: 2, max: 4 }, { min: 5, max: 9 }])
  const { series, legendData, hasNegativeSeries } = buildPanelLineSeries([leaf], { outputId: 'job_io' })
  expect(series).toHaveLength(2)
  const [lower, upper] = series
  // 下边界 = min 序列（填充基线），上边界贡献 max - min（stack 惯用法）
  expect(lower.data).toEqual([1, 3, 2, 5])
  expect(upper.data).toEqual([1, 3, 2, 4])
  expect(upper.areaStyle).toBeTruthy()
  expect(lower.areaStyle).toBeUndefined()
  expect(lower.stack).toBeDefined()
  expect(lower.stack).toBe(upper.stack)
  // null 断点：显式 connectNulls=false，不插值不外推
  expect(lower.connectNulls).toBe(false)
  expect(upper.connectNulls).toBe(false)
  // 一个指标一条带：legend 单条目，两条序列同名
  expect(legendData).toEqual(['Read'])
  expect(lower.name).toBe('Read')
  expect(upper.name).toBe('Read')
  expect(hasNegativeSeries).toBe(false)
})

it('band：桶缺样本 → 该位置两序列同步 null（断点，填充不桥接）', () => {
  const leaf = bandLeaf('Read', 'read_speed', [{ min: 1, max: 2 }, null, { min: 3, max: 7 }, { min: null, max: 9 }])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'job_io' })
  const [lower, upper] = series
  // 映射后的数据点逐位断言：位置 1 与位置 3 为 null（不是 0，不被插值）
  expect(lower.data).toEqual([1, null, 3, null])
  expect(upper.data).toEqual([1, null, 4, null])
})

it('band：细粒度下孤立样本和零值仍显示标记，不跨空桶连线', () => {
  // 真实细粒度响应中，采样周期大于桶宽，所有有效点都可能被 null 隔开。
  const leaf = bandLeaf('CPU', 'cpu', [{ min: 0, max: 0 }, null, { min: 98, max: 99 }, null])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'job_cpu' })
  for (const item of series) {
    expect(item.symbol).toBe('circle')
    expect(item.showSymbol).toBe(true)
    expect(item.showAllSymbol).toBe(true)
    expect(item.symbolSize).toBe(4)
    expect(item.connectNulls).toBe(false)
  }
  expect(series[0].data).toEqual([0, null, 98, null])
  expect(series[1].data).toEqual([0, null, 1, null])
})

it('band：连续样本保持隐藏标记，避免粗粒度图表增加视觉噪声', () => {
  const leaf = bandLeaf('CPU', 'cpu', [{ min: 98, max: 99 }, { min: 97, max: 98 }])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'job_cpu' })
  expect(series.every(item => item.showSymbol === false || item.symbol === 'none')).toBe(true)
})

it('band：多指标各成一带，stack 键互不冲突', () => {
  const leaves = [
    bandLeaf('Read', 'read_speed', [{ min: 1, max: 2 }, { min: 2, max: 3 }]),
    bandLeaf('Write', 'write_speed', [{ min: 10, max: 20 }, { min: 12, max: 22 }]),
  ]
  const { series, legendData } = buildPanelLineSeries(leaves, { outputId: 'job_io' })
  expect(series).toHaveLength(4)
  expect(legendData).toEqual(['Read', 'Write'])
  const stacks = series.map(item => String(item.stack))
  expect(new Set(stacks).size).toBe(2)
})

it('raw：单指标单序列，选项形状与现状一致（无 stack / areaStyle / 边界数组复制）', () => {
  const leaves: PanelSeriesLeaf[] = [
    { name: 'Read', key: 'read_speed', values: [1, 2, 3, 4], negative: false },
    { name: 'Write', key: 'write_speed', values: [5, 6, 7, 8], negative: false },
  ]
  const { series, legendData } = buildPanelLineSeries(leaves, { outputId: 'job_io' })
  expect(series).toHaveLength(2)
  for (const item of series) {
    expect(item.stack).toBeUndefined()
    expect(item.areaStyle).toBeUndefined()
    expect(item.connectNulls).toBeUndefined()
    expect(String(item.id)).not.toMatch(/:(min|band)$/)
  }
  expect(series[0].data).toEqual([1, 2, 3, 4])
  expect(series[0].id).toBe('job_io:read_speed')
  expect(series[1].id).toBe('job_io:write_speed')
  expect(legendData).toEqual(['Read', 'Write'])
})

it('malformed：全 null 指标 → 不抛异常，数据点全 null（无绘制）', () => {
  const leaf = bandLeaf('x', 'x', [null, null, null])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'o' })
  expect(series).toHaveLength(2)
  expect(series[0].data).toEqual([null, null, null])
  expect(series[1].data).toEqual([null, null, null])
})

it('alignedTimeAxis 不回归：band 双序列经时间轴对齐后 null 断点保留且 connectNulls=false', () => {  const leaf = bandLeaf('Read', 'read_speed', [{ min: 1, max: 2 }, { min: 3, max: 6 }, null, { min: 5, max: 9 }])
  const { series } = buildPanelLineSeries([leaf], { outputId: 'job_io' })
  const option: EChartsOption = {
    xAxis: { type: 'category', data: times },
    series,
  }
  const aligned = alignedTimeAxis(option, [start, start + 180000])
  const alignedSeries = (aligned.series ?? []) as Array<{ connectNulls?: boolean; data?: unknown[]; stack?: string }>
  expect(alignedSeries).toHaveLength(2)
  for (const item of alignedSeries) {
    expect(item.connectNulls).toBe(false)
    expect(item.stack).toBe(String(series[0].stack))
  }
  // 两条序列的 null 位置一致（第三桶断点），且非 null 点映射为 [时间毫秒, 值]
  const lowerData = alignedSeries[0].data as [number, number | null][]
  const upperData = alignedSeries[1].data as [number, number | null][]
  expect(lowerData.map(point => point[1])).toEqual([1, 3, null, 5])
  expect(upperData.map(point => point[1])).toEqual([1, 3, null, 4])
  expect(lowerData.map(point => point[0])).toEqual(upperData.map(point => point[0]))
})

// ---------------------------------------------------------------------------
// plain 单线分支孤立点可见性（task-5 sparse followup：稀疏序列不可整图藏空）
// ---------------------------------------------------------------------------

it('plain：孤立非 null 样本（含实测 0）必须显示可见 marker，null/0 原始数据保持', () => {
  // overview ts_cpu/ts_mem 真实形态：[100,null,0] 两个孤立点没有可连线段，
  // 常态 showSymbol:false 会把整图藏空（只剩坐标轴）
  const leaf: PanelSeriesLeaf = { name: 'CPU', key: 'cpu_percent', values: [100, null, 0], negative: false }
  const { series } = buildPanelLineSeries([leaf], { outputId: 'cpumem' })
  expect(series).toHaveLength(1)
  const item = series[0]
  expect(item.data).toEqual([100, null, 0]) // null 断线与实测 0 原样保留
  expect(item.showSymbol).toBe(true) // RED：当前 false → 无任何绘制点
  expect(item.symbol).toBe('circle')
  expect(item.symbolSize).toBe(4)
  expect(item.showAllSymbol).toBe(true) // 长轴 interval 下孤立点不被坐标轴间隔隐藏
  // 不桥接缺失：connectNulls 选项保持缺省（ECharts 模型缺省 false，不插值不外推）
  expect(item.connectNulls).toBeUndefined()
})

it('plain：两侧缺失的中间孤立样本同样显示 marker', () => {
  const leaf: PanelSeriesLeaf = { name: 'GPU', key: 'gpu_util', values: [null, 55, null], negative: false }
  const { series } = buildPanelLineSeries([leaf], { outputId: 'gpu' })
  expect(series[0].showSymbol).toBe(true)
  expect(series[0].data).toEqual([null, 55, null])
})

it('plain：单样本序列显示 marker（单点没有可连线段）', () => {
  const leaf: PanelSeriesLeaf = { name: 'Mem', key: 'mem_mb', values: [440.39], negative: false }
  const { series } = buildPanelLineSeries([leaf], { outputId: 'cpumem' })
  expect(series[0].showSymbol).toBe(true)
})

it('plain：连续序列（含 null 桶但无孤立点）保持 marker 隐藏，不引入全量逐点 symbol', () => {
  // 真实 INK 高密度曲线形态：周期性断桶但每个非 null 点都有相邻非 null 邻居
  const dense = Array.from({ length: 300 }, (_, i) => (i % 50 === 0 ? null : i))
  const leaf: PanelSeriesLeaf = { name: 'Conn', key: 'connections', values: dense, negative: false }
  const { series } = buildPanelLineSeries([leaf], { outputId: 'net' })
  expect(series[0].showSymbol).toBe(false)
})

it('plain：>2000 长序列维持 large/sampling 降载路径，marker 保持隐藏', () => {
  const values = Array.from({ length: 2500 }, (_, i) => (i % 97 === 0 && i > 0 ? null : i))
  const leaf: PanelSeriesLeaf = { name: 'Dense', key: 'k', values, negative: false }
  const { series } = buildPanelLineSeries([leaf], { outputId: 'o' })
  expect(series[0].showSymbol).toBe(false)
  expect((series[0] as { sampling?: string }).sampling).toBe('lttb')
  expect((series[0] as { large?: boolean }).large).toBe(true)
})
