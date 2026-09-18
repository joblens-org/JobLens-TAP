<template>
  <!--
    GenericPanel - 配置驱动渲染面板
    根据 panel.type 查 panelRegistry 获取对应子组件，
    将 data[panel.metric.output] 作为 sectionData 传入。
    外层用 ChartCard 包裹提供标题和空态。
  -->
  <ChartCard :title="panel.title" :loading="loading && isEmpty" :is-empty="isEmpty" :empty-text="error || emptyText" :mode-badge="modeBadge">
    <component
      v-if="!isEmpty"
      :is="renderComponent"
      :panel="panel"
      :section-data="sectionData"
    />
  </ChartCard>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { Component } from 'vue'
import ChartCard from '@/components/ChartCard.vue'
import { panelRegistry } from './panelRegistry'
import { modeBadgeText } from '@/domain/representation'
import type { PanelConfig } from '@/api/joblens'

// ---- 监控数据段类型（对应后端 job_* 键的值）----
interface MonitorSectionData {
  timestamp: number[]
  value: number[] | Record<string, unknown>
  summary?: Record<string, unknown>
  [key: string]: unknown
}

// ---- Props 定义 ----
const props = defineProps<{
  panel: PanelConfig
  data: Record<string, unknown>
  /** 面板级错误态：该 output 最近一轮请求失败原因；有数据时仍优先渲染数据 */
  error?: string
  /** 流式请求进行中：与 isEmpty 组合后仅首屏空面板显示骨架 */
  loading?: boolean
}>()

// ---- 从注册表查找对应组件 ----
const renderComponent = computed<Component | undefined>(() => {
  return panelRegistry[props.panel.type]
})

// ---- 从 data 中取出 panel.metric.output 对应的数据段 ----
const sectionData = computed<MonitorSectionData | undefined>(() => {
  const outputKey = props.panel.metric?.output
  if (!outputKey) return undefined
  return props.data[outputKey] as MonitorSectionData | undefined
})

// ---- 图卡右上角表示徽标：RAW / BUCKET(宽度)（EntityPanel 投影注入的 v2 resolution 字段） ----
const modeBadge = computed<string>(() => modeBadgeText(sectionData.value))

// ---- 空态判断 ----
const isEmpty = computed<boolean>(() => {
  // 类型不支持
  if (!renderComponent.value) return true
  // metric.output 不在 data 中或数据为空
  const section = sectionData.value
  if (!section) return true

  // GPU 面板:按 summary 形态判断空态
  // 严格按 panel.type 分支,避免 timeseries 数据误判 gpu 空态导致渲染空图
  if (props.panel.type === 'gpu') {
    const summary = section.summary
    if (!summary || typeof summary !== 'object') return true
    const arrays = Object.values(summary).filter((v): v is number[] => Array.isArray(v))
    // 无任何数组字段,或所有数组均为空 → 空态
    if (arrays.length === 0) return true
    return arrays.every((arr) => arr.length === 0)
  }

  // File IO 树面板:优先按新契约 value.fileIO 判断,兼容旧 paths/fileIO 形态
  // value 实际为嵌套对象(含 paths/fileIO 等),用宽类型访问避免联合类型报错
  if (props.panel.type === 'fileio') {
    const val = section.value as Record<string, unknown> | undefined
    if (!val || typeof val !== 'object') return true
    const paths = Array.isArray(val.paths) ? val.paths[0] : undefined
    const fileIO = val.fileIO
    const hasPaths = Array.isArray(paths) && paths.length > 0
    const hasFileIO = fileIO && typeof fileIO === 'object' && Object.keys(fileIO).length > 0
    return !hasPaths && !hasFileIO
  }

  if (props.panel.type === 'ioheat') {
    const val = section.value as Record<string, unknown> | undefined
    if (!val || typeof val !== 'object') return true
    const readHist = val.read_hist
    const writeHist = val.write_hist
    return !hasNonEmptyMatrix(readHist) && !hasNonEmptyMatrix(writeHist)
  }

  if (props.panel.type === 'fsmeta') {
    const val = section.value as Record<string, unknown> | undefined
    if (!val || typeof val !== 'object') return true
    return val.ops === undefined && val.ops_rate === undefined
  }

  // 常规形态:value 为空数组或空对象 → 空态
  const val = section.value
  if (Array.isArray(val) && val.length === 0) return true
  if (val && typeof val === 'object' && Object.keys(val).length === 0) return true

  // 既无 summary 也无 value → 空态
  if (val === undefined) return true

  return false
})

// ---- 空态文案 ----
const emptyText = computed<string>(() => {
  if (!renderComponent.value) return 'Unsupported chart type'
  if (props.panel.type === 'fileio' && (sectionData.value?.timestamp.length ?? 0) > 0) {
    return 'Job-level IO totals are available, but per-file details could not be resolved. File-level attribution only covers files still open by running processes at sampling time, so IO from short-lived processes or non-regular files (pipes, sockets, FUSE) is not attributed.'
  }
  return 'No data'
})

function hasNonEmptyMatrix(value: unknown): boolean {
  return Array.isArray(value) && value.some(row => Array.isArray(row) && row.length > 0)
}
</script>
