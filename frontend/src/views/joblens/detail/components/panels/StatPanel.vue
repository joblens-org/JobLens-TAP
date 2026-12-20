<template>
  <!--
    StatPanel - 单值统计子面板
    显示 value 数组最后一项 + 可选单位（panel.options?.unit）
-->
  <div class="stat-panel">
    <span class="stat-value">{{ displayValue }}</span>
    <span v-if="unit" class="stat-unit">{{ unit }}</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { PanelConfig } from '@/api/joblens'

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

// ---- 可选单位（panel.options?.unit，默认不显示）----
const unit = computed<string>(() => {
  const u = props.panel.options?.unit
  return typeof u === 'string' ? u : ''
})

// ---- 取 value 数组最后一项 ----
const displayValue = computed<string>(() => {
  const section = props.sectionData as MonitorSectionData | undefined
  const value = section?.value

  let last: number | undefined

  if (Array.isArray(value)) {
    last = value.length > 0 ? value[value.length - 1] : undefined
  } else if (value && typeof value === 'object') {
    // value 为对象时，取第一个键的数组最后一项
    const firstKey = Object.keys(value)[0]
    if (firstKey) {
      const arr = (value as Record<string, number[]>)[firstKey]
      last = arr && arr.length > 0 ? arr[arr.length - 1] : undefined
    }
  }

  if (last === undefined || last === null || isNaN(last)) return '-'
  return last.toFixed(2)
})
</script>

<style scoped>
.stat-panel {
  display: flex;
  align-items: baseline;
  gap: var(--spacing-xs);
  height: 100%;
  justify-content: center;
  align-items: center;
}

.stat-value {
  font-size: 2rem;
  font-weight: 700;
  color: var(--primary-color);
}

.stat-unit {
  font-size: var(--font-size-md);
  color: var(--text-color-secondary);
}
</style>
