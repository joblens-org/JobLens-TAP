<template>
  <!--
    GpuPanel - GPU 监控子面板(配置驱动)
    复用 GpuMonitor.vue 的 option 构建逻辑,渲染 summary 的 4 个折线图 + devices 设备表。
    输入 sectionData = { timestamp: number[], summary: {...}, devices: {...} }
    数据路径由 GenericPanel 从 data[panel.metric.output] 取出传入,即后端 job_gpu 输出。
  -->
  <div class="gpu-panel">
    <!-- 4 图 2x2 网格,每个图自适应格子尺寸 -->
    <div class="charts-grid">
      <div class="chart-cell">
        <div class="chart-cell-title">Average GPU Utilization (%)</div>
        <EchartsLine :option="gpuUtilOption" height="100%" />
      </div>
      <div class="chart-cell">
        <div class="chart-cell-title">Average SM Utilization (%)</div>
        <EchartsLine :option="smUtilOption" height="100%" />
      </div>
      <div class="chart-cell">
        <div class="chart-cell-title">Average Memory Bandwidth Utilization (%)</div>
        <EchartsLine :option="memBwUtilOption" height="100%" />
      </div>
      <div class="chart-cell">
        <div class="chart-cell-title">GPU Memory Usage ({{ memUnit }})</div>
        <EchartsLine :option="memUsedOption" height="100%" />
      </div>
    </div>

    <!-- 设备列表(GpuPanel 内部渲染,避免 TablePanel 复杂化) -->
    <div v-if="deviceRows.length > 0" class="devices-section">
      <div class="chart-cell-title">GPU Devices</div>
      <el-table :data="deviceRows" border style="width: 100%" size="small">
        <el-table-column prop="index" label="GPU Index" min-width="100" />
        <el-table-column prop="gpu_name" label="Model" min-width="200" />
        <el-table-column prop="mem_total" label="Memory Total" min-width="120" />
        <el-table-column prop="process_type" label="Type" min-width="100" />
      </el-table>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { EChartsOption } from 'echarts'
import EchartsLine from '@/components/EchartsLine.vue'
import { ElTable, ElTableColumn } from 'element-plus'
import type { PanelConfig } from '@/api/joblens'
import {
  scaleDownByPower,
  formatBytes,
  maxLog1024,
  formatChartTooltipValue,
} from '@/utils/format'
import { buildPanelLineSeries, isPairedBand, seriesValues, splitPairedBand, type PairedBand } from '@/domain/representation'

// ---- Props 定义(与 LinePanel 一致契约)----
const props = defineProps<{
  panel: PanelConfig
  sectionData: unknown
}>()

// ---- GPU 数据段类型(后端 gpu_summary transform 输出)----
// v2 bucket 表示：summary 标量为成对 band；devices 为桶内最后样本快照（数组容忍 null 缺桶）。
// v2 raw 表示（2026-11 起）：标量走 raw 车道的 min/max 实体，经 EntityPanel 投影成
// payload.value 的成对 band 叶子；payload.summary 只剩静态量，payload.devices 仍是
// 稀疏树明细。两种形态都从下面的统一入口读取。
interface GpuMetricLeaves {
  avg_gpu_util: number[] | PairedBand
  avg_sm_util: number[] | PairedBand
  avg_mem_bw_util: number[] | PairedBand
  avg_gpu_mem_bw_util: number[] | PairedBand
  total_mem_used_bytes: number[] | PairedBand
}

interface GpuSectionData {
  timestamp: (string | number)[]
  summary?: Partial<GpuMetricLeaves>
  value?: Partial<GpuMetricLeaves>
  devices?: Record<string, {
    gpu_name: string | null
    gpu_mem_total_bytes: number | null
    process_type: string | null
    gpu_util: (number | null)[]
    sm_util: (number | null)[]
    mem_bw_util: (number | null)[]
    mem_used_bytes: (number | null)[]
    gpu_mem_bw_util: (number | null)[]
  }>
}

/** 容器里是否已有非空序列（排除 timestamp 轴本身），用于在 value / summary 间择源。 */
function hasSeries(source: unknown): boolean {
  return !!source && typeof source === 'object' && Object.entries(source).some(
    ([key, value]) => key !== 'timestamp' && Array.isArray(value) && value.length > 0,
  )
}

// ---- 数据提取 ----

/** 时间戳数组 */
const timestamp = computed<(string | number)[]>(() => {
  const section = props.sectionData as GpuSectionData | undefined
  return section?.timestamp ?? []
})

/** 指标序列：raw 的 band 叶子在 value 下（min/max 实体投影），bucket/旧形态在 summary 下。 */
const summaryData = computed<Partial<GpuMetricLeaves> | undefined>(() => {
  const section = props.sectionData as GpuSectionData | undefined
  if (!section) return undefined
  if (hasSeries(section.value)) return section.value
  return section.summary
})

// ---- 工具函数(复用自 GpuMonitor.vue)----

type PanelYAxis = NonNullable<EChartsOption['yAxis']>

/** 构建百分比 y 轴配置(0-100) */
function buildPercentYAxis(): PanelYAxis {
  return {
    type: 'value',
    min: 0,
    max: 100,
    axisLine: { lineStyle: { color: '#666666' } },
    axisTick: { show: true },
    splitLine: { lineStyle: { color: '#f0f0f0' } },
  }
}

/** 构建数值 y 轴配置(显存等绝对值) */
function buildValueYAxis(): PanelYAxis {
  return {
    type: 'value',
    min: 0,
    axisLine: { lineStyle: { color: '#666666' } },
    axisTick: { show: true },
    splitLine: { lineStyle: { color: '#f0f0f0' } },
  }
}

/**
 * 构建 summary 单指标图配置（面板×表示矩阵）：
 * - bucket 表示（成对 band 叶子）→ min/max 双边界 + 范围填充（复用 buildPanelLineSeries）；
 * - raw 表示 → 复用 GpuMonitor.vue 的单序列渐变面积线（保持现状形状）。
 */
function buildSingleSeriesOption(
  leaf: number[] | PairedBand,
  seriesName: string,
  yAxis: PanelYAxis,
  scalePower = 0,
): EChartsOption {
  const xAxisData = timestamp.value
  if (isPairedBand(leaf)) {
    const { min, max } = splitPairedBand(leaf)
    const { series, legendData } = buildPanelLineSeries(
      [{
        name: seriesName,
        key: seriesName,
        values: scaleDownByPower(max, scalePower),
        band: scaleDownByPower(min, scalePower),
        negative: false,
      }],
      { outputId: `gpu:${seriesName}` },
    )
    return {
      tooltip: {
        trigger: 'axis',
        formatter: (params: unknown) => {
          const arr = Array.isArray(params) ? params : [params]
          const first = arr[0]
          const xLabel = first && typeof first === 'object' && 'name' in first ? String((first as Record<string, unknown>).name ?? '') : ''
          const lines = arr.map(item => {
            if (!item || typeof item !== 'object') return ''
            const record = item as Record<string, unknown>
            return `${String(record.seriesName ?? '')}: ${formatChartTooltipValue(record.value)}`
          })
          return [xLabel, ...lines].join('<br/>')
        },
      },
      legend: { data: legendData, bottom: 0 },
      grid: { left: '3%', right: '4%', bottom: '12%', top: '8%', containLabel: true },
      xAxis: {
        type: 'category',
        data: xAxisData,
        boundaryGap: false,
        axisLabel: { rotate: xAxisData.length > 10 ? 45 : 0, fontSize: 10 },
      },
      yAxis,
      series,
    }
  }
  const dataValues = scaleDownByPower(leaf, scalePower)
  const cleanData = dataValues.map((v: number | null) => (v === null ? 0 : v))
  const dataLength = cleanData.length

  return {
    tooltip: {
      trigger: 'axis',
      formatter: (params: unknown) => {
        const arr = Array.isArray(params) ? params : [params]
        const first = arr[0]
        const xLabel = first && typeof first === 'object' && 'name' in first ? String((first as Record<string, unknown>).name ?? '') : ''
        const lines = arr.map(item => {
          if (!item || typeof item !== 'object') return ''
          const record = item as Record<string, unknown>
          return `${String(record.seriesName ?? '')}: ${formatChartTooltipValue(record.value)}`
        })
        return [xLabel, ...lines].join('<br/>')
      },
    },
    legend: { data: [seriesName], bottom: 0 },
    grid: {
      left: '3%',
      right: '4%',
      bottom: '12%',
      top: '8%',
      containLabel: true,
    },
    xAxis: {
      type: 'category',
      data: xAxisData,
      boundaryGap: false,
      axisLabel: {
        rotate: dataLength > 10 ? 45 : 0,
        fontSize: 10,
      },
    },
    yAxis,
    series: [
      {
        name: seriesName,
        type: 'line',
        data: cleanData,
        smooth: true,
        showSymbol: false,
        lineStyle: { width: 2 },
        areaStyle: {
          color: {
            type: 'linear',
            x: 0, y: 0, x2: 0, y2: 1,
            colorStops: [
              { offset: 0, color: 'rgba(64, 158, 255, 0.3)' },
              { offset: 1, color: 'rgba(64, 158, 255, 0.02)' },
            ],
          },
        },
      },
    ],
  }
}

// ---- 各图表 ECharts 配置(复用 GpuMonitor.vue 逻辑)----

/** GPU 利用率图表配置 */
const gpuUtilOption = computed<EChartsOption>(() => {
  return buildSingleSeriesOption(summaryData.value?.avg_gpu_util ?? [], 'Average GPU Utilization', buildPercentYAxis())
})

/** SM 利用率图表配置 */
const smUtilOption = computed<EChartsOption>(() => {
  return buildSingleSeriesOption(summaryData.value?.avg_sm_util ?? [], 'Average SM Utilization', buildPercentYAxis())
})

/** 显存带宽利用率图表配置 */
const memBwUtilOption = computed<EChartsOption>(() => {
  return buildSingleSeriesOption(summaryData.value?.avg_mem_bw_util ?? [], 'Average Memory Bandwidth Utilization', buildPercentYAxis())
})

/** 显存使用量缩放级别(用于单位显示和数据缩放) */
const memLogCount = computed<number>(() => {
  const leaf: number[] | PairedBand = summaryData.value?.total_mem_used_bytes ?? []
  return maxLog1024(seriesValues(leaf).filter((v): v is number => v !== null))
})

/** 显存单位 */
const memUnit = computed<string>(() => formatBytes(memLogCount.value))

/** 显存使用量图表配置(按缩放级别归一化;band 叶子经 split 双边界同缩放) */
const memUsedOption = computed<EChartsOption>(() => {
  const leaf: number[] | PairedBand = summaryData.value?.total_mem_used_bytes ?? []
  return buildSingleSeriesOption(leaf, 'GPU Memory Usage', buildValueYAxis(), memLogCount.value)
})

// ---- 设备列表(GpuMonitor.vue 的 devices 展示简化)----

const deviceRows = computed<Array<{
  index: string
  gpu_name: string
  mem_total: string
  process_type: string
}>>(() => {
  const section = props.sectionData as GpuSectionData | undefined
  const devices = section?.devices
  if (!devices) return []
  return Object.keys(devices).map((key) => {
    const dev = devices[key]
    const totalBytes = dev.gpu_mem_total_bytes ?? 0
    const log = maxLog1024([totalBytes])
    const memTotal = (totalBytes / 1024 ** log).toFixed(1) + ' ' + formatBytes(log)
    return {
      index: key,
      gpu_name: dev.gpu_name ?? '-',
      mem_total: memTotal,
      process_type: dev.process_type ?? '-',
    }
  })
})
</script>

<style scoped>
/* ---- 容器:纵向排列,内容溢出滚动 ---- */
.gpu-panel {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-md, 16px);
  width: 100%;
  height: 100%;
  overflow-y: auto;
}

/* ---- 4 图 2x2 网格 ----
   用 1fr 让图表均分格子尺寸,而非固定行高 */
.charts-grid {
  display: grid;
  grid-template-columns: repeat(2, 1fr);
  grid-template-rows: repeat(2, 1fr);
  gap: var(--spacing-md, 16px);
  width: 100%;
  flex: 1;
  min-height: 480px;
  box-sizing: border-box;
}

/* ---- 单个图单元格 ----
   flex 列布局,图表容器 flex:1 填满剩余高度 */
.chart-cell {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-xs, 4px);
  min-width: 0;
  min-height: 220px;
}

.chart-cell-title {
  font-size: var(--font-size-md, 14px);
  font-weight: 600;
  color: var(--primary-color, #249eff);
  flex-shrink: 0;
}

/* ---- 设备列表区 ---- */
.devices-section {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-xs, 8px);
  flex-shrink: 0;
}

/* ---- 响应式:窄屏单列 ---- */
@media (max-width: 768px) {
  .charts-grid {
    grid-template-columns: 1fr;
  }
}
</style>
