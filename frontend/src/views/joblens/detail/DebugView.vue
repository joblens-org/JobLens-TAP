<template>
  <!--
    DebugView - 管理员调试页
    集中展示详情流的状态、元数据、队列、实体/统计等诊断信息，
    以及 Retry/Refresh、Cancel、Retry as raw、Collect 等操作入口。
    仅管理员可见（路由 meta.requireAdmin）。
  -->
  <div class="debug-page">
    <div class="debug-toolbar">
      <h2 class="debug-title">JobLens Debug</h2>
      <el-button size="small" @click="refresh">Refresh</el-button>
      <el-button size="small" :disabled="!streamLoading" @click="cancelStream">Cancel</el-button>
      <el-button size="small" :type="rawMode ? 'warning' : 'default'" @click="retryRaw">Retry as raw</el-button>
      <el-button size="small" type="primary" :loading="isCollecting" @click="collect">Collect</el-button>
      <el-button size="small" text @click="backToDetail">Back to detail</el-button>
    </div>

    <el-descriptions :column="2" border size="small" class="debug-block">
      <el-descriptions-item label="user">{{ username }} (admin: {{ isAdmin }})</el-descriptions-item>
      <el-descriptions-item label="auth mode">{{ authMode }}</el-descriptions-item>
      <el-descriptions-item label="jobId">{{ jobId }}</el-descriptions-item>
      <el-descriptions-item label="cluster">{{ clusterName }}</el-descriptions-item>
      <el-descriptions-item label="tgt_username">{{ tgtUsername || '-' }}</el-descriptions-item>
      <el-descriptions-item label="real_group">{{ realGroup || '-' }}</el-descriptions-item>
    </el-descriptions>

    <section class="debug-block">
      <div class="debug-label">stream status</div>
      <pre class="debug-pre">{{ status || '(idle)' }}</pre>
    </section>

    <section class="debug-block">
      <div class="debug-label">metadata</div>
      <pre class="debug-pre">{{ pretty(metadata) }}</pre>
    </section>

    <section class="debug-block">
      <div class="debug-label">v2 resolution</div>
      <pre class="debug-pre">{{ pretty(v2Summary) }}</pre>
    </section>

    <section class="debug-block">
      <div class="debug-label">queue</div>
      <pre class="debug-pre">{{ pretty(queue) }}</pre>
    </section>

    <section class="debug-block">
      <div class="debug-label">outputs</div>
      <pre class="debug-pre">{{ pretty(outputsSummary) }}</pre>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { useAuth } from '@/composables/useAuth'
import { useDashboardConfig } from './composables/useDashboardConfig'
import { useDetailStream } from './composables/useDetailStream'
import { joblensJobOpt } from '@/api/joblens'
import { getDefaultTimeRange, withTimezone } from '@/domain/datetime'
import { pointBudget } from '@/domain/detailEntities'
import { buildChartRequests, type ChartPanelSpec } from '@/domain/detailCharts'
import { showError } from '@/utils/errors'

const route = useRoute()
const router = useRouter()
const { username, isAdmin, authMode } = useAuth()

const jobId = (route.query.jobid as string) || ''
const clusterName = (route.query.cluster_name as string) || ''
const tgtUsername = (route.query.tgt_username as string) || ''
const realGroup = (route.query.real_group as string) || ''

const { dashboardConfig, activeTabId, loadDashboardConfig, getPollSections, getActiveTabOutputSections } = useDashboardConfig()
const { chartData, status, loading: streamLoading, metadata, queue, load, cancel, clear } = useDetailStream()

/** 是否以 raw（不分桶聚合）模式查询 */
const rawMode = ref(false)
const isCollecting = ref(false)

/** v2 解析诊断：从每图 metadata 中提取 representation/桶宽/目标点数/覆盖尽头/尾桶标记 */
const v2Summary = computed(() =>
  Object.fromEntries(
    Object.entries(metadata).map(([chartId, meta]) => {
      const record = (meta ?? {}) as Record<string, unknown>
      const resolution = (record.resolution ?? {}) as Record<string, unknown>
      return [chartId, {
        chart_id: record.chart_id ?? chartId,
        representation: record.representation ?? resolution.representation ?? null,
        bucket_width_ms: resolution.bucket_width_ms ?? record.bucket_width_ms ?? null,
        target_points: resolution.target_points ?? record.target_points ?? null,
        covered_until: record.covered_until ?? null,
        tail_incomplete: record.tail_incomplete ?? null,
      }]
    }),
  ),
)

/** 每个输出的实体/聚合/分辨率/统计摘要 */
const outputsSummary = computed(() =>
  Object.fromEntries(
    Object.entries(chartData).map(([key, value]) => [
      key,
      {
        complete: value.complete,
        entities: Object.values(value.entities).map(entity => ({
          entity: entity.entity,
          aggregation: entity.aggregation,
          resolution: entity.resolution ?? null,
          points: entity.payload.timestamp.length,
        })),
        statistics: value.statistics,
      },
    ]),
  ),
)

async function refresh(): Promise<void> {
  if (!jobId) return
  const range = getDefaultTimeRange()
  const outputSections = getActiveTabOutputSections()
  const tab = dashboardConfig.value.tabs.find(candidate => candidate.id === activeTabId.value)
  const panels: ChartPanelSpec[] = (tab?.panels ?? []).flatMap(panel => {
    const section = outputSections[panel.metric.output]
    if (!section) return []
    return [{ id: panel.id, output: panel.metric.output, section, options: panel.options }]
  })
  const { charts } = buildChartRequests({
    panels, from: range[0], to: range[1], targetPoints: pointBudget(900),
    mode: rawMode.value ? 'raw' : 'auto',
  })
  await load({
    jobId,
    cluster_name: clusterName,
    start_time: withTimezone(range[0]),
    end_time: withTimezone(range[1]),
    sections: getPollSections(),
    ...(tgtUsername ? { target_username: tgtUsername } : {}),
    ...(realGroup ? { user_groups: [realGroup] } : {}),
    charts,
  })
}

function retryRaw(): void {
  rawMode.value = true
  void refresh()
}

function cancelStream(): void {
  cancel()
}

async function collect(): Promise<void> {
  if (!jobId || isCollecting.value) return
  isCollecting.value = true
  try {
    const res: any = await joblensJobOpt({
      cluster_name: clusterName,
      jobId,
      ...(tgtUsername ? { target_username: tgtUsername } : {}),
      ...(realGroup ? { user_groups: [realGroup] } : {}),
    })
    if (res.status === '200' && res.data?.status !== 'failed') {
      ElMessage.success('Collect Success')
      await refresh()
    } else {
      ElMessage.error(res.data?.message || res.msg || 'Collection failed')
    }
  } catch (error) {
    showError(error, 'Internet Error')
  } finally {
    isCollecting.value = false
  }
}

function backToDetail(): void {
  router.push({ path: '/joblens/detail', query: route.query })
}

function pretty(value: unknown): string {
  try {
    return JSON.stringify(value, null, 2)
  } catch {
    return String(value)
  }
}

onMounted(async () => {
  await loadDashboardConfig()
  void refresh()
})

onUnmounted(() => {
  clear()
})
</script>

<style scoped>
.debug-page {
  padding: var(--spacing-lg);
  display: flex;
  flex-direction: column;
  gap: var(--spacing-md);
}

.debug-toolbar {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  flex-wrap: wrap;
}

.debug-title {
  margin: 0 var(--spacing-md) 0 0;
  font-size: var(--font-size-lg);
  color: var(--primary-color-dark);
}

.debug-block {
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-md);
  padding: var(--spacing-sm) var(--spacing-md);
  background: var(--bg-color-card);
}

.debug-label {
  font-weight: 600;
  color: var(--text-color-secondary);
  margin-bottom: var(--spacing-xs);
}

.debug-pre {
  margin: 0;
  max-height: 320px;
  overflow: auto;
  font-size: 12px;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-all;
}
</style>
