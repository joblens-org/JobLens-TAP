<template>
  <!--
    JobInfoPanel - 作业信息面板
    展示作业的元信息: 所有者、JobID、状态、启动时间、运行时长、节点IP、监控已持续时长
    迁移自: inkfront-code/ui/src/views/screen/joblens/detail/components/JobInfoPanel.vue
  -->
  <div class="info-panel">
    <div class="info-item status-item">
      <div class="info-label">Status</div>
      <div class="info-content">
        <span class="info-value status-value" :class="statusClass">
          {{ jobInfo.status || '-' }}
        </span>
      </div>
    </div>

    <div class="info-item runtime-item">
      <div class="info-label">{{ jobInfo.startTime || !jobInfo.observedStart ? 'Start Time' : 'First Monitored' }}</div>
      <div class="info-content">
        <span class="info-value">{{ formatServerTimeLocal(jobInfo.startTime || jobInfo.observedStart) }}</span>
      </div>
    </div>

    <div v-if="jobInfo.status === 'RUNNING'" class="info-item runtime-item">
      <div class="info-label">Running Time</div>
      <div class="info-content">
        <span class="info-value">{{ jobInfo.runtime }}</span>
      </div>
    </div>

    <div v-if="jobInfo.status === 'RUNNING'" class="info-item runtime-item">
      <div class="info-label">Monitoring Time</div>
      <div v-if="jobInfo.monitoringTime !== null" class="info-content">
        <span class="info-value">{{ calculateDuration(jobInfo.monitoringTime) }}</span>
      </div>
      <div v-else class="info-content">
        <span class="info-value">-</span>
      </div>
    </div>

    <div class="info-item node-item">
      <div class="info-label">{{ jobInfo.nodeIp || !jobInfo.observedHosts?.length ? 'Execute Node' : 'Observed Node' }}</div>
      <div class="info-content">
        <span class="info-value">{{ jobInfo.nodeIp || jobInfo.observedHosts?.join(', ') || '-' }}</span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { formatServerTimeLocal } from '@/domain/datetime'
import { calculateDuration } from '@/utils/format'

// ---- 类型定义 ----
/** 作业信息对象 */
export interface JobInfo {
  owner: string
  jobId: string | number | null
  status: string
  startTime: string | null
  runtime: string | null
  monitoringTime: number | null
  nodeIp: string
  observedStart?: string | null
  observedHosts?: string[]
}

// ---- Props 定义 ----
const props = withDefaults(
  defineProps<{
    jobInfo: JobInfo
  }>(),
  {
    jobInfo: () => ({
      owner: '',
      jobId: null,
      status: '',
      startTime: null,
      runtime: null,
      monitoringTime: null,
      nodeIp: '',
      observedStart: null,
      observedHosts: [],
    }),
  }
)

// ---- 计算属性 ----
/** 状态对应的 CSS 类名 */
const statusClass = computed(() => {
  const status = (props.jobInfo.status || '').toLowerCase()
  if (status === 'running') return 'running'
  if (status === 'holding' || status === 'idle') return 'holding'
  return 'stop'
})
</script>

<style scoped>
/* ---- 信息面板 ----
   横向一行铺满、置顶、紧凑的信息条;
   窄屏自动换行(仍在顶部),手机端堆叠 */
.info-panel {
  width: 100%;
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  gap: var(--spacing-md);
  margin-top: var(--spacing-lg);
}

/* ---- 信息卡片 ----
   白色背景,圆角阴影;横向排列时等宽铺开,可换行 */
.info-item {
  background-color: var(--bg-color-card);
  padding: var(--spacing-md);
  border-radius: var(--border-radius-lg);
  box-shadow: var(--shadow-sm);
  display: flex;
  flex-direction: column;
  flex: 1 1 160px;
  min-height: auto;
  border: 1px solid var(--border-color-lighter);
  position: relative;
  overflow: hidden;
  transition:
    transform var(--transition-fast),
    border-color var(--transition-normal),
    box-shadow var(--transition-normal);
}

.info-item:hover {
  transform: translateY(-1px);
  border-color: var(--primary-color-light);
  box-shadow: var(--shadow-md);
}

.info-item::after {
  position: absolute;
  inset: auto 0 0;
  height: 3px;
  content: '';
  background: var(--primary-color);
  opacity: 0.14;
}

.status-item::after {
  background: var(--color-success);
}

.info-label {
  font-size: 13px;
  color: var(--text-color-secondary);
  font-weight: 600;
  font-family: 'Segoe UI', Tahoma, Geneva, Verdana, sans-serif;
  margin-bottom: 4px;
  align-self: flex-start;
  letter-spacing: 0.02em;
}

.info-content {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  flex: 1;
  width: 100%;
}

.info-value {
  font-size: 16px;
  color: var(--text-color-primary);
  font-weight: 700;
  font-family: 'Segoe UI', Tahoma, Geneva, Verdana, sans-serif;
  text-align: left;
  word-break: break-all;
  line-height: 1.4;
}

/* ---- 状态颜色 ----
   绿色=运行中,黄色=挂起/空闲,灰色=停止 */
.status-value.running {
  color: #10b981;
  font-weight: 700;
  font-size: 17px;
}

.status-value.holding {
  color: #f59e0b;
  font-weight: 700;
  font-size: 17px;
}

.status-value.stop {
  color: #6b7280;
  font-weight: 700;
  font-size: 17px;
}

/* ---- 响应式 ----
   平板及以下:横向铺开会自动换行,保持紧凑;
   手机(<=480px):每项独占一行,左右排列(label 左、value 右) */
@media (max-width: 768px) {
  .info-panel {
    gap: var(--spacing-md);
  }

  .info-item {
    /* 窄屏自动换行为每行 2-3 项 */
    flex: 1 1 140px;
    padding: var(--spacing-sm) var(--spacing-md);
  }

  .info-label {
    font-size: var(--font-size-md);
    margin-bottom: 4px;
  }

  .info-value {
    font-size: var(--font-size-lg);
  }

  .status-value.running,
  .status-value.holding,
  .status-value.stop {
    font-size: 16px;
  }
}

@media (max-width: 480px) {
  .info-panel {
    flex-direction: column;
    gap: var(--spacing-md);
  }

  .info-item {
    flex-direction: row;
    justify-content: space-between;
    align-items: center;
    flex: 1 1 auto;
    min-height: auto;
    padding: var(--spacing-sm) var(--spacing-md);
  }

  .info-label {
    margin-bottom: 0;
    font-size: var(--font-size-md);
    text-align: left;
    align-self: center;
  }

  .info-content {
    justify-content: flex-end;
    align-items: center;
  }

  .info-value {
    font-size: var(--font-size-md);
    text-align: right;
  }

  .status-value.running,
  .status-value.holding,
  .status-value.stop {
    font-size: 15px;
  }
}
</style>
