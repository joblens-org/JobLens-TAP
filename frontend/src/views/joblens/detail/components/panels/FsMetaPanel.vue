<template>
  <!--
    FsMetaPanel - 文件系统元数据操作监控面板。
    上半区按操作类型绘制 calls_rate Top 8 折线，下半区展示最新快照排行表。
  -->
  <div class="fs-meta-panel">
    <div v-if="hasOpsData" class="meta-chart-section"><EchartsLine :option="chartOption" height="100%" /></div>

    <div v-if="hasOpsData" class="meta-table-section">
      <div class="summary-row">
        <div class="summary-card"><span class="summary-label">Total Ops</span><span class="summary-value">{{ latestOpsTotal }}</span></div>
        <div class="summary-card"><span class="summary-label">Total Rate</span><span class="summary-value">{{ latestOpsRate }}</span></div>
        <div class="summary-card">
          <span class="summary-label">Errors</span>
          <span class="summary-value" :class="{ danger: latestErrorTotal > 0 }">
            {{ latestErrorTotalText }}
          </span>
        </div>
      </div>

      <div class="meta-table-scroll">
        <el-table :data="tableRows" height="100%" border size="small" style="width: 100%">
          <el-table-column label="Operation" min-width="120">
            <template #default="scope"><span class="op-cell"><span class="op-dot" :style="{ backgroundColor: scope.row.color }" />{{ scope.row.name }}</span></template>
          </el-table-column>
          <el-table-column prop="callsText" label="Calls" min-width="110" align="right" />
          <el-table-column prop="rateText" label="Rate" min-width="110" align="right" />
          <el-table-column label="Errors" min-width="100" align="right">
            <template #default="scope">
              <el-tooltip v-if="scope.row.errors > 0" :content="`last_errno: ${scope.row.lastErrno}`" placement="top"><span class="error-value">{{ scope.row.errorsText }}</span></el-tooltip>
              <span v-else>{{ scope.row.errorsText }}</span>
            </template>
          </el-table-column>
          <el-table-column prop="avgLatencyText" label="Avg Latency" min-width="120" align="right" />
          <el-table-column prop="maxLatencyText" label="Max Latency" min-width="120" align="right" />
        </el-table>
      </div>
    </div>

    <div v-else class="meta-empty"><el-empty description="No filesystem metadata operation data" /></div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { EChartsOption } from 'echarts'
import { ElEmpty, ElTable, ElTableColumn, ElTooltip } from 'element-plus'
import EchartsLine from '@/components/EchartsLine.vue'
import type { PanelConfig } from '@/api/joblens'
import { CHART_DEFAULT_COLORS } from '@/utils/constants'
import { formatChartTooltipValue } from '@/utils/format'
import { buildPanelLineSeries, isPairedBand, latestSnapshot, seriesValues, splitPairedBand, type PanelSeriesLeaf, type PairedBand } from '@/domain/representation'

// ---- Props 定义(与 LinePanel 一致契约)----
const props = defineProps<{
  panel: PanelConfig
  sectionData: unknown
}>()

// ---- 类型定义 ----
/** v2 bucket：速率标量为成对 band；快照计数/时延为容忍 null 缺桶的最后样本数组。 */
type FsMetaLeaf = readonly (number | null)[] | PairedBand

interface FsMetaOpSeries {
  readonly calls: FsMetaLeaf
  readonly calls_rate: FsMetaLeaf
  readonly errors: FsMetaLeaf
  readonly last_errno: FsMetaLeaf
  readonly avg_latency_us: FsMetaLeaf
  readonly max_latency_us: FsMetaLeaf
}

interface FsMetaSectionData {
  readonly timestamp: string[]
  readonly value: {
    readonly ops_rate: FsMetaLeaf
    readonly ops_total: FsMetaLeaf
    readonly ops: Record<string, FsMetaOpSeries>
  }
}

interface MetaTableRow {
  readonly name: string
  readonly color: string
  readonly callsText: string
  readonly rateText: string
  readonly errors: number
  readonly errorsText: string
  readonly lastErrno: number
  readonly avgLatencyText: string
  readonly maxLatencyText: string
}

interface RankedOp {
  readonly name: string
  readonly data: FsMetaOpSeries
  readonly latestRate: number
}

const TOP_SERIES_LIMIT = 8
const TOTAL_LINE_COLOR = '#909399'

const section = computed<FsMetaSectionData | undefined>(() => {
  return props.sectionData as FsMetaSectionData | undefined
})

const opEntries = computed<RankedOp[]>(() => {
  const ops = section.value?.value?.ops ?? {}
  return Object.keys(ops)
    .map(name => {
      const data = ops[name]
      const latestRate = latestSnapshot(seriesValues(data?.calls_rate)) ?? 0
      return data ? { name, data, latestRate } : undefined
    })
    .filter((item): item is RankedOp => item !== undefined)
    .sort((left, right) => right.latestRate - left.latestRate)
})

const hasOpsData = computed<boolean>(() => opEntries.value.length > 0)

/** 快照面板读数：叶子统一走 seriesValues（raw/成对/旧平行）后取最后非 null 样本。 */
function leafSnapshot(leaf: unknown): number {
  return latestSnapshot(seriesValues(leaf)) ?? 0
}

function formatInteger(value: number): string {
  return Math.round(value).toLocaleString()
}

function formatRate(value: number): string {
  return `${value.toFixed(1)} /s`
}

function formatLatencyUs(value: number): string {
  if (value >= 1000) return `${formatChartTooltipValue(value / 1000)} ms`
  return `${formatChartTooltipValue(value)} µs`
}

function seriesColor(index: number): string {
  return CHART_DEFAULT_COLORS[index % CHART_DEFAULT_COLORS.length] ?? TOTAL_LINE_COLOR
}

const latestOpsTotal = computed<string>(() => {
  return formatInteger(latestSnapshot(seriesValues(section.value?.value?.ops_total)) ?? 0)
})

const latestOpsRate = computed<string>(() => {
  return formatRate(latestSnapshot(seriesValues(section.value?.value?.ops_rate)) ?? 0)
})

const latestErrorTotal = computed<number>(() => {
  return opEntries.value.reduce((total, item) => total + leafSnapshot(item.data.errors), 0)
})

const latestErrorTotalText = computed<string>(() => formatInteger(latestErrorTotal.value))

const topOps = computed<RankedOp[]>(() => opEntries.value.slice(0, TOP_SERIES_LIMIT))

const tableRows = computed<MetaTableRow[]>(() => {
  return opEntries.value.map((item, index) => {
    const errors = leafSnapshot(item.data.errors)
    return {
      name: item.name,
      color: seriesColor(index),
      callsText: formatInteger(leafSnapshot(item.data.calls)),
      rateText: formatRate(item.latestRate),
      errors,
      errorsText: formatInteger(errors),
      lastErrno: leafSnapshot(item.data.last_errno),
      avgLatencyText: formatLatencyUs(leafSnapshot(item.data.avg_latency_us)),
      maxLatencyText: formatLatencyUs(leafSnapshot(item.data.max_latency_us)),
    }
  })
})

const chartOption = computed<EChartsOption>(() => {
  const timestamps = section.value?.timestamp ?? []
  const xData = timestamps
  const selectedOps = topOps.value
  const otherOps = opEntries.value.slice(TOP_SERIES_LIMIT)
  // 速率叶子（raw / 成对 band）统一经 buildPanelLineSeries：band 渲染为 min/max 包络，
  // raw 保持单线；"other" 聚合与 total 线读数统一取 seriesValues 的上包络口径。
  const leaves: PanelSeriesLeaf[] = selectedOps.map(item => {
    const leaf: FsMetaLeaf = item.data.calls_rate
    if (isPairedBand(leaf)) {
      const { min, max } = splitPairedBand(leaf)
      return { name: item.name, key: `op:${item.name}`, values: max, band: min, negative: false }
    }
    return { name: item.name, key: `op:${item.name}`, values: leaf, negative: false }
  })
  const { series, legendData } = buildPanelLineSeries(leaves, { outputId: 'fsmeta:ops', smooth: true })

  if (otherOps.length > 0) {
    series.push({
      name: 'other',
      type: 'line',
      data: xData.map((_, pointIndex) => {
        return otherOps.reduce((total, item) => total + (seriesValues(item.data.calls_rate)[pointIndex] ?? 0), 0)
      }),
      smooth: true,
      showSymbol: false,
      lineStyle: { width: 2, color: seriesColor(selectedOps.length) },
    })
    legendData.push('other')
  }

  series.push({
    name: 'total',
    type: 'line',
    data: seriesValues(section.value?.value?.ops_rate),
    smooth: true,
    showSymbol: false,
    lineStyle: { width: 2, type: 'dashed', color: TOTAL_LINE_COLOR },
  })
  legendData.push('total')

  return {
    color: CHART_DEFAULT_COLORS,
    tooltip: {
      trigger: 'axis',
      formatter: (params: unknown): string => {
        const arr = Array.isArray(params) ? params : [params]
        const first = arr[0]
        const xLabel = typeof first === 'object' && first && 'name' in first ? String(first.name ?? '') : ''
        const lines = arr.map(item => {
          if (typeof item !== 'object' || !item) return '-: - /s'
          const seriesName = 'seriesName' in item ? String(item.seriesName ?? '-') : '-'
          const value = 'value' in item ? item.value : undefined
          return `${seriesName}: ${formatChartTooltipValue(value)} /s`
        })
        return [xLabel, ...lines].join('<br/>')
      },
    },
    legend: { data: legendData, bottom: 0 },
    grid: { left: '4%', right: '4%', top: 18, bottom: 48, containLabel: true },
    xAxis: { type: 'category', data: xData, axisLabel: { interval: 'auto', fontSize: 10 } },
    yAxis: {
      type: 'value',
      min: 0,
      name: 'ops/sec',
      axisLine: { show: true, lineStyle: { color: '#666666' } },
      axisTick: { show: true },
      splitLine: { show: true, lineStyle: { color: '#f0f0f0' } },
    },
    series,
  }
})
</script>

<style scoped>
/* ---- 容器:上下两块,共享面板高度 ---- */
.fs-meta-panel { display: flex; flex-direction: column; gap: var(--spacing-md); width: 100%; height: 100%; min-height: 0; }

.meta-chart-section { flex: 1 1 52%; min-height: 220px; }

.meta-table-section { display: flex; flex: 1 1 48%; flex-direction: column; gap: var(--spacing-sm); min-height: 220px; }

.summary-row { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: var(--spacing-sm); flex-shrink: 0; }

.meta-table-scroll { flex: 1; min-height: 0; }

.summary-card { display: flex; align-items: center; justify-content: space-between; gap: var(--spacing-sm); padding: var(--spacing-sm) var(--spacing-md); border: 1px solid var(--border-color-lighter); border-radius: var(--border-radius-md); background: var(--bg-color); }

.summary-label { color: var(--text-color-secondary); font-size: var(--font-size-sm); }

.summary-value { color: var(--text-color-primary); font-size: var(--font-size-md); font-weight: 700; }

.summary-value.danger, .error-value { color: var(--color-danger); font-weight: 700; }

.op-cell { display: inline-flex; align-items: center; gap: var(--spacing-xs); }

.op-dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; }

.meta-empty { display: flex; align-items: center; justify-content: center; flex: 1; min-height: 0; color: var(--text-color-secondary); }

@media (max-width: 768px) {
  .summary-row {
    grid-template-columns: 1fr;
  }
}
</style>
