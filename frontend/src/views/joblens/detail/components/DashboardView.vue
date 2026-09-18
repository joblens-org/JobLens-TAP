<template>
  <!--
    DashboardView - 配置驱动的监控看板视图(单 tab)
    由父组件传入该 tab 的 panels,通过 GridStackPanel 布局 + GenericPanel 渲染每个面板。
    父组件传入解析后的 monitorData (chartData),GenericPanel 从中按 panel.metric.output 取数据段。
    W3 重构:props 从 config:DashboardConfig(v1 整体)改为 panels:PanelConfig[](单 tab),
    供 index.vue 的 el-tabs 在每个 el-tab-pane 内渲染对应 tab 的看板。
  -->
  <GridStackPanel v-if="visited" class="readonly-dashboard" :panels="configPanels" :editable="false">
    <template
      v-for="panel in configPanels"
      :key="panel.id"
      #[`panel-${panel.id}`]
    >
      <EntityPanel :panel="panel" :output="visibleData[panel.metric.output]" :error="chartErrors[panel.metric.output]" :loading="loading" />
    </template>
  </GridStackPanel>
</template>

<script setup lang="ts">
import { computed, shallowRef, ref, watch } from 'vue'
import GridStackPanel from '@/components/GridStackPanel.vue'
import EntityPanel from './EntityPanel.vue'
import type { DetailOutput } from '@/domain/detailEntities'
import type { PanelConfig } from '@/api/joblens'

// ---- Props 定义 ----
const props = defineProps<{
  /** 父组件传入的 job_monitor_data 解析结果 (各 job_* 键的数据段) */
  monitorData: Record<string, DetailOutput>
  /** 当前 tab 的面板列表(v2 结构下由 index.vue 从 tab.panels 传入) */
  panels: PanelConfig[]
  active: boolean
  /** 面板级错误态(output → 失败原因)，失败图不再静默空态 */
  chartErrors: Record<string, string>
  /** 流式请求进行中：仅用于无数据面板显示首屏骨架，有数据的刷新保持旧图 */
  loading: boolean
}>()
const visited = ref(props.active)
const visibleData = shallowRef<Record<string, DetailOutput>>({})
watch(() => [props.active, ...props.panels.map(panel => props.monitorData[panel.metric.output])], () => {
  if (!props.active) return
  visited.value = true
  visibleData.value = Object.fromEntries(props.panels.map(panel => [panel.metric.output, props.monitorData[panel.metric.output]]))
}, { immediate: true })

// ---- 类型适配 ----
// GridStackPanel 的 PanelConfig.type 是 string,api 层是联合类型 'line'|'stat'|'table'|'text'|'gpu'|'fileio'
// 两者结构兼容,直接透传即可;computed 包一层以消除 TS 严格模式下的字面量类型差异
const configPanels = computed(() => props.panels)
</script>

<style scoped>
@media (max-width: 768px) {
  .readonly-dashboard {
    display: flex;
    flex-direction: column;
    height: auto !important;
  }

  .readonly-dashboard :deep(.grid-stack-item) {
    position: relative !important;
    inset: auto !important;
    width: 100% !important;
    transform: none !important;
  }
}
</style>
