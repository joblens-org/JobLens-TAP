<template>
  <!--
    OverviewPanelHost - 总览页面板分发宿主（方案 v4.1 Task 8；task-5 语义容器化；Task2 组维度）
    所有面板统一经 ChartCard 呈现：可见语义标题 + pending 骨架（loading 且数据未到位）
    + 真实无样本空态（emptyText 按数据域区分文案）+ 内容分发。失败告警由页面级
    tsError/snapshotError 警告条承载（非致命语义），面板内不重复错误文案。

    ChartCard actions（Task2，能力由面板 type/metric.output 决定，不硬编码 panel.id）：
    - 组维度分布面板：标题区提供有可访问名称的维度选择（标明源字段）；
      旧响应/未加载（无选项）不出现选择器，不伪称新维度；
    - 运行中作业面板：「在作业列表中查看」入口（空表/加载态可用，未选集群禁用），
      typed emit 交页面统一导航（宿主不持有 router）。
  -->
  <ChartCard
    :title="cardTitle"
    :loading="pending"
    :is-empty="empty"
    :empty-text="emptyText"
    :responsive-header="isGroupDimensionPanel(props.panel)"
  >
    <component
      v-if="component && boundProps"
      :is="component"
      v-bind="boundProps"
    />
    <template #actions>
      <div v-if="dimensionOptions.length > 0" class="dimension-control">
        <span class="dimension-control-label">组维度</span>
        <el-select
          class="dimension-select"
          :model-value="props.data.groupDimension"
          aria-label="组维度选择"
          @update:model-value="onDimensionSelect"
        >
          <el-option
            v-for="option in dimensionOptions"
            :key="option.value"
            :label="option.label"
            :value="option.value"
          />
        </el-select>
      </div>
      <el-button
        v-if="isJobsEntryPanel(props.panel)"
        class="jobs-entry-button"
        :disabled="!props.data.hasCluster"
        @click="emit('viewJobs')"
      >在作业列表中查看</el-button>
    </template>
  </ChartCard>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import ChartCard from '@/components/ChartCard.vue'
import type { GroupDimensionId, PanelConfig } from '@/api/joblens'

import {
  isGroupDimensionPanel,
  isJobsEntryPanel,
  isOverviewPanelEmpty,
  isOverviewPanelPending,
  overviewPanelEmptyText,
  overviewPanelTitle,
  resolveOverviewPanelProps,
  type OverviewDataContext,
} from './panelDispatch'
import { groupDimensionOptions, selectableDimensionValue } from '../groupDimensions'
import { overviewPanelRegistry } from './panelRegistry'
import './overviewPanel.css'

const props = withDefaults(defineProps<{
  panel: PanelConfig
  data: OverviewDataContext
  loading?: boolean
}>(), {
  loading: false,
})

/** typed emit：导航归页面（router 在页面层），维度选择回写页面 viewstate */
const emit = defineEmits<{
  (e: 'viewJobs'): void
  (e: 'selectDimension', dimension: GroupDimensionId): void
}>()

const component = computed(() => overviewPanelRegistry[props.panel.type])
const boundProps = computed(() => resolveOverviewPanelProps(props.panel, props.data))
const pending = computed(() => isOverviewPanelPending(props.panel, props.data, props.loading))
// 未知 type（detail 专用面板）同样走空态容器，文案区分"不支持"与"无样本"
const empty = computed(() => {
  if (!component.value) return true
  return isOverviewPanelEmpty(props.panel, props.data)
})
const emptyText = computed(() => (component.value ? overviewPanelEmptyText(props.panel, props.data) : '不支持的面板类型'))

// 组维度分布卡片：标题共用所选维度（label + 源字段；legacy 标旧版兼容）
const cardTitle = computed(() => overviewPanelTitle(props.panel, props.data))

// 维度选择器：选项来自响应 group_dimensions（label 标明源字段）；
// 旧响应/未加载为空数组 → 选择器不渲染
const dimensionOptions = computed(() =>
  isGroupDimensionPanel(props.panel) ? groupDimensionOptions(props.data.overview) : [])

function onDimensionSelect(value: unknown): void {
  // fix1 F3：事件值经真实校验后 emit（只放行当前 options 内的合法 id），不做 as 强转
  const dimension = selectableDimensionValue(value, dimensionOptions.value)
  if (dimension) emit('selectDimension', dimension)
}
</script>

<style scoped>
/* ---- 组维度选择（Task2，仅新控件局部样式）----
   可见文字标签 + aria-label 双通道；默认尺寸目标 ≥24px（el-select 默认 32px）；
   焦点指示用 --primary-color-dark（#337ecc，对白底 ≈4.2:1 ≥3:1；fix1 ⚠a11y：
   Element Plus 默认亮蓝 --el-color-primary 对白底仅 ≈3.0:1 踩线，改为深色 token），
   不移除 outline/焦点环。宽度受卡片约束（max-width:100%），窄屏与标签一起可换行。 */
.dimension-control {
  display: flex;
  align-items: center;
  gap: var(--spacing-xs, 4px);
  flex-wrap: wrap;
  min-width: 0;
}

.dimension-control-label {
  color: var(--text-color-regular, #606266);
  font-size: var(--font-size-sm, 12px);
  white-space: nowrap;
}

.dimension-select {
  width: 172px;
  max-width: 100%;
}

/* 聚焦/展开态焦点环：深色 token（覆盖 EP 默认亮蓝，3:1 可见） */
.dimension-select :deep(.el-select__wrapper.is-focused) {
  box-shadow: 0 0 0 1px var(--primary-color-dark, #337ecc) inset;
}

/* 「在作业列表中查看」（新控件）：键盘焦点环同用深色 token（覆盖 EP 默认亮蓝 outline） */
.jobs-entry-button:focus-visible {
  outline: 2px solid var(--primary-color-dark, #337ecc);
  outline-offset: 2px;
}

/* ---- 窄卡自适应（fix1 P2/⚠a11y）----
   仅当宿主 ChartCard 开启 responsiveHeader（组维度卡）时存在容器查询上下文；
   卡片 ≤519px：control 独占一行、选择器弹性占满（所选维度全文可读），
   触达目标提升到 44px（Spec「争取」项）；其他卡片无容器上下文，规则不生效。 */
@container (max-width: 519px) {
  .dimension-control {
    flex: 1 1 100%;
  }

  .dimension-select {
    width: auto;
    flex: 1 1 180px;
  }

  .dimension-select :deep(.el-select__wrapper) {
    min-height: 44px;
  }
}
</style>
