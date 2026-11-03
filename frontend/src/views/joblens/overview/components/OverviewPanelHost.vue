<template>
  <!--
    OverviewPanelHost - 总览页面板分发宿主（方案 v4.1 Task 8）
    按 panel.type 从 overviewPanelRegistry 取组件，数据 props 由 panelDispatch
    按面板域解析（ts 面板 {panel, sectionData}；distribution/jobtype {data}；
    jobs {rows}）。loading 且数据域未到位时渲染 .overview-empty 骨架，
    避免首屏闪现"暂无数据"；未知 type（detail 专用面板）渲染不支持占位。
  -->
  <div v-if="pending" class="overview-empty" />
  <component
    v-else-if="component && boundProps"
    :is="component"
    v-bind="boundProps"
  />
  <div v-else class="overview-empty">
    <span class="overview-empty-label">不支持的面板类型</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { PanelConfig } from '@/api/joblens'

import { isOverviewPanelPending, resolveOverviewPanelProps, type OverviewDataContext } from './panelDispatch'
import { overviewPanelRegistry } from './panelRegistry'
import './overviewPanel.css'

const props = withDefaults(defineProps<{
  panel: PanelConfig
  data: OverviewDataContext
  loading?: boolean
}>(), {
  loading: false,
})

const component = computed(() => overviewPanelRegistry[props.panel.type])
const boundProps = computed(() => resolveOverviewPanelProps(props.panel, props.data))
const pending = computed(() => isOverviewPanelPending(props.panel, props.data, props.loading))
</script>
