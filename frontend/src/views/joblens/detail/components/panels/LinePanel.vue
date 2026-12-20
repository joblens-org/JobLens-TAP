<template>
  <!--
    LinePanel - 折线图子面板（面板×表示矩阵：raw=折线 / bucket=min-max 包络）
    输入 sectionData = { timestamp, value }
      - value 为 [{min,max}|null] → 单指标 band（v2 成对字段，同桶 min/max）
      - value 为 { leaf: [{min,max}|null] } → 多指标 band（每个 leaf 一条带）
      - value 为 { leaf: number[] } / number[] → 单序列线（raw 表示，兼容旧形态）
    band 渲染：min/max 双边界 + 范围填充（stack 惯用法见 domain/representation.ts），
    null 桶断线断填充；单位按 panel.options.unit 自适应字节缩放。
  -->
  <EchartsLine :option="chartOption" height="100%" />
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { EChartsOption } from 'echarts'
import EchartsLine from '@/components/EchartsLine.vue'
import { CHART_DEFAULT_COLORS } from '@/utils/constants'
import { maxLog1024, formatChartTooltipValue } from '@/utils/format'
import { formatServerTimeLocal, formatShortAxisTime } from '@/domain/datetime'
import type { PanelConfig } from '@/api/joblens'
import { ioSeriesKeys, metricUnitSuffix, resolveIoView, type MetricUnit } from '@/domain/ioPanels'
import { scaleNullable } from '@/domain/detailProjection'
import { buildPanelLineSeries, isPairedBand, splitPairedBand } from '@/domain/representation'
import { linePanelLayout } from '@/domain/linePanelLayout'

const props = defineProps<{
  panel: PanelConfig
  sectionData: unknown
}>()

type SeriesValue = (number | null)[]
interface MonitorSectionData { timestamp: string[]; value: unknown; representation?: 'raw' | 'bucket' }
interface Leaf { name: string; key: string; max: SeriesValue; min?: SeriesValue; negative: boolean }

type PanelUnit = MetricUnit

const NON_TIMESERIES_KEYS = new Set(['paths', 'fileIO', 'fileMeta', 'processes', 'io_bytes'])
const KNOWN_RATE_ORDER = ['write_speed', 'read_speed', 'send_rate', 'recv_rate']

const SERIES_DISPLAY_NAMES: Record<string, string> = {
  write_speed: 'Write',
  read_speed: 'Read',
  rchar_speed: 'Read',
  wchar_speed: 'Write',
  read_iops: 'Read IOPS',
  write_iops: 'Write IOPS',
  write_bytes_total: 'Write Total',
  read_bytes_total: 'Read Total',
}

function displaySeriesName(key: string): string {
  return SERIES_DISPLAY_NAMES[key] ?? key
}

function resolveStringOptionList(panel: PanelConfig, key: string): string[] | undefined {
  const value = panel.options?.[key]
  if (!Array.isArray(value)) return undefined
  return value.filter((item): item is string => typeof item === 'string')
}

function resolveUnit(panel: PanelConfig): PanelUnit {
  const ioView = resolveIoView(panel)
  if (ioView) return ioView.unit
  const opt = panel.options?.unit
  // 'MiB'：overview mem_mb 契约——原始数值已是 MiB，后缀恒 MiB、不做 1024 幂缩放
  if (opt === 'percent' || opt === 'bytes' || opt === 'bytes_per_sec' || opt === 'count' || opt === 'ops_per_sec' || opt === 'MiB') {
    return opt
  }
  const output = panel.metric?.output
  switch (output) {
    case 'job_cpu':
      return 'percent'
    case 'job_mem':
      return 'bytes'
    case 'job_io':
    case 'job_net':
      return 'bytes_per_sec'
    default:
      return 'count'
  }
}

function buildYAxis(name: string, hasNegativeSeries: boolean): EChartsOption['yAxis'] {
  return {
    type: 'value',
    ...(hasNegativeSeries ? {} : { min: 0 }),
    scale: false,
    name,
    axisLine: { show: true, lineStyle: { color: '#666666' } },
    axisTick: { show: true },
    splitLine: { show: true, lineStyle: { color: '#f0f0f0' } },
  }
}

function orderKeys(keys: string[]): string[] {
  const ordered: string[] = []
  for (const key of KNOWN_RATE_ORDER) {
    if (keys.includes(key)) ordered.push(key)
  }
  for (const key of keys) {
    if (!ordered.includes(key)) ordered.push(key)
  }
  return ordered
}

function selectKeys(obj: Record<string, unknown>, len: number, whitelist?: string[]): string[] {
  const keys: string[] = []
  for (const [key, leaf] of Object.entries(obj)) {
    if (NON_TIMESERIES_KEYS.has(key)) continue
    if (isPairedBand(leaf)) {
      if (leaf.length !== len) continue
    } else if (Array.isArray(leaf)) {
      if (leaf.length !== len) continue
      if (!leaf.every((v) => v === null || typeof v === 'number')) continue
    } else {
      continue
    }
    keys.push(key)
  }
  const filtered = whitelist ? keys.filter((key) => whitelist.includes(key)) : keys
  return orderKeys(filtered)
}

function collectLeaves(section: MonitorSectionData | undefined): Leaf[] {
  const value = section?.value
  const len = section?.timestamp?.length ?? 0
  if (isPairedBand(value)) {
    const { min, max } = splitPairedBand(value)
    return [{ name: props.panel.title, key: '', max, min, negative: false }]
  }
  if (Array.isArray(value)) {
    return [{ name: props.panel.title, key: '', max: value as SeriesValue, negative: false }]
  }
  if (!value || typeof value !== 'object') return []
  const obj = value as Record<string, unknown>
  const negativeKeys = new Set(resolveStringOptionList(props.panel, 'negativeSeries') ?? [])
  const whitelist = resolveStringOptionList(props.panel, 'series')
  const keys = ioSeriesKeys(selectKeys(obj, len, whitelist), props.panel)
  return keys.map((key) => {
    const leaf = obj[key]
    if (isPairedBand(leaf)) {
      const { min, max } = splitPairedBand(leaf)
      return { name: displaySeriesName(key), key, max, min, negative: negativeKeys.has(key) }
    }
    return { name: displaySeriesName(key), key, max: leaf as SeriesValue, negative: negativeKeys.has(key) }
  })
}

/** tooltip 行文本：band 的两条 stack 序列（:min 基线 + :band 差值）合并为一行 min–max。 */
function tooltipLines(params: unknown[], suffix: string): string[] {
  const scalar = (value: unknown): number | null => (typeof value === 'number' && Number.isFinite(value) ? value : null)
  const bandPairs = new Map<string, { name: string; min: number | null; delta: number | null }>()
  const plain: string[] = []
  for (const item of params) {
    if (!item || typeof item !== 'object') continue
    const record = item as Record<string, unknown>
    const seriesId = typeof record.seriesId === 'string' ? record.seriesId : ''
    const seriesName = typeof record.seriesName === 'string' ? record.seriesName : ''
    if (seriesId.endsWith(':min') || seriesId.endsWith(':band')) {
      const pair = bandPairs.get(seriesName) ?? { name: seriesName, min: null, delta: null }
      if (seriesId.endsWith(':min')) pair.min = scalar(record.value)
      else pair.delta = scalar(record.value)
      bandPairs.set(seriesName, pair)
      continue
    }
    const displayValue = typeof record.value === 'number' && record.value < 0 ? Math.abs(record.value) : record.value
    const tail = suffix ? ` ${suffix}` : ''
    plain.push(`${seriesName}: ${formatChartTooltipValue(displayValue)}${tail}`)
  }
  const bandText = [...bandPairs.values()].map((pair) => {
    // stack 后上边界显示值 = min + (max - min)；缺样本侧为 null 时显示 '-'
    const low = pair.min
    const high = pair.min !== null && pair.delta !== null ? pair.min + pair.delta : null
    const tail = suffix ? ` ${suffix}` : ''
    return `${pair.name}: ${low === null ? '-' : formatChartTooltipValue(low)} – ${high === null ? '-' : formatChartTooltipValue(high)}${tail}`
  })
  return [...plain, ...bandText]
}

const chartOption = computed<EChartsOption>(() => {
  const section = props.sectionData as MonitorSectionData | undefined
  const timestamps = section?.timestamp ?? []
  const xData = timestamps
  const unit = resolveUnit(props.panel)
  const leaves = collectLeaves(section)

  let log = 0
  if (unit === 'bytes' || unit === 'bytes_per_sec') {
    for (const leaf of leaves) {
      log = Math.max(log, maxLog1024(leaf.max.filter((n): n is number => n !== null)))
      if (leaf.min) log = Math.max(log, maxLog1024(leaf.min.filter((n): n is number => n !== null)))
    }
  }
  const suffix = metricUnitSuffix(unit, log)
  const { series, legendData, hasNegativeSeries } = buildPanelLineSeries(
    leaves.map((leaf) => ({
      name: leaf.name,
      key: leaf.key,
      values: scaleNullable(leaf.max, { power: log, negative: leaf.negative }),
      ...(leaf.min ? { band: scaleNullable(leaf.min, { power: log, negative: leaf.negative }) } : {}),
      negative: leaf.negative,
    })),
    { outputId: props.panel.metric.output, representation: section?.representation },
  )

  return {
    color: CHART_DEFAULT_COLORS,
    ...linePanelLayout(legendData),
    // x 轴 category 值仍是原始 timestamp（数据/时区不改），仅标签渲染为短本地时间
    xAxis: {
      type: 'category',
      data: xData,
      axisLabel: {
        hideOverlap: true,
        interval: Math.max(0, Math.ceil(xData.length / 6) - 1),
        formatter: (value: string) => formatShortAxisTime(value),
      },
    },
    yAxis: buildYAxis(suffix, hasNegativeSeries),
    tooltip: {
      trigger: 'axis',
      formatter: (params: unknown) => {
        const arr = Array.isArray(params) ? params : [params]
        const first = arr[0]
        // tooltip 保留完整本地日期时间（原始 category 值为后端 ISO timestamp）
        const xLabel = first && typeof first === 'object' && 'name' in first ? String((first as Record<string, unknown>).name ?? '') : ''
        return [formatServerTimeLocal(xLabel), ...tooltipLines(arr, suffix)].join('<br/>')
      },
    },
    series,
  }
})
</script>
