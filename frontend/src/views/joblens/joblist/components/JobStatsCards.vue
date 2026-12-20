<!--
  JobStatsCards - 作业统计卡片组件
  展示 TOTAL / RUNNING / IDLE / HOLDING / OTHER 五类统计
  从 Vue2 Options API 迁移，使用 script setup 语法
-->
<template>
  <div class="stats-container">
    <!-- 总作业数 -->
    <div class="stat-card stat-card-total">
      <div class="stat-meta">
        <span class="stat-dot" />
        <div class="stat-label">Total jobs</div>
      </div>
      <div class="stat-number">{{ stats.total }}</div>
    </div>

    <!-- 运行中 — 绿色 -->
    <div class="stat-card stat-card-running">
      <div class="stat-meta">
        <span class="stat-dot stat-dot-running" />
        <div class="stat-label">Running</div>
      </div>
      <div class="stat-number stat-running">{{ stats.running }}</div>
    </div>

    <!-- 空闲 — 橙色 -->
    <div class="stat-card stat-card-idle">
      <div class="stat-meta">
        <span class="stat-dot stat-dot-idle" />
        <div class="stat-label">Idle</div>
      </div>
      <div class="stat-number stat-idle">{{ stats.idle }}</div>
    </div>

    <!-- 挂起 — 蓝色 -->
    <div class="stat-card stat-card-holding">
      <div class="stat-meta">
        <span class="stat-dot stat-dot-holding" />
        <div class="stat-label">Holding</div>
      </div>
      <div class="stat-number stat-holding">{{ stats.holding }}</div>
    </div>

    <!-- 其他 — 灰色 -->
    <div class="stat-card stat-card-other">
      <div class="stat-meta">
        <span class="stat-dot stat-dot-other" />
        <div class="stat-label">Other</div>
      </div>
      <div class="stat-number stat-other">{{ stats.other }}</div>
    </div>
  </div>
</template>

<script setup lang="ts">
/**
 * 作业统计卡片组件
 * 5 个统计数字卡片，颜色编码区分不同作业状态
 */

/** 统计数据类型 */
export interface JobStats {
  total: number
  running: number
  idle: number
  holding: number
  completed: number
  other: number
}

withDefaults(defineProps<{
  stats: JobStats
}>(), {
  stats: () => ({ total: 0, running: 0, idle: 0, holding: 0, completed: 0, other: 0 })
})
</script>

<style scoped>
/* ---- 统计卡片容器 ----
   flex 横向排列，16px 间距 */
.stats-container {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: var(--spacing-md);
  margin-bottom: var(--spacing-lg);
}

/* ---- 单个统计卡片 ----
   浅灰背景 + 浅灰边框 + 圆角 + 悬浮效果 */
.stat-card {
  position: relative;
  overflow: hidden;
  background: var(--bg-color-card);
  border-radius: var(--border-radius-lg);
  padding: var(--spacing-md);
  border: 1px solid var(--border-color-light);
  box-shadow: var(--shadow-sm);
  transition:
    transform var(--transition-fast),
    border-color var(--transition-normal),
    box-shadow var(--transition-normal);
}

.stat-card:hover {
  transform: translateY(-1px);
  border-color: var(--primary-color);
  box-shadow: var(--shadow-md);
}

.stat-card::after {
  position: absolute;
  inset: auto 0 0;
  height: 3px;
  content: '';
  background: var(--primary-color);
  opacity: 0.16;
}

.stat-card-running::after {
  background: var(--color-success);
}

.stat-card-idle::after {
  background: var(--color-warning);
}

.stat-card-holding::after {
  background: var(--primary-color);
}

.stat-card-other::after {
  background: var(--color-info);
}

.stat-meta {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  margin-bottom: var(--spacing-sm);
}

.stat-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--text-color-placeholder);
  box-shadow: 0 0 0 4px rgba(192, 196, 204, 0.18);
}

.stat-dot-running {
  background: var(--color-success);
  box-shadow: 0 0 0 4px rgba(103, 194, 58, 0.16);
}

.stat-dot-idle {
  background: var(--color-warning);
  box-shadow: 0 0 0 4px rgba(230, 162, 60, 0.16);
}

.stat-dot-holding {
  background: var(--primary-color);
  box-shadow: 0 0 0 4px rgba(64, 158, 255, 0.16);
}

.stat-dot-other {
  background: var(--color-info);
  box-shadow: 0 0 0 4px rgba(144, 147, 153, 0.16);
}

/* ---- 数字 ----
   大号粗体，各状态独立颜色 */
.stat-number {
  font-size: 32px;
  font-weight: 700;
  color: var(--text-color-primary);
  font-variant-numeric: tabular-nums;
  line-height: 1.05;
}

.stat-running {
  color: var(--color-success);
}

.stat-idle {
  color: var(--color-warning);
}

.stat-holding {
  color: var(--primary-color);
}

.stat-other {
  color: var(--color-info);
}

/* ---- 标签文字 ----
   中灰色，标准字号 */
.stat-label {
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
  font-weight: 600;
  letter-spacing: 0.02em;
}

/* ---- 响应式 ----
   移动端两列布局 */
@media (max-width: 768px) {
  .stats-container {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .stat-card-total {
    grid-column: 1 / -1;
  }
}
</style>
