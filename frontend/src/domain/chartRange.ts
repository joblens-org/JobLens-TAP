import type { EChartsOption } from 'echarts'

/** 分类时序图仅收紧坐标范围，不删除空桶、不连接缺失数据。 */
export function adaptiveChartRange(option: EChartsOption): EChartsOption {
  const xAxis = Array.isArray(option.xAxis) ? undefined : option.xAxis
  const yAxis = Array.isArray(option.yAxis) ? undefined : option.yAxis
  if (xAxis?.type !== 'category' || yAxis?.type !== 'value') return option
  const series = Array.isArray(option.series) ? option.series : option.series ? [option.series] : []
  // 堆叠、双轴和非折线图由各自配置管理，避免使用原始值误算范围。
  if (series.some(item => item.type !== 'line' || item.stack || item.xAxisIndex || item.yAxisIndex)) return option

  let first = Infinity
  let last = -1
  let low = Infinity
  let high = -Infinity
  for (const item of series) {
    if (item.type !== 'line' || !Array.isArray(item.data)) continue
    item.data.forEach((point, index) => {
      const value = typeof point === 'object' && point !== null && 'value' in point ? point.value : point
      if (typeof value !== 'number' || !Number.isFinite(value)) return
      first = Math.min(first, index)
      last = Math.max(last, index)
      low = Math.min(low, value)
      high = Math.max(high, value)
    })
  }
  const empty = last < 0
  const padding = empty ? 0 : (high - low || Math.abs(high) || 10) * 0.1
  // 非负指标 y 轴起点固定为 0，避免小波动被放大；含负值的指标保留负向范围。
  const min = empty ? 0 : low >= 0 ? 0 : low - padding
  const max = empty ? 1 : high <= 0 && low < 0 ? Math.min(0, high + padding) : high + padding
  const start = empty ? 0 : first
  const categories = 'data' in xAxis && Array.isArray(xAxis.data) ? xAxis.data : []
  const end = empty ? Math.max(0, categories.length - 1) : last
  return {
    ...option,
    xAxis: {
      ...xAxis,
      min: start,
      max: end,
      boundaryGap: start === end,
      axisLabel: { ...xAxis.axisLabel, interval: 'auto', hideOverlap: true },
    },
    yAxis: {
      ...yAxis, scale: true, min, max,
      axisLabel: {
        formatter: (value: number) => new Intl.NumberFormat('en-US', { maximumSignificantDigits: 4 }).format(value),
        ...yAxis.axisLabel,
      },
    },
  }
}
