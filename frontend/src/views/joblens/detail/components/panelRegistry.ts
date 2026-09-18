/**
 * panelRegistry - 面板类型 → 渲染组件注册表
 *
 * GenericPanel 根据 panel.type 从此注册表查找对应组件，
 * 将 data[panel.metric.output] 传入子组件进行渲染。
 */

import type { Component } from 'vue'
import LinePanel from './panels/LinePanel.vue'
import StatPanel from './panels/StatPanel.vue'
import TablePanel from './panels/TablePanel.vue'
import TextPanel from './panels/TextPanel.vue'
import GpuPanel from './panels/GpuPanel.vue'
import FileIoTreePanel from './panels/FileIoTreePanel.vue'
import LatencyHeatmapPanel from './panels/LatencyHeatmapPanel.vue'
import FsMetaPanel from './panels/FsMetaPanel.vue'

/** type → 渲染组件的注册表 */
export const panelRegistry: Record<string, Component> = {
  line: LinePanel,
  stat: StatPanel,
  table: TablePanel,
  text: TextPanel,
  gpu: GpuPanel,
  fileio: FileIoTreePanel,
  ioheat: LatencyHeatmapPanel,
  fsmeta: FsMetaPanel,
}
