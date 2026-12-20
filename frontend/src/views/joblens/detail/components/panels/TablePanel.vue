<template>
  <!--
    TablePanel - 表格子面板
    value 为数组 → 时间戳 + 值两列
    value 为对象 → 时间戳 + 各键多列
-->
  <el-auto-resizer>
    <template #default="{ height, width }">
      <el-table-v2 :data="tableData" :columns="columns" :height="height" :width="width" :fixed="true" row-key="time" />
    </template>
  </el-auto-resizer>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { PanelConfig } from '@/api/joblens'
import { formatTime, formatChartTooltipValue, maxLog1024 } from '@/utils/format'
import { ioSeriesKeys, metricUnitSuffix, resolveIoView } from '@/domain/ioPanels'

// ---- Props 定义 ----
const props = defineProps<{
  panel: PanelConfig
  sectionData: any
}>()

// ---- 监控数据段类型 ----
interface MonitorSectionData {
  timestamp: number[]
  value: number[] | Record<string, number[]>
  [key: string]: any
}

// ---- 值列名列表(与 LinePanel 一致:仅渲染值为 number[] 的键)----
const valueColumns = computed<string[]>(() => {
  const section = props.sectionData as MonitorSectionData | undefined
  const value = section?.value

  if (Array.isArray(value)) {
    return ['value']
  }
  if (value && typeof value === 'object') {
    // 过滤非时序键:job_io.value 含 paths(嵌套数组)/fileIO(嵌套对象)等
    return ioSeriesKeys(Object.keys(value).filter(k => {
      const arr = (value as Record<string, unknown>)[k]
      return Array.isArray(arr) && arr.length === section.timestamp.length && arr.every(v => typeof v === 'number' || v === null)
    }), props.panel)
  }
  return []
})

function columnLabel(key: string): string {
  if (key === 'read_bytes_total') return 'Read Total'
  if (key === 'write_bytes_total') return 'Write Total'
  return key
}
const columns = computed(() => [
  { key: 'time', dataKey: 'time', title: 'Time', width: 210, flexShrink: 0 },
  ...valueColumns.value.map(key => ({ key, dataKey: key, title: columnLabel(key), width: 140 })),
])

function formatCell(value: number | null | undefined): string | number {
  if (value == null) return '-'
  const unit = resolveIoView(props.panel)?.unit ?? props.panel.options?.unit
  if (unit === 'bytes' || unit === 'bytes_per_sec') {
    const power = maxLog1024([value])
    return `${formatChartTooltipValue(value / 1024 ** power)} ${metricUnitSuffix(unit, power)}`
  }
  return value
}

// ---- 表格行数据 ----
const tableData = computed<Record<string, string | number>[]>(() => {
  const section = props.sectionData as MonitorSectionData | undefined
  const timestamps = section?.timestamp ?? []
  const value = section?.value

  if (timestamps.length === 0) return []

  if (Array.isArray(value)) {
    // 时间戳 + 值两列
    return timestamps.map((ts, i) => ({
      time: formatTime(ts, 'full'),
      value: value[i] ?? '-',
    }))
  }

  if (value && typeof value === 'object') {
    // 时间戳 + 各键多列(仅 number[] 键,与 valueColumns 一致)
    const keys = valueColumns.value
    return timestamps.map((ts, i) => {
      const row: Record<string, string | number> = {
        time: formatTime(ts, 'full'),
      }
      for (const key of keys) {
        const arr = (value as Record<string, number[]>)[key] ?? []
        row[key] = formatCell(arr[i])
      }
      return row
    })
  }

  return []
})
</script>

<style scoped>
:deep(.el-table) {
  font-size: var(--font-size-sm);
}
</style>
