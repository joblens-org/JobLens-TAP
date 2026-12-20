<template>
  <!--
    DistributionPanel - 总览分布面板（水平条形，方案 v4.1 Task 8；Task2 组维度；fix1 P1）
    两种数据面：
    - 新模式（组维度）：distribution 为所选维度的 GroupDistribution，图表取 items，
      底部文字说明来源字段与 Top20 之外/缺字段计数（--text-color-regular 4.5:1，
      高度由内容决定，不设固定高度）；items 空时不渲染假空坐标轴（无 canvas），
      改为语义空态文案 + 同一计数说明行（来源/other/missing 全计数可见，含空队列 0，
      fix1 P1：不再把说明整段丢给卡片级空分支）；
    - 旧模式（legacy by_group）：data 为 cluster_overview 的 NameCount[]
      （count 降序 top20），展示不变、旧版兼容标注在卡片标题。
    空数据渲染 .overview-empty 骨架（legacy/未加载路径：distribution 为 undefined）。
    final-fix I-1：distribution 显式 null（fix1 F2 异常元数据态，panelDispatch 传入
    「组维度元数据不可用」emptyText）同样进入语义空态分支——truthy 门会把该文案
    吞进裸空白骨架，改为 !== undefined 判定后 emptyText 真实可见。
  -->
  <div v-if="chartItems.length > 0" class="distribution-panel">
    <div class="distribution-chart">
      <EchartsLine :option="chartOption" height="100%" />
    </div>
    <p v-if="dimensionNotes" class="distribution-notes">{{ dimensionNotes }}</p>
  </div>
  <div v-else-if="distribution !== undefined" class="distribution-panel distribution-panel--empty">
    <p class="distribution-empty-text">{{ emptyText ?? '暂无数据' }}</p>
    <p v-if="dimensionNotes" class="distribution-notes">{{ dimensionNotes }}</p>
  </div>
  <div v-else class="overview-empty" />
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { GroupDistribution, NameCount } from '@/api/joblens'
import EchartsLine from '@/components/EchartsLine.vue'

import { buildDistributionOption } from './distributionOption'
import './overviewPanel.css'

const props = defineProps<{
  /** 旧模式数据面（by_job_type/by_host/legacy by_group） */
  data?: NameCount[]
  /** 新模式数据面（Task2 组维度）：所选维度的分布对象；null = 元数据异常不可用态 */
  distribution?: GroupDistribution | null
  /** 新模式 items 空时的语义空态文案（宿主经 panelDispatch 统一产出，fix1 P1） */
  emptyText?: string
}>()

const chartItems = computed<NameCount[]>(() => props.distribution ? props.distribution.items : (props.data ?? []))
const chartOption = computed(() => buildDistributionOption(chartItems.value))

/**
 * 组维度计数说明（Task2）：标明来源字段；Top20 之外的作业数与缺字段作业数
 * 分开表达（partial/截断口径由页面级 partial 告警承载，此处不重复）。
 * 单一实现：有 items 与 items 空（含空队列）共用本 computed，不复制计数逻辑。
 */
const dimensionNotes = computed(() => {
  const dist = props.distribution
  if (!dist) return ''
  return `来源字段 ${dist.source} · Top20 之外 ${dist.other_count} 个 · 缺字段 ${dist.missing_count} 个`
})
</script>

<style scoped>
/* 图表占满卡片剩余高度，说明文字高度由内容决定（无固定高度文字容器） */
.distribution-panel {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

.distribution-chart {
  flex: 1;
  /* 图表可读下限（fix2 F5）：与 EchartsLine 自身 min-height 200 同源——
     组卡窄卡自适应高度时，flex 分配必须尊重该下限，canvas 才不会溢出
     图表容器覆盖说明行。桌面/宽卡下该分配本来就 ≥200，此值不起作用。 */
  min-height: 200px;
}

.distribution-notes {
  flex-shrink: 0;
  margin: var(--spacing-xs, 4px) 0 0;
  color: var(--text-color-regular, #606266);
  font-size: var(--font-size-sm, 12px);
  line-height: 1.5;
}

/* ---- 语义空态（fix1 P1）----
   items 空时替代图表区：无假空坐标轴，文案与计数说明居中可见；
   文字用 regular 深色（4.5:1），高度由内容决定。 */
.distribution-panel--empty {
  align-items: center;
  justify-content: center;
  gap: var(--spacing-sm, 8px);
}

.distribution-empty-text {
  margin: 0;
  color: var(--text-color-regular, #606266);
  font-size: var(--font-size-md, 14px);
  line-height: 1.5;
  text-align: center;
}
</style>
