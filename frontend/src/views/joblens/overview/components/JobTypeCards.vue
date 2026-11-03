<template>
  <!--
    JobTypeCards - 总览作业类型卡片（方案 v4.1 Task 8）
    data 为 cluster_overview 的 by_job_type（NameCount[]，count 降序）；
    复用 joblist JobStatsCards 的 stat-card 样式；空数据渲染 .overview-empty 骨架。
  -->
  <div v-if="hasData" class="job-type-cards">
    <div v-for="item in data" :key="item.name" class="stat-card">
      <div class="stat-label">{{ item.name }}</div>
      <div class="stat-number">{{ item.count }}</div>
    </div>
  </div>
  <div v-else class="overview-empty" />
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { NameCount } from '@/api/joblens'

import './overviewPanel.css'

const props = defineProps<{
  data?: NameCount[]
}>()

const hasData = computed(() => (props.data?.length ?? 0) > 0)
</script>

<style scoped>
.job-type-cards {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: var(--spacing-md, 12px);
  height: 100%;
  align-content: start;
}

.stat-card {
  position: relative;
  overflow: hidden;
  background: var(--bg-color-card, #ffffff);
  border-radius: var(--border-radius-lg, 8px);
  padding: var(--spacing-md, 12px);
  border: 1px solid var(--border-color-light, #e4e7ed);
  box-shadow: var(--shadow-sm, 0 1px 2px rgba(0, 0, 0, 0.04));
}

.stat-label {
  color: var(--text-color-secondary, #606266);
  font-size: var(--font-size-sm, 12px);
  font-weight: 600;
  letter-spacing: 0.02em;
  margin-bottom: var(--spacing-sm, 8px);
}

.stat-number {
  font-size: 32px;
  font-weight: 700;
  color: var(--text-color-primary, #303133);
  font-variant-numeric: tabular-nums;
  line-height: 1.05;
}
</style>
