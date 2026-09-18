<template>
  <!--
    LatencyHeatmapPanel - Brendan Gregg 风格 IO 时延热力图。
    输入 sectionData = { timestamp: string[], value: { read_hist: number[][], write_hist: number[][] } }
    后端提供累积直方图，组件内转换为每个采样周期增量计数。
  -->
  <div class="latency-heatmap-panel">
    <div class="heatmap-toolbar">
      <el-radio-group v-model="activeMode" size="small">
        <el-radio-button label="read">Read</el-radio-button>
        <el-radio-button label="write">Write</el-radio-button>
      </el-radio-group>
    </div>

    <div v-if="hasHeatmapData" class="heatmap-chart">
      <EchartsLine :option="heatmapOption" height="100%" />
    </div>
    <div v-else class="heatmap-empty">
      <el-empty description="No IO latency samples in this period" />
    </div>
  </div>
</template>

<script lang="ts">
/** eBPF 时延直方图的 48 个有效桶，顺序为从低时延到高时延。 */
export const LATENCY_BUCKET_LABELS: string[] = [
  '<1µs',
  '1-10µs',
  '11-20µs',
  '21-30µs',
  '31-40µs',
  '41-50µs',
  '51-60µs',
  '61-70µs',
  '71-80µs',
  '81-90µs',
  '91-99µs',
  '100-199µs',
  '200-299µs',
  '300-399µs',
  '400-499µs',
  '500-599µs',
  '600-699µs',
  '700-799µs',
  '800-899µs',
  '900-999µs',
  '1-2ms',
  '2-3ms',
  '3-4ms',
  '4-5ms',
  '5-6ms',
  '6-7ms',
  '7-8ms',
  '8-9ms',
  '9-10ms',
  '10-20ms',
  '20-30ms',
  '30-40ms',
  '40-50ms',
  '50-60ms',
  '60-70ms',
  '70-80ms',
  '80-90ms',
  '90-100ms',
  '100-200ms',
  '200-300ms',
  '300-400ms',
  '400-500ms',
  '500-600ms',
  '600-700ms',
  '700-800ms',
  '800-900ms',
  '900ms-1s',
  '≥1s',
]
</script>

<script setup lang="ts">
import { computed, ref } from 'vue'
import type { EChartsOption, HeatmapSeriesOption } from 'echarts'
import { ElEmpty, ElRadioButton, ElRadioGroup } from 'element-plus'
import EchartsLine from '@/components/EchartsLine.vue'
import type { PanelConfig } from '@/api/joblens'
import { formatChartTooltipValue, formatTime } from '@/utils/format'
import { timestampMillis } from '@/domain/alignedTimeAxis'
import { histogramRows } from '@/domain/representation'

// ---- Props 定义(与 LinePanel 一致契约)----
const props = defineProps<{
  panel: PanelConfig
  sectionData: unknown
}>()

// ---- 类型定义 ----
type HeatmapMode = 'read' | 'write'
type HeatmapCell = [number, number, number, number, number]

interface LatencyHeatmapSectionData {
  readonly timestamp: string[]
  readonly value: {
    readonly read_hist: readonly (readonly (number | null)[] | null)[]
    readonly write_hist: readonly (readonly (number | null)[] | null)[]
  }
  /** EntityPanel 投影注入的 v2 表示字段；v1 缺省按 raw（后端透传累积行）处理 */
  readonly representation?: 'raw' | 'bucket'
}

interface HeatmapBundle {
  readonly xLabels: string[]
  readonly cells: HeatmapCell[]
  readonly maxCount: number
}

const BUCKET_COUNT = 48

/**
 * 对数分段断点：缓解长尾计数在线性映射下低值区间被压缩、与背景难以区分的问题。
 * 每段使用独立颜色，最低段也保持足够饱和度以保证可见。
 */
const LATENCY_LOG_BREAKS = [1, 10, 100, 1000, 10000, 100000]
const LATENCY_PIECE_COLORS = ['#9ecae1', '#6baed6', '#3182bd', '#2171b5', '#08519c', '#08306b']

function buildLatencyPieces(maxCount: number): { min: number; max?: number; label: string; color: string }[] {
  const bounds = LATENCY_LOG_BREAKS.filter(value => value <= maxCount)
  if (bounds.length === 0) bounds.push(1)
  return bounds.map((min, index) => {
    const next = bounds[index + 1]
    const color = LATENCY_PIECE_COLORS[Math.min(index, LATENCY_PIECE_COLORS.length - 1)] ?? '#08306b'
    return next === undefined
      ? { min, label: `≥${min}`, color }
      : { min, max: next - 1, label: `${min}–${next - 1}`, color }
  })
}

const reversedBucketLabels = [...LATENCY_BUCKET_LABELS].reverse()
const activeMode = ref<HeatmapMode>('read')

const section = computed<LatencyHeatmapSectionData | undefined>(() => {
  return props.sectionData as LatencyHeatmapSectionData | undefined
})

const activeHist = computed<readonly (readonly (number | null)[] | null)[]>(() => {
  const value = section.value?.value
  return activeMode.value === 'read' ? value?.read_hist ?? [] : value?.write_hist ?? []
})

const heatmapBundle = computed<HeatmapBundle>(() => {
  const rawTimestamps = section.value?.timestamp ?? []
  // task-1 (e) 处置：直方图形态为 CUMULATIVE，diffCumulativeHist 的差分路径按表示分叉——
  // raw（v1 与 v2 raw）继续行差分；bucket 表示的后端已按 diff-then-sum 把桶内直方图
  // 差分合并完毕，二次差分会把增量再次相减，必须原样消费（histogramRows 内分派）。
  const isBucket = section.value?.representation === 'bucket'
  const rows = histogramRows(activeHist.value, isBucket ? 'bucket' : 'raw', BUCKET_COUNT)
  const xTimestamps = isBucket || rawTimestamps.length <= 1 ? rawTimestamps : rawTimestamps.slice(1)
  const xLabels = xTimestamps
  const cells: HeatmapCell[] = []
  let maxCount = 0

  for (let xIndex = 0; xIndex < rows.length; xIndex++) {
    const row = rows[xIndex]
    if (!row) continue
    for (let bucketIndex = 0; bucketIndex < BUCKET_COUNT; bucketIndex++) {
      const count = row[bucketIndex] ?? 0
      if (count > maxCount) maxCount = count
      if (count > 0) {
        const end = timestampMillis(xTimestamps[xIndex])
        const start = rawTimestamps.length > 1 ? timestampMillis(rawTimestamps[xIndex]) : end
        cells.push([xIndex, BUCKET_COUNT - 1 - bucketIndex, count, start, end])
      }
    }
  }

  return { xLabels, cells, maxCount }
})

const hasHeatmapData = computed<boolean>(() => heatmapBundle.value.maxCount > 0)

const heatmapOption = computed<EChartsOption>(() => {
  const bundle = heatmapBundle.value
  const series: HeatmapSeriesOption[] = [
    {
      name: activeMode.value === 'read' ? 'Read latency' : 'Write latency',
      type: 'heatmap',
      data: bundle.cells,
      emphasis: {
        itemStyle: {
          borderColor: '#249eff',
          borderWidth: 1,
        },
      },
    },
  ]
  return {
    tooltip: {
      position: 'top',
      confine: true,
      formatter: (params: unknown): string => {
        const rawValue = typeof params === 'object' && params && 'value' in params ? params.value : undefined
        const value = Array.isArray(rawValue) ? rawValue : []
        const xIndex = typeof value[0] === 'number' ? value[0] : 0
        const yIndex = typeof value[1] === 'number' ? value[1] : 0
        const count = typeof value[2] === 'number' ? value[2] : 0
        return [
          `Time: ${formatTime(bundle.xLabels[xIndex], 'full')}`,
          `Latency: ${reversedBucketLabels[yIndex] ?? '-'}`,
          `Count: ${formatChartTooltipValue(count)}`,
        ].join('<br/>')
      },
    },
    grid: {
      left: '8%',
      right: 92,
      top: 18,
      bottom: 48,
      containLabel: true,
    },
    xAxis: {
      type: 'category',
      data: bundle.xLabels,
      axisLabel: { interval: 'auto', fontSize: 10 },
      splitArea: { show: false },
    },
    yAxis: {
      type: 'category',
      data: reversedBucketLabels,
      inverse: true,
      axisLabel: { fontSize: 10 },
      splitArea: { show: false },
    },
    visualMap: {
      type: 'piecewise',
      orient: 'vertical',
      right: 12,
      top: 'middle',
      itemGap: 4,
      pieces: buildLatencyPieces(bundle.maxCount),
    },
    series,
  }
})
</script>

<style scoped>
/* ---- 容器:工具栏 + 自适应热力图 ---- */
.latency-heatmap-panel {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-sm);
  width: 100%;
  height: 100%;
  min-height: 0;
}

.heatmap-toolbar {
  display: flex;
  justify-content: flex-end;
  flex-shrink: 0;
}

.heatmap-chart {
  flex: 1;
  min-height: 0;
  overflow-x: auto;
}

.heatmap-chart :deep(.echarts-line-container) {
  min-width: 480px;
}

.heatmap-empty {
  display: flex;
  align-items: center;
  justify-content: center;
  flex: 1;
  min-height: 0;
  color: var(--text-color-secondary);
}
</style>
