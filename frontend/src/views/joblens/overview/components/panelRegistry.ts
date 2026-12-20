/**
 * panelRegistry - 总览页面板 type → 渲染组件注册表（方案 v4.1 Task 8）。
 *
 * 与 detail 页 panelRegistry 平行：line/stat/text 复用 detail 的子面板
 * （props 契约一致：{panel, sectionData}），distribution/jobtype/jobs 为
 * 总览页专用组件。数据 props 的产出规则在 panelDispatch.ts（纯函数，可单测）。
 */
import type { Component } from 'vue'

import LinePanel from '@/views/joblens/detail/components/panels/LinePanel.vue'
import StatPanel from '@/views/joblens/detail/components/panels/StatPanel.vue'
import TextPanel from '@/views/joblens/detail/components/panels/TextPanel.vue'

import DistributionPanel from './DistributionPanel.vue'
import JobTypeCards from './JobTypeCards.vue'
import JobsTablePanel from './JobsTablePanel.vue'

/** type → 渲染组件的注册表（键集合与 panelDispatch.OVERVIEW_PANEL_TYPES 一致） */
export const overviewPanelRegistry: Record<string, Component> = {
  line: LinePanel,
  stat: StatPanel,
  text: TextPanel,
  distribution: DistributionPanel,
  jobtype: JobTypeCards,
  jobs: JobsTablePanel,
}
