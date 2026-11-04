<template>
  <!--
    OverviewPanelHost - 总览页面板分发宿主（方案 v4.1 Task 8；task-5 语义容器化）
    所有面板统一经 ChartCard 呈现：可见语义标题 + pending 骨架（loading 且数据未到位）
    + 真实无样本空态（'暂无数据'，不渲染 0..1 假空坐标）+ 内容分发。失败告警由页面级
    tsError/snapshotError 警告条承载（非致命语义），面板内不重复错误文案。
  -->
  <ChartCard
    :title="panel.title"
    :loading="pending"
    :is-empty="empty"
    :empty-text="emptyText"
  >
    <component
      v-if="component && boundProps"
      :is="component"
      v-bind="boundProps"
    />
  </ChartCard>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import ChartCard from '@/components/ChartCard.vue'
import type { PanelConfig } from '@/api/joblens'

import { isOverviewPanelEmpty, isOverviewPanelPending, resolveOverviewPanelProps, type OverviewDataContext } from './panelDispatch'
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
// 未知 type（detail 专用面板）同样走空态容器，文案区分"不支持"与"无样本"
const empty = computed(() => {
  if (!component.value) return true
  return isOverviewPanelEmpty(props.panel, props.data)
})
const emptyText = computed(() => (component.value ? '暂无数据' : '不支持的面板类型'))
</script>
