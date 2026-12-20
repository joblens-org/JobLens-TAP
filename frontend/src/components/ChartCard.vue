<template>
  <!--
    ChartCard - 图表卡片容器
    基于 Element Plus el-card，提供 loading/empty 状态和 actions 插槽
  -->
  <el-card
    class="chart-card"
    :class="{ 'chart-card--responsive-header': responsiveHeader }"
    shadow="never"
    :body-style="{ height: '100%', padding: 0 }"
  >
    <div class="chart-card-inner">
      <!-- 标题栏: 标题文字 + 提示图标 + 模式徽标 + 操作按钮插槽 -->
      <div class="chart-card-header">
        <div class="chart-card-title-group">
          <span class="chart-card-title">{{ title }}</span>
          <el-tooltip
            v-if="tooltip"
            :content="tooltip"
            placement="top"
            :show-after="300"
          >
            <el-icon class="chart-card-tooltip-icon"><InfoFilled /></el-icon>
          </el-tooltip>
        </div>
        <span v-if="modeBadge" class="chart-card-mode-badge">{{ modeBadge }}</span>
        <div v-if="$slots.actions" class="chart-card-actions">
          <slot name="actions" />
        </div>
      </div>

      <!-- 内容区: 骨架屏 / 空状态 / 图表内容 -->
      <div class="chart-card-body">
        <el-skeleton v-if="loading" :rows="5" animated />
        <div v-else-if="isEmpty" class="chart-card-empty">
          <el-icon :size="48" class="empty-icon">
            <Picture />
          </el-icon>
          <p class="empty-text">{{ emptyText }}</p>
        </div>
        <slot v-else />
      </div>
    </div>
  </el-card>
</template>

<script setup lang="ts">
import { Picture, InfoFilled } from '@element-plus/icons-vue'

// ---- Props 定义 ----
withDefaults(defineProps<{
  title: string
  loading?: boolean
  isEmpty?: boolean
  emptyText?: string
  /** 标题旁的提示文案，传入后在标题旁渲染 info 图标并悬浮显示 */
  tooltip?: string
  /** 右上角数据表示徽标（RAW / BUCKET(30s)），空串不渲染 */
  modeBadge?: string
  /**
   * 窄卡自适应头部（fix1 P2，opt-in）：卡片宽度不足时标题与 actions 分行换行，
   * 标题放弃 ellipsis 改为折行全文可读。默认 false —— 未开启的卡片零改动
   * （单行标题 + 右侧 actions 的既有布局与 ellipsis 行为不变）。
   */
  responsiveHeader?: boolean
}>(), {
  loading: false,
  isEmpty: false,
  emptyText: 'No data',
  tooltip: '',
  modeBadge: '',
  responsiveHeader: false,
})
</script>

<style scoped>
/* ---- 卡片容器 ----
   填充父容器高度，flex 布局适应内容 */
.chart-card {
  height: 100%;
  border: 1px solid var(--border-color-light);
  border-radius: var(--border-radius-md);
  overflow: hidden;
}

.chart-card :deep(.el-card__body) {
  height: 100%;
  display: flex;
  flex-direction: column;
}

.chart-card-inner {
  display: flex;
  flex-direction: column;
  height: 100%;
  padding: var(--spacing-md);
}

/* ---- 标题栏 ----
   标题居中，actions 靠右 */
.chart-card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: var(--spacing-sm);
  flex-shrink: 0;
}

.chart-card-title {
  font-size: var(--font-size-lg);
  font-weight: 600;
  color: var(--primary-color);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.chart-card-title-group {
  display: flex;
  align-items: center;
  gap: var(--spacing-xs);
  min-width: 0;
}

.chart-card-tooltip-icon {
  font-size: var(--font-size-md);
  color: var(--text-color-secondary);
  cursor: help;
  flex-shrink: 0;
}

/* ---- 模式徽标 ----
   窄宽度下不与标题/legend 碰撞：标题组 min-width:0 + ellipsis 截断，
   徽标与 actions 一样 flex-shrink:0 保持完整。 */
.chart-card-mode-badge {
  flex-shrink: 0;
  margin-left: var(--spacing-xs);
  padding: 0 6px;
  border-radius: var(--border-radius-md, 4px);
  border: 1px solid var(--border-color-light);
  background: var(--fill-color-light, #f5f7fa);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm, 12px);
  line-height: 18px;
  white-space: nowrap;
  user-select: none;
}

.chart-card-actions {
  display: flex;
  align-items: center;
  gap: var(--spacing-xs);
  flex-shrink: 0;
}

/* ---- 内容区 ----
   flex: 1 填充剩余空间，min-height: 0 防止溢出 */
.chart-card-body {
  flex: 1;
  min-height: 0;
  width: 100%;
}

/* ---- 空状态 ----
   垂直居中，图标 + 文字 */
.chart-card-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  height: 100%;
  gap: var(--spacing-md);
}

.empty-icon {
  color: var(--text-color-placeholder);
}

.empty-text {
  font-size: var(--font-size-md);
  color: var(--text-color-secondary);
  margin: 0;
}

/* ---- 响应式 ----
   移动端缩小间距 */
@media (max-width: 768px) {
  .chart-card-inner {
    padding: var(--spacing-sm);
  }

  .chart-card-title {
    font-size: var(--font-size-md);
  }
}

/* ---- 窄卡自适应头部（fix1 P2，opt-in）----
   仅显式开启 responsiveHeader 的卡片成为容器查询上下文（container-type 使卡片
   宽度不再依赖内容——本卡片宽度由网格决定，行为安全）；其余卡片零改动。
   卡片宽度不足（≤519px）时标题独占一行并允许折行（全文可读，放弃 ellipsis），
   actions 独占下一行；桌面/宽卡保持既有单行布局。 */
.chart-card--responsive-header {
  container-type: inline-size;
}

@container (max-width: 519px) {
  .chart-card--responsive-header .chart-card-header {
    flex-wrap: wrap;
    row-gap: var(--spacing-xs, 4px);
  }

  .chart-card--responsive-header .chart-card-title-group {
    flex: 1 1 100%;
  }

  .chart-card--responsive-header .chart-card-title {
    white-space: normal;
    overflow: visible;
    text-overflow: clip;
  }

  .chart-card--responsive-header .chart-card-actions {
    flex: 1 1 100%;
    justify-content: flex-start;
  }
}
</style>
