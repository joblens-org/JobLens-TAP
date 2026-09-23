<template>
  <el-drawer :model-value="open" title="批量采集" size="min(1050px, 96vw)" @close="emit('close')">
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <div v-loading="loading">
      <template v-if="preview && !batch">
        <h3>提交前预览 · {{ preview.cluster_name }}</h3>
        <p>按作业的每个节点列出执行结果。范围外节点会跳过；已有冲突配置不会被修改。</p>
        <p>采集器：{{ previewCollectors.join('、') || '无可用采集器' }}</p>
        <BatchItems :items="preview.items" />
        <div class="submit-actions">
          <el-button type="primary" :loading="submitting" :disabled="!canSubmit" @click="submit">确认提交采集</el-button>
          <span class="muted">{{ request?.jobs.length ?? 0 }} 个作业；只有确认后才执行采集。</span>
        </div>
      </template>
      <template v-if="batch">
        <h3>批次 {{ batch.id }}</h3>
        <p class="batch-meta">{{ batch.cluster_name }} · 操作人 {{ batch.actor }} · {{ time(batch.created_at) }}</p>
        <el-tag data-testid="batch-status" :type="isBatchActive(batch.status) ? 'warning' : 'info'">{{ statusLabel(batch.status) }}</el-tag>
        <p class="muted">{{ isBatchActive(batch.status) ? '每 5 秒更新批次状态。已注册与已收到样本分别显示。' : '批次已停止更新，结果保存在服务器历史中。' }}</p>
        <BatchItems :items="batch.items" />
      </template>
      <h3>批次历史</h3>
      <el-button size="small" :loading="historyLoading" @click="loadHistory">刷新历史</el-button>
      <el-table :data="history" size="small" empty-text="暂无批次记录">
        <el-table-column label="批次" min-width="180"><template #default="{ row }"><el-button link type="primary" @click="openBatch(row.id)">{{ row.id }}</el-button></template></el-table-column>
        <el-table-column prop="cluster_name" label="集群" min-width="120" />
        <el-table-column prop="actor" label="操作人" width="100" />
        <el-table-column label="状态" width="120"><template #default="{ row }">{{ statusLabel(row.status) }}</template></el-table-column>
        <el-table-column label="创建时间" min-width="175"><template #default="{ row }">{{ time(row.created_at) }}</template></el-table-column>
      </el-table>
    </div>
  </el-drawer>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { createCollectionBatch, getCollectionBatch, getCollectionBatches, previewCollectionBatch, type BatchPreview, type BatchRequest, type CollectionBatch } from '@/api/admin'
import { createBatchKey, isBatchActive, statusLabel } from '@/domain/adminOverview'
import BatchItems from './BatchItems.vue'

const props = defineProps<{ open: boolean, request: BatchRequest | null }>()
const emit = defineEmits<{ close: [], submitted: [], 'submission-started': [] }>()
const preview = ref<BatchPreview | null>(null)
const batch = ref<CollectionBatch | null>(null)
const history = ref<CollectionBatch[]>([])
const loading = ref(false)
const historyLoading = ref(false)
const submitting = ref(false)
const error = ref('')
let generation = 0
let historyGeneration = 0
let submittedRequest: (BatchRequest & { idempotency_key: string }) | null = null
let timer: ReturnType<typeof setTimeout> | undefined
const previewCollectors = computed(() => [...new Set(preview.value?.items.flatMap(item => item.collectors) ?? [])])
const canSubmit = computed(() => Boolean(preview.value?.items.some(item => ['ready', 'queued'].includes(item.status)) && submittedRequest && !loading.value))

function stopPolling() {
  if (timer) clearTimeout(timer)
  timer = undefined
}
function schedulePoll(current: number) {
  stopPolling()
  if (!props.open || !batch.value || !isBatchActive(batch.value.status) || document.visibilityState !== 'visible') return
  timer = setTimeout(() => { void pollBatch(current) }, 5_000)
}
async function pollBatch(current: number) {
  if (!batch.value || current !== generation) return
  try {
    const result = await getCollectionBatch(batch.value.id)
    if (current !== generation) return
    batch.value = result
    error.value = ''
    if (!isBatchActive(result.status)) {
      await loadHistory()
      emit('submitted')
    }
  } catch (reason) {
    if (current === generation) error.value = reason instanceof Error ? reason.message : '批次状态加载失败'
  } finally {
    if (current === generation) schedulePoll(current)
  }
}
async function loadHistory() {
  const current = ++historyGeneration
  historyLoading.value = true
  try {
    const result = await getCollectionBatches()
    if (current === historyGeneration) history.value = result.items
  } catch (reason) {
    if (current === historyGeneration) error.value = reason instanceof Error ? reason.message : '批次历史加载失败'
  } finally {
    if (current === historyGeneration) historyLoading.value = false
  }
}
async function openBatch(id: string) {
  const current = ++generation
  stopPolling()
  loading.value = true
  error.value = ''
  preview.value = null
  try {
    const result = await getCollectionBatch(id)
    if (current !== generation) return
    batch.value = result
    schedulePoll(current)
  } catch (reason) {
    if (current === generation) error.value = reason instanceof Error ? reason.message : '批次加载失败'
  } finally {
    if (current === generation) loading.value = false
  }
}
async function submit() {
  if (!submittedRequest || !canSubmit.value || submitting.value) return
  const current = generation
  submitting.value = true
  emit('submission-started')
  error.value = ''
  try {
    const result = await createCollectionBatch(submittedRequest)
    if (current !== generation) return
    batch.value = result
    emit('submitted')
    void loadHistory()
    schedulePoll(current)
  } catch (reason) {
    if (current === generation) error.value = reason instanceof Error ? reason.message : '提交失败，可重试同一批次'
  } finally {
    if (current === generation) submitting.value = false
  }
}
watch(() => [props.open, props.request] as const, async ([open, request]) => {
  const current = ++generation
  stopPolling()
  error.value = ''
  loading.value = false
  submitting.value = false
  batch.value = null
  preview.value = null
  if (!open) return
  void loadHistory()
  if (!request) return
  submittedRequest = { cluster_name: request.cluster_name, jobs: request.jobs.map(job => ({ ...job })), idempotency_key: createBatchKey() }
  loading.value = true
  try {
    const result = await previewCollectionBatch(request)
    if (current === generation) preview.value = result
  } catch (reason) {
    if (current === generation) error.value = reason instanceof Error ? reason.message : '预览失败，请重新选择后重试'
  } finally {
    if (current === generation) loading.value = false
  }
}, { immediate: true })
function visibilityChanged() {
  if (document.visibilityState === 'visible') schedulePoll(generation)
  else stopPolling()
}
onMounted(() => document.addEventListener('visibilitychange', visibilityChanged))
onUnmounted(() => {
  generation++
  historyGeneration++
  stopPolling()
  document.removeEventListener('visibilitychange', visibilityChanged)
})
function time(value: string) { return new Date(value).toLocaleString('zh-CN') }
</script>

<style scoped>
h3 { margin-top: 24px; }
p { font-size: 13px; line-height: 1.7; }
.muted, .batch-meta { color: var(--el-text-color-secondary); }
.submit-actions { margin: 18px 0 28px; display: flex; align-items: center; flex-wrap: wrap; gap: 14px; }
</style>
