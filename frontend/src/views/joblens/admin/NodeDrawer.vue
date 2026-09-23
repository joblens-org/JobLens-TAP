<template>
  <el-drawer :model-value="Boolean(nodeId)" title="节点配置与诊断" size="min(880px, 96vw)" @close="emit('close')">
    <el-alert v-if="error" :title="error" type="error" :closable="false" />
    <div v-loading="loading">
      <template v-if="node">
        <h2>{{ node.hostname }}</h2>
        <p class="muted">节点身份：{{ node.id }} · 页面可见时每 60 秒更新诊断</p>
        <el-descriptions :column="2" border>
          <el-descriptions-item label="集群">{{ node.cluster_names.join('、') || '未知' }}</el-descriptions-item>
          <el-descriptions-item label="标签">{{ node.tags.join('、') || '无' }}</el-descriptions-item>
          <el-descriptions-item label="节点状态">{{ statusLabel(node.status) }}</el-descriptions-item>
          <el-descriptions-item label="调度器状态">{{ statusLabel(node.scheduler_state) }}</el-descriptions-item>
          <el-descriptions-item label="配置匹配">{{ statusLabel(node.config_match) }}</el-descriptions-item>
          <el-descriptions-item label="硬件信息来源">{{ statusLabel(node.hardware.source) }}</el-descriptions-item>
          <el-descriptions-item label="CPU">{{ node.hardware.cpu_model || '未知' }}</el-descriptions-item>
          <el-descriptions-item label="架构">{{ node.hardware.cpu_arch || '未知' }}</el-descriptions-item>
          <el-descriptions-item label="物理核 / 线程">{{ formatCapacity(node.hardware.physical_cores) }} / {{ formatCapacity(node.hardware.threads) }}</el-descriptions-item>
          <el-descriptions-item label="配置 / 系统内存">{{ formatBytes(node.hardware.memory_bytes) }} / {{ formatBytes(node.hardware.system_memory_bytes) }}</el-descriptions-item>
          <el-descriptions-item label="GPU">{{ gpuDescription(node) }}</el-descriptions-item>
          <el-descriptions-item label="配置更新时间">{{ time(node.hardware.updated_at) }}</el-descriptions-item>
          <el-descriptions-item label="采集状态">{{ sampleStatusLabel(node.collection_status) }}</el-descriptions-item>
          <el-descriptions-item label="最近样本">{{ time(node.last_sample_at) }}</el-descriptions-item>
        </el-descriptions>
        <h3>运行与采集诊断</h3>
        <section v-for="entry in diagnostics" :key="entry.key" class="diagnostic">
          <h4>{{ entry.title }} <el-tag size="small" :type="entry.diagnostic.status === 'ok' ? 'success' : 'info'">{{ statusLabel(entry.diagnostic.status) }}</el-tag></h4>
          <p v-if="entry.diagnostic.error" class="diagnostic-error">{{ entry.diagnostic.error }}</p>
          <template v-if="entry.key === 'collectors' && collectorRows.length">
            <article v-for="collector in collectorRows" :key="collector.name" class="collector-performance">
              <h5>{{ collector.name }} <el-tag size="small" type="info">{{ statusLabel(collector.state) }}</el-tag></h5>
              <p class="muted">范围：{{ scopeLabel(collector.scope) }} · 周期：{{ formatCapacity(collector.periodMs) }} 毫秒 · 错误：{{ collector.hasError == null ? '未知' : collector.hasError ? collector.lastError || '存在错误' : '无' }}</p>
              <el-table v-if="collector.operations.length" :data="collector.operations" size="small" data-testid="collector-operation-table">
                <el-table-column label="操作" min-width="110"><template #default="{ row }">{{ operationLabel(row.kind) }}</template></el-table-column>
                <el-table-column label="成功次数" min-width="100"><template #default="{ row }">{{ formatCapacity(row.successCount) }}</template></el-table-column>
                <el-table-column label="错误次数" min-width="100"><template #default="{ row }">{{ formatCapacity(row.errorCount) }}</template></el-table-column>
                <el-table-column label="正在执行" min-width="100"><template #default="{ row }">{{ formatCapacity(row.activeCount) }}</template></el-table-column>
                <el-table-column label="最近耗时（毫秒）" min-width="160"><template #default="{ row }">{{ formatCapacity(row.lastDurationMs) }}</template></el-table-column>
              </el-table>
              <p v-else class="muted">暂无操作性能数据</p>
            </article>
          </template>
          <el-table v-else-if="entry.key === 'writers' && writerRows.length" :data="writerRows" size="small" data-testid="writer-perf-table">
            <el-table-column prop="name" label="写入器" min-width="150" />
            <el-table-column label="调用次数" min-width="95"><template #default="{ row }">{{ formatCapacity(row.callCount) }}</template></el-table-column>
            <el-table-column label="错误次数" min-width="95"><template #default="{ row }">{{ formatCapacity(row.errorCount) }}</template></el-table-column>
            <el-table-column label="平均耗时（毫秒）" min-width="140"><template #default="{ row }">{{ formatCapacity(row.meanMs) }}</template></el-table-column>
            <el-table-column label="最短耗时（毫秒）" min-width="140"><template #default="{ row }">{{ formatCapacity(row.minMs) }}</template></el-table-column>
            <el-table-column label="最长耗时（毫秒）" min-width="140"><template #default="{ row }">{{ formatCapacity(row.maxMs) }}</template></el-table-column>
          </el-table>
          <p v-else-if="entry.diagnostic.data != null" class="muted">暂无可读性能指标，可展开原始诊断查看。</p>
          <p v-else class="muted">暂无诊断数据</p>
          <details v-if="entry.diagnostic.data != null" class="raw-diagnostic">
            <summary>原始诊断（含扩展字段）</summary>
            <pre>{{ JSON.stringify(entry.diagnostic.data, null, 2) }}</pre>
          </details>
        </section>
        <h3>关联作业（{{ node.jobs.length }}）</h3>
        <p v-if="jobFilters?.hepjob_job_type || jobFilters?.hepjob_real_group" class="muted">仅显示符合当前 HepJob 筛选条件的关联作业及样本状态。</p>
        <el-table :data="node.jobs" size="small" empty-text="暂无关联作业">
          <el-table-column prop="job_id" label="作业" min-width="120" />
          <el-table-column prop="owner" label="用户" min-width="100" />
          <el-table-column label="HepJob_JobType" min-width="155"><template #default="{ row }">{{ row.hepjob_job_type || '未提供' }}</template></el-table-column>
          <el-table-column label="HepJob_RealGroup" min-width="165"><template #default="{ row }">{{ row.hepjob_real_group || '未提供' }}</template></el-table-column>
          <el-table-column label="状态"><template #default="{ row }">{{ statusLabel(row.status) }}</template></el-table-column>
          <el-table-column label="查看"><template #default="{ row }"><router-link :to="observationRoute(row)">只读查看</router-link></template></el-table-column>
        </el-table>
      </template>
    </div>
  </el-drawer>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { getAdminNode, type AdminJob, type AdminNode, type AdminJobFilters } from '@/api/admin'
import { formatBytes, formatCapacity, observationRoute, sampleStatusLabel, statusLabel } from '@/domain/adminOverview'
import { collectorDiagnostics, writerDiagnostics } from '@/domain/adminDiagnostics'

const props = defineProps<{ nodeId: string, jobFilters?: AdminJobFilters }>()
const emit = defineEmits<{ close: [] }>()
const node = ref<(AdminNode & { jobs: AdminJob[] }) | null>(null)
const loading = ref(false)
const error = ref('')
let controller: AbortController | undefined
let generation = 0
let timer: ReturnType<typeof setTimeout> | undefined
function stopRefresh() {
  if (timer) clearTimeout(timer)
  timer = undefined
  generation++
  controller?.abort()
  loading.value = false
}
function scheduleRefresh() {
  if (timer) clearTimeout(timer)
  timer = undefined
  if (props.nodeId && document.visibilityState === 'visible') timer = setTimeout(() => { void refreshNode() }, 60_000)
}
async function refreshNode() {
  if (!props.nodeId || document.visibilityState !== 'visible') return
  const current = ++generation
  controller?.abort()
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  try {
    const result = await getAdminNode(props.nodeId, signal, props.jobFilters)
    if (current === generation) node.value = result
  } catch (reason) {
    if (current === generation && !signal.aborted) error.value = reason instanceof Error ? reason.message : '节点诊断加载失败'
  } finally {
    if (current === generation) {
      loading.value = false
      scheduleRefresh()
    }
  }
}
watch(() => [props.nodeId, props.jobFilters?.hepjob_job_type, props.jobFilters?.hepjob_real_group], () => {
  stopRefresh()
  node.value = null
  error.value = ''
  void refreshNode()
}, { immediate: true })
function visibilityChanged() {
  stopRefresh()
  if (document.visibilityState === 'visible') void refreshNode()
}
onMounted(() => document.addEventListener('visibilitychange', visibilityChanged))
onUnmounted(() => {
  stopRefresh()
  document.removeEventListener('visibilitychange', visibilityChanged)
})
const diagnostics = computed(() => node.value ? [
  { key: 'rpc', title: '节点连接', diagnostic: node.value.diagnostics.rpc },
  { key: 'collectors', title: '采集器调度', diagnostic: node.value.diagnostics.collectors },
  { key: 'writers', title: '写入器', diagnostic: node.value.diagnostics.writers },
] : [])
const collectorRows = computed(() => collectorDiagnostics(node.value?.diagnostics.collectors.data))
const writerRows = computed(() => writerDiagnostics(node.value?.diagnostics.writers.data))
function operationLabel(kind: string): string {
  return ({ init: '初始化', deinit: '清理', callback: '回调', collect: '采集', write: '写入' } as Record<string, string>)[kind] ?? kind
}
function scopeLabel(scope: string): string {
  return ({ job: '作业', node: '节点', system: '系统', global: '全局' } as Record<string, string>)[scope] ?? (scope || '未知')
}
function gpuDescription(value: AdminNode): string {
  if (value.hardware.gpus == null) return '未知'
  return value.hardware.gpus.map(gpu => `${gpu.model || '未知型号'} × ${gpu.count}${gpu.memory_bytes != null ? `（${formatBytes(gpu.memory_bytes)}）` : ''}`).join('、') || '无 GPU（0）'
}
function time(value: string | null | undefined): string {
  return value ? new Date(value).toLocaleString('zh-CN') : '未知'
}
</script>

<style scoped>
h2 { margin-top: 0; }
.muted { color: var(--el-text-color-secondary); font-size: 13px; }
.diagnostic { border: 1px solid var(--el-border-color-lighter); padding: 12px; margin-bottom: 12px; border-radius: 8px; }
h4 { margin: 0 0 10px; display: flex; align-items: center; gap: 10px; }
h5 { display: flex; align-items: center; gap: 10px; font-size: 13px; margin: 14px 0 8px; }
.collector-performance + .collector-performance { border-top: 1px solid var(--el-border-color-lighter); margin-top: 16px; }
.raw-diagnostic { margin-top: 12px; font-size: 12px; }
.raw-diagnostic summary { color: var(--el-text-color-secondary); cursor: pointer; }
.diagnostic-error { color: var(--el-color-danger); overflow-wrap: anywhere; }
pre { max-height: 230px; overflow: auto; font-size: 12px; margin-bottom: 0; }
a { color: var(--el-color-primary); }
</style>
