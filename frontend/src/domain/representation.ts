/**
 * representation — 面板类型 × 表示（raw / bucket）矩阵的域层纯函数。
 *
 * v2 详情协议（detail-pipeline 计划 todo #6）在 bucket 表示下把每个时间桶的
 * 标量指标输出为 `{ min, max }` 成对摘要：`value[metric]` 按桶位置排列、
 * min/max 是同一桶的成对字段，取代 v1 "min/max 两条实体序列"的平行数组形态。
 * 嵌套明细（fileIO / processes / ops / devices）在 bucket 表示下是桶内最后样本
 * 快照，缺失桶为 null。本模块集中提供：
 * - band 叶子判定 / zip（v1 双实体兼容投影）/ split（渲染解包，强制同 null 同步）
 * - ECharts min/max 包络双边界序列（stack 惯用法，见 buildPanelLineSeries 注释）
 * - 快照面板读数（尾部第一个非 null 样本）
 * - 累积直方图按表示分叉（task-1 结论：CUMULATIVE；bucket 载荷后端已 delta-merged）
 * - 图卡角落 RAW / BUCKET(width) 模式徽标文本
 */
import type { LineSeriesOption } from 'echarts'
import { CHART_DEFAULT_COLORS } from '@/utils/constants'
import type { BandMetricSummary } from './detailStream'

export type SeriesValues = readonly (number | null)[]
/** band 表示下的叶子：按桶位置排列的 {min,max} 成对摘要；桶内无样本为 null 元素（或字段级 null）。 */
export type PairedBand = readonly (BandMetricSummary | null)[]

function isBandMetricSummary(value: unknown): value is BandMetricSummary {
  if (!value || typeof value !== 'object') return false
  const { min, max } = value as Record<string, unknown>
  return (min === null || typeof min === 'number') && (max === null || typeof max === 'number')
}

/** 数组每个元素都是 null 或 {min,max} 摘要 → v2 成对 band 叶子（空数组按 raw 空序列处理）。 */
export function isPairedBand(value: unknown): value is PairedBand {
  if (!Array.isArray(value) || value.length === 0) return false
  return value.every(item => item === null || isBandMetricSummary(item))
}

/** v1 兼容投影：min/max 两条实体序列（各自对齐同一桶时间轴）zip 成同桶成对字段。 */
export function zipPairedBand(min: readonly unknown[], max: readonly unknown[]): (BandMetricSummary | null)[] {
  const length = Math.max(min.length, max.length)
  const points: (BandMetricSummary | null)[] = []
  for (let index = 0; index < length; index++) {
    const low = min[index]
    const high = max[index]
    points.push({
      min: typeof low === 'number' ? low : null,
      max: typeof high === 'number' ? high : null,
    })
  }
  return points
}

/**
 * 渲染解包：成对 band → 平行的 min/max 数组，且强制"同 null 同步"——
 * 任一侧缺样本（null 元素或字段级 null）则两边界在该桶同时为 null。
 * 同步是 stack 填充不桥接的前置条件：一侧有值一侧缺值会让上边界贡献 (max-min)
 * 与下边界错位，产生负高度或跨缺口填充。
 */
export function splitPairedBand(points: readonly unknown[]): { min: (number | null)[]; max: (number | null)[] } {
  const min: (number | null)[] = []
  const max: (number | null)[] = []
  for (const point of points) {
    if (isBandMetricSummary(point) && point.min !== null && point.max !== null) {
      min.push(point.min)
      max.push(point.max)
    } else {
      min.push(null)
      max.push(null)
    }
  }
  return { min, max }
}

/** 快照数组（桶内最后样本，缺桶 null）取尾部第一个非 null 值；无样本为 null。 */
export function latestSnapshot(values: readonly (number | null)[] | undefined): number | null {
  if (!values) return null
  for (let index = values.length - 1; index >= 0; index--) {
    const value = values[index]
    if (typeof value === 'number' && Number.isFinite(value)) return value
  }
  return null
}

/** latestSnapshot 的非数字泛化（alive 布尔 / source 字符串等快照字段）。 */
export function latestNonNull<T>(values: readonly (T | null)[] | undefined): T | null {
  if (!values) return null
  for (let index = values.length - 1; index >= 0; index--) {
    const value = values[index]
    if (value !== null && value !== undefined) return value
  }
  return null
}

/** 数组存在任一非 null 样本（全 null 视为无数据，用于空态与占位判断）。 */
export function hasAnyValue(values: readonly (number | null)[] | undefined): boolean {
  return !!values && values.some(value => value !== null)
}

/**
 * 把叶子统一读成数值序列（快照面板 / total 线 / 排序口径用）：
 * - raw 数组 → 原样
 * - 成对 band → max 序列（上包络口径）
 * - v1 旧平行 {min, max} 数组 → max 序列（过渡兼容）
 * - 其他形状 → 空数组（不抛异常）
 */
export function seriesValues(leaf: unknown): (number | null)[] {
  if (isPairedBand(leaf)) {
    return leaf.map(point => (point && typeof point.max === 'number' && Number.isFinite(point.max) ? point.max : null))
  }
  if (Array.isArray(leaf)) {
    return leaf.map(item => (typeof item === 'number' && Number.isFinite(item) ? item : null))
  }
  if (leaf && typeof leaf === 'object') {
    const record = leaf as Record<string, unknown>
    if (Array.isArray(record.max)) return seriesValues(record.max)
    if (Array.isArray(record.min)) return seriesValues(record.min)
  }
  return []
}

/** 图卡模式徽标：v2 resolution 含 representation=bucket 时显示桶宽，其余（含 v1）一律 RAW。 */
export function modeBadgeText(section: unknown): string {
  if (!section || typeof section !== 'object') return 'RAW'
  const record = section as Record<string, unknown>
  if (record.representation !== 'bucket') return 'RAW'
  const width = record.bucket_width_ms
  if (typeof width !== 'number' || !Number.isFinite(width) || width <= 0) return 'BUCKET'
  const seconds = width / 1000
  return Number.isInteger(seconds) ? `BUCKET(${seconds}s)` : `BUCKET(${width}ms)`
}

/**
 * 将累积直方图行序列转换为周期增量（task-1 判定：采集端输出 CUMULATIVE）。
 * 负差分按计数器重置钳 0；null 行（桶缺样本）无法差分，输出 null。
 * 单行输入无可差分行 → 空输出：与后端 (d).4c 的 null 语义一致，
 * 区间内容不可观测时不冒充 0、也不把累积原值当成增量显示。
 */
export function diffCumulativeHist(
  hist: readonly (readonly (number | null)[] | null)[],
  bucketCount = 64,
): (number[] | null)[] {
  if (hist.length <= 1) return []
  const rows: (number[] | null)[] = []
  for (let rowIndex = 1; rowIndex < hist.length; rowIndex++) {
    const previous = hist[rowIndex - 1]
    const current = hist[rowIndex]
    if (!current || !previous) {
      rows.push(null)
      continue
    }
    const row: number[] = []
    for (let bucketIndex = 0; bucketIndex < bucketCount; bucketIndex++) {
      const count = (current[bucketIndex] ?? 0) - (previous[bucketIndex] ?? 0)
      row.push(count > 0 ? count : 0)
    }
    rows.push(row)
  }
  return rows
}

/**
 * 直方图行按表示分叉（task-1 (e) 处置结论）：
 * - raw：后端透传累积行，保留差分路径（diffCumulativeHist）；
 * - bucket：后端已按 diff-then-sum 规则把桶内直方图差分合并完毕，
 *   前端二次差分会把增量再次相减（趋零/钳 0），必须原样消费；
 *   null 行 = 该桶无样本，跳过绘制。
 */
export function histogramRows(
  hist: readonly (readonly (number | null)[] | null)[],
  representation: 'raw' | 'bucket',
  bucketCount = 64,
): (number[] | null)[] {
  if (representation === 'bucket') {
    return hist.map(row => {
      if (!row) return null
      const truncated: number[] = []
      for (let bucketIndex = 0; bucketIndex < bucketCount; bucketIndex++) {
        const count = row[bucketIndex]
        truncated.push(typeof count === 'number' && Number.isFinite(count) && count > 0 ? count : 0)
      }
      return truncated
    })
  }
  return diffCumulativeHist(hist, bucketCount)
}

/** LinePanel / FsMetaPanel / GpuPanel 共用的叶子输入（values/band 均为已缩放序列）。 */
export interface PanelSeriesLeaf {
  readonly name: string
  readonly key: string
  /** 主序列：raw 采样值，或 band 的上边界（max）。 */
  readonly values: SeriesValues
  /** band 下边界（min）；存在即按 band（包络）模式渲染。 */
  readonly band?: SeriesValues
  readonly negative: boolean
}

export interface PanelSeriesResult {
  readonly series: LineSeriesOption[]
  readonly legendData: string[]
  readonly hasNegativeSeries: boolean
}

/**
 * 面板折线序列构建：raw 叶子单线（保持既有选项形状），band 叶子 min/max 双边界 + 范围填充。
 *
 * ECharts 没有原生"两线之间填充"，标准做法（官方 confidence-band 示例）是堆叠：
 * 下边界序列以 min 参与 stack，上边界序列叠加 (max - min) 并携带 areaStyle。
 * areaStyle 填充的是"序列值 → 堆叠基线"（即下方序列的值 = min）的区域，因此
 * 下边界必须是 min（作为填充基线），上边界贡献差值，阴影才是 min→max 包络，
 * 而不是 y 轴基线→max 的面积。两条序列同名 → legend 仅一个条目（一个指标一条带），
 * 点击图例整体开关。桶缺样本处两序列同步 null + connectNulls=false：
 * 线与填充在缺口两侧各自闭合，不插值、不桥接。
 */
export function buildPanelLineSeries(
  leaves: readonly PanelSeriesLeaf[],
  options: { readonly outputId: string; readonly smooth?: boolean; readonly representation?: 'raw' | 'bucket' },
): PanelSeriesResult {
  const series: LineSeriesOption[] = []
  const legendData: string[] = []
  let hasNegativeSeries = false
  for (const [leafIndex, leaf] of leaves.entries()) {
    if (leaf.negative) hasNegativeSeries = true
    const base = CHART_DEFAULT_COLORS[leafIndex % CHART_DEFAULT_COLORS.length]
    const long = leaf.values.length > 2000
    // 常态关闭 symbol：几百点逐点画 symbol 的渲染开销与视觉噪声都不划算，hover 定位交给 axis tooltip
    const symbol = long
      ? { large: true as const, largeThreshold: 2000, showSymbol: false, sampling: 'lttb' as const }
      : { showSymbol: false }
    // smooth 仅在调用方显式开启时写入键：LinePanel raw 序列须与既有选项形状逐字段一致
    const smooth = options.smooth === true ? { smooth: true as const } : {}
    if (options.representation === 'raw') {
      const distinctBounds = leaf.band && leaf.band.some((value, index) => value !== leaf.values[index])
      const values = distinctBounds && leaf.band ? [leaf.band, leaf.values] : [leaf.values]
      for (const [index, data] of values.entries()) {
        const name = distinctBounds ? `${leaf.name} (${index === 0 ? 'min' : 'max'})` : leaf.name
        series.push({
          id: `${options.outputId}:${leaf.key}:raw:${index}`,
          name,
          type: 'line',
          data: [...data],
          connectNulls: true,
          symbol: 'circle',
          symbolSize: 4,
          showSymbol: data.filter(value => value !== null).length <= 1,
          itemStyle: { color: base },
          lineStyle: { color: base, width: 2, type: distinctBounds && index === 0 ? 'dashed' : 'solid' },
        })
        legendData.push(name)
      }
      continue
    }
    if (leaf.band) {
      const stackKey = `band:${options.outputId}:${leaf.key}`
      const lower: (number | null)[] = []
      const delta: (number | null)[] = []
      leaf.values.forEach((value, index) => {
        const low = leaf.band?.[index] ?? null
        if (value === null || low === null) {
          lower.push(null)
          delta.push(null)
        } else {
          lower.push(low)
          delta.push(value - low)
        }
      })
      const hasIsolatedPoint = lower.some((value, index) =>
        value !== null && lower[index - 1] == null && lower[index + 1] == null,
      )
      const bandSymbol = {
        symbol: 'circle',
        symbolSize: 4,
        showSymbol: hasIsolatedPoint,
        showAllSymbol: true,
      } as const
      series.push({
        id: `${options.outputId}:${leaf.key}:min`,
        name: leaf.name,
        type: 'line',
        stack: stackKey,
        data: lower,
        connectNulls: false,
        itemStyle: { color: base },
        lineStyle: { color: base, width: 1, opacity: 0.9 },
        ...bandSymbol,
      })
      series.push({
        id: `${options.outputId}:${leaf.key}:band`,
        name: leaf.name,
        type: 'line',
        stack: stackKey,
        data: delta,
        connectNulls: false,
        itemStyle: { color: base },
        lineStyle: { color: base, width: 2 },
        areaStyle: { color: base, opacity: 0.18 },
        ...bandSymbol,
      })
    } else {
      // 孤立非 null 样本（两侧缺样本或序列边界，含单样本与实测 0）没有可连线段，
      // 常态 showSymbol:false 会把稀疏序列整图藏空（只剩坐标轴）。复用 band 分支的
      // 孤立点策略：仅当该序列存在孤立点时显示 circle 4px marker——不 connectNulls
      // 桥接、不补 0；连续序列（含 >2000 走 large/sampling 降载路径）保持 marker
      // 隐藏，不引入全量逐点 symbol 的渲染开销（细节页高密度曲线零回归）。
      const hasIsolatedPoint =
        !long && leaf.values.some((value, index) =>
          value !== null && leaf.values[index - 1] == null && leaf.values[index + 1] == null,
        )
      series.push({
        id: `${options.outputId}:${leaf.key}`,
        name: leaf.name,
        type: 'line',
        data: [...leaf.values],
        ...smooth,
        itemStyle: { color: base },
        lineStyle: { color: base, width: 2 },
        ...(hasIsolatedPoint
          ? { symbol: 'circle' as const, symbolSize: 4, showSymbol: true, showAllSymbol: true }
          : symbol),
      })
    }
    legendData.push(leaf.name)
  }
  return { series, legendData, hasNegativeSeries }
}
