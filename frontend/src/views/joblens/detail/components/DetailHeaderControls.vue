<template>
  <!--
    DetailHeaderControls - 详情页头部控制栏
    左侧: 作业ID显示 + 标题
    右侧: 实时时钟 + 时间范围选择器
    迁移自: inkfront-code/ui/src/views/screen/joblens/detail/components/DetailHeaderControls.vue
  -->
  <div class="control-bar global-header">
    <!-- 左侧: 作业ID显示 -->
    <div class="job-id-display">
      <span class="job-id-label">JobID:</span>
      <span class="job-id-value">{{ jobId }}</span>
    </div>

    <!-- 右侧: 分享按钮 + 时间范围选择器 + 实时时钟 -->
    <div class="time-section">
      <el-button
        v-if="isAdmin && !observeOnly"
        text
        data-testid="debug-btn"
        @click="emit('debug-click')"
      >
        Debug
      </el-button>
      <el-button
        v-if="!observeOnly"
        type="primary"
        plain
        data-testid="share-btn"
        @click="emit('share-click')"
      >
        Share
      </el-button>
      <el-date-picker
        v-model="selectedRange"
        type="datetimerange"
        range-separator="to"
        start-placeholder="Start Date"
        end-placeholder="End Date"
        value-format="YYYY-MM-DDTHH:mm:ssZ"
        :shortcuts="timeRangeShortcuts"
        :clearable="false"
        class="time-range-picker"
        @change="handleChange"
        @focus="emit('editing')"
        @calendar-change="emit('editing')"
      />
      <el-button
        data-testid="full-range-btn"
        @click="emit('full-range')"
      >
        Full range
      </el-button>
      <label class="auto-refresh" :class="{ 'is-active': autoRefresh }">
        <input
          type="checkbox"
          :checked="autoRefresh"
          aria-label="Auto refresh"
          @change="toggleRefresh"
        />
        <span class="refresh-indicator" aria-hidden="true" />
        <span>Auto refresh</span>
        <span class="refresh-caption">{{ autoRefresh ? 'Live · 10s' : 'Paused' }}</span>
      </label>
      <div class="real-time-clock">
        {{ currentTime }}
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'

// ---- Props 定义 ----
const props = withDefaults(
  defineProps<{
    /** 作业ID */
    jobId?: string | number | null
    /** 当前时间字符串 */
    currentTime?: string
    /** 时间范围 v-model 值 */
    modelValue?: [string, string] | null
    /** 当前用户是否管理员（决定是否显示 Debug 入口） */
    isAdmin?: boolean
    observeOnly?: boolean
    autoRefresh?: boolean
  }>(),
  {
    jobId: null,
    currentTime: '',
    isAdmin: false,
    observeOnly: false,
    autoRefresh: false,
  }
)

// ---- Emits 定义 ----
const emit = defineEmits<{
  /** 时间范围变化 */
  'update:modelValue': [value: [string, string] | null]
  /** 时间范围变化（附带 change 事件） */
  change: [value: [string, string] | null]
  /** 点击分享按钮 */
  'share-click': []
  /** 点击调试入口（仅管理员可见） */
  'debug-click': []
  editing: []
  'auto-refresh-change': [enabled: boolean]
  'full-range': []
}>()

// ---- v-model 代理 ----
const selectedRange = ref<[string, string] | null>(props.modelValue ?? null)
watch(() => props.modelValue, value => { selectedRange.value = value ?? null })

// ---- 快捷时间选择 ----
const timeRangeShortcuts = computed(() => [
  {
    text: 'Last 1 Hour',
    value: () => {
      const end = new Date()
      const start = new Date()
      start.setTime(start.getTime() - 3600 * 1000)
      return [start, end]
    },
  },
  {
    text: 'Last 3 Hours',
    value: () => {
      const end = new Date()
      const start = new Date()
      start.setTime(start.getTime() - 3600 * 1000 * 3)
      return [start, end]
    },
  },
  {
    text: 'Last 6 Hours',
    value: () => {
      const end = new Date()
      const start = new Date()
      start.setTime(start.getTime() - 3600 * 1000 * 6)
      return [start, end]
    },
  },
  {
    text: 'Last 24 Hours',
    value: () => {
      const end = new Date()
      const start = new Date()
      start.setTime(start.getTime() - 3600 * 1000 * 24)
      return [start, end]
    },
  },
  {
    text: 'Last 7 Days',
    value: () => {
      const end = new Date()
      const start = new Date()
      start.setTime(start.getTime() - 3600 * 1000 * 24 * 7)
      return [start, end]
    },
  },
])

// ---- 事件处理 ----
function handleChange(value: [string, string] | null) {
  emit('change', value)
}

function toggleRefresh(event: Event) {
  if (event.target instanceof HTMLInputElement) emit('auto-refresh-change', event.target.checked)
}
</script>

<style scoped>
/* ---- 控制栏容器 ----
   白色卡片风格，flex 布局左右分布 */
.control-bar {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: var(--spacing-lg);
  padding: var(--spacing-lg);
  background: rgba(255, 255, 255, 0.92);
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-lg);
  box-shadow: var(--shadow-sm);
  backdrop-filter: blur(8px);
}

.global-header {
  margin: 0;
}

/* ---- 作业ID显示 ----
   标签 + 值，等宽字体突出显示 */
.job-id-display {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  min-width: 0;
}

.job-id-label {
  font-size: var(--font-size-md);
  color: var(--text-color-secondary);
  font-weight: 600;
}

.job-id-value {
  font-size: 18px;
  font-weight: 700;
  color: var(--primary-color-dark);
  font-family: 'Courier New', monospace;
}

/* ---- 时间区域 ----
   时间选择器 + 实时时钟，右对齐 */
.time-section {
  display: flex;
  align-items: center;
  gap: var(--spacing-md);
  flex-wrap: wrap;
  justify-content: flex-end;
}

.time-range-picker {
  width: min(360px, 100%);
}

.auto-refresh {
  display: inline-flex;
  position: relative;
  align-items: center;
  gap: var(--spacing-sm);
  padding: var(--spacing-sm) var(--spacing-md);
  min-height: 36px;
  box-sizing: border-box;
  border: 1px solid var(--border-color-light);
  border-radius: var(--border-radius-md);
  background: var(--el-color-info-light-9);
  color: var(--text-color-secondary);
  cursor: pointer;
  white-space: nowrap;
  font-size: var(--font-size-sm);
  font-weight: 600;
}

.auto-refresh.is-active {
  background: var(--el-color-success-light-9);
  border-color: var(--el-color-success-light-5);
  color: var(--el-color-success-dark-2);
}

.auto-refresh input { accent-color: var(--el-color-success-dark-2); }
.auto-refresh:focus-within { outline: 2px solid var(--primary-color); outline-offset: 3px; }
.refresh-caption { font-size: var(--font-size-xs); font-weight: 400; }
.refresh-indicator { position: relative; width: 8px; height: 8px; border-radius: 50%; background: currentColor; }
.is-active .refresh-indicator::after {
  content: '';
  position: absolute;
  inset: -5px;
  border-radius: 50%;
  background: currentColor;
  animation: refresh-breathe 1.8s ease-in-out infinite;
}
@keyframes refresh-breathe {
  0%, 100% { opacity: 0.12; transform: scale(0.75); }
  50% { opacity: 0.35; transform: scale(1.2); }
}
@media (prefers-reduced-motion: reduce) {
  .is-active .refresh-indicator::after { animation: none; opacity: 0.2; }
}

.real-time-clock {
  font-family: 'Courier New', monospace;
  font-size: var(--font-size-lg);
  color: var(--text-color-regular);
  padding: var(--spacing-sm) var(--spacing-md);
  background-color: var(--bg-color);
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-md);
  font-weight: 600;
}

/* ---- 响应式 ----
   移动端纵向排列 */
@media (max-width: 768px) {
  .control-bar {
    flex-direction: column;
    align-items: stretch;
    gap: var(--spacing-md);
    padding: var(--spacing-md);
  }

  .global-header {
    margin: 0;
  }

  .time-section {
    justify-content: flex-start;
  }

  .time-range-picker {
    width: 100% !important;
  }
}

@media (max-width: 480px) {
  .control-bar {
    padding: var(--spacing-md);
  }

  .job-id-label {
    font-size: var(--font-size-md);
  }

  .job-id-value {
    font-size: var(--font-size-lg);
  }

  .real-time-clock {
    font-size: var(--font-size-md);
    padding: 6px 12px;
  }
}
</style>
