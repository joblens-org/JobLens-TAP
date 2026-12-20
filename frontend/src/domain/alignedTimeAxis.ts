import type { EChartsOption, LineSeriesOption, CustomSeriesOption } from 'echarts'
import type { DetailTimeRange } from './detailTime'
import { parseServerTime } from './datetime'
import { alignedHeatmap } from './alignedHeatmap'
import { gapAwareLine } from './lineGaps'

export function timestampMillis(value: unknown): number {
  if (typeof value === 'number') return value < 1e12 ? value * 1000 : value
  if (typeof value === 'string') return parseServerTime(value)?.getTime() ?? NaN
  return NaN
}

/**
 * 仅更新时间窗（xAxis min/max）是否安全：time 轴且无 custom series。
 * custom（热力图）的 renderItem 在构建期捕获时间范围做矩形裁剪，range 变化必须整图重建。
 */
export function isTimeWindowPatchable(option: EChartsOption): boolean {
  const axis = Array.isArray(option.xAxis) ? option.xAxis[0] : option.xAxis
  if (axis?.type !== 'time') return false
  const series = Array.isArray(option.series) ? option.series : option.series ? [option.series] : []
  return !series.some(item => item.type === 'custom')
}

/** 使用真实时间坐标统一各面板边界，不将不等间隔采样压成等距分类。 */
export function alignedTimeAxis(option: EChartsOption, range: DetailTimeRange): EChartsOption {
  const axis = Array.isArray(option.xAxis) ? undefined : option.xAxis
  if (!axis || axis.type !== 'category' || !('data' in axis) || !Array.isArray(axis.data)) return option
  const times = axis.data.map(timestampMillis)
  if (times.some(value => !Number.isFinite(value))) return option
  const series = Array.isArray(option.series) ? option.series : option.series ? [option.series] : []
  if (series.some(item => item.type !== 'line' && item.type !== 'heatmap')) return option
  const heatmap = series.some(item => item.type === 'heatmap')
  const lines: (LineSeriesOption | CustomSeriesOption)[] = series.map(item => {
    if (item.type === 'heatmap') return alignedHeatmap(item, times, range)
    if (item.type !== 'line') return { type: 'line', data: [] }
    const data = Array.isArray(item.data) ? item.data : []
    const mapped = data.map((point, index): [number, number | null] => {
      const value = typeof point === 'object' && point !== null && 'value' in point ? point.value : point
      return [times[index], typeof value === 'number' && Number.isFinite(value) ? value : null]
    })
    return {
      ...item,
      connectNulls: false,
      // band（stack 双边界）序列：桶时间轴等间隔，null 桶即"该桶无样本"的真实断点，
      // 必须原位保留——gapAwareLine 会把观测间隔中位数 2×以内的 null 当 v1 稀疏轴的
      // 正常空桶删除，使 min/max 边界与 areaStyle 填充跨缺口桥接。非 stack 序列
      // 沿用 gapAwareLine 的既有语义（短空槽跳过、长缺口补断线标记）。
      data: item.connectNulls ? mapped.filter(point => point[1] !== null) : item.stack ? mapped : gapAwareLine(mapped),
    }
  })
  const tooltip = Array.isArray(option.tooltip) ? undefined : option.tooltip
  const originalFormatter = tooltip?.formatter
  return {
    ...option,
    xAxis: {
      type: 'time', min: range[0], max: range[1], boundaryGap: [0, 0],
      axisLabel: { hideOverlap: true, formatter: (value: number) => new Date(value).toLocaleTimeString('en-GB', { hour12: false }) },
    },
    tooltip: {
      ...tooltip,
      confine: true,
      formatter: typeof originalFormatter === 'function' ? (params, ticket, callback?: (ticket: string, content: string | HTMLElement | HTMLElement[]) => void) => {
        const items = Array.isArray(params) ? params : [params]
        const mapped = items.map(item => ({
          ...item,
          name: Array.isArray(item.value) ? new Date(Number(item.value[0])).toLocaleString('en-GB', { hour12: false }) : item.name,
          value: Array.isArray(item.value) ? heatmap ? [item.value[4], item.value[1], item.value[2]] : item.value[1] : item.value,
        }))
        return originalFormatter(Array.isArray(params) ? mapped : mapped[0], ticket, callback ?? (() => {}))
      } : originalFormatter,
    },
    series: lines,
    ...(heatmap && option.visualMap && !Array.isArray(option.visualMap) ? { visualMap: { ...option.visualMap, dimension: 2 } } : {}),
  }
}
