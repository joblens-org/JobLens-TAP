<template>
  <!--
    ShareDialog - Job 数据分享弹窗
    打开时向后端创建（幂等）该 Job 的分享链接，展示可复制的 AI 指令文本。
    文本只含稳定骨架（任务一句 + 文档/数据链接 + 凭证提示）；
    字段口径等会演进的细节由链接指向的文档实时承载，避免前端硬编码过期。
  -->
  <el-dialog
    v-model="visible"
    title="Share for AI Analysis"
    width="640px"
    :close-on-click-modal="false"
  >
    <div v-loading="loading" class="share-dialog-body">
      <template v-if="shareUrl">
        <p class="share-hint">
          将这段文本复制给对方 AI Agent：它只含任务与链接，字段口径等说明
          Agent 会通过链接自行拉取最新版。
        </p>
        <el-input
          v-model="shareText"
          type="textarea"
          :rows="6"
          readonly
          data-testid="share-text"
          class="share-text"
        />
        <div class="share-actions">
          <el-button
            type="primary"
            data-testid="copy-share-btn"
            @click="handleCopy"
          >
            Copy
          </el-button>
          <span v-if="copied" class="copied-hint">Copied to clipboard</span>
        </div>
      </template>
      <el-empty
        v-else-if="!loading"
        description="Failed to create share link"
      />
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'

import { createJobShare } from '@/api/share'
import { showError } from '@/utils/errors'

const props = withDefaults(
  defineProps<{
    /** 弹窗可见性（v-model） */
    modelValue: boolean
    /** 集群名称 */
    clusterName?: string
    /** 作业 ID */
    jobId?: string | number | null
    /** 用户组（作为分享 token 的快照） */
    userGroups?: string[]
  }>(),
  {
    clusterName: '',
    jobId: null,
    userGroups: () => [],
  }
)

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
}>()

const loading = ref(false)
const shareUrl = ref('')
const introUrl = ref('')
const expiresAt = ref('')
const copied = ref(false)

/**
 * API 公网前缀由前端渲染：后端经 nginx 剥掉 /joblens 前缀反代，无法可靠还原
 * 公网 URL；浏览器是唯一可靠知道自身公网入口的一方。公式与 AgentApiDialog 一致。
 */
const apiBase = computed(() => {
  const base = import.meta.env.VITE_API_BASE_URL || '/joblens/api/v2'
  return `${window.location.origin}${base}`
})

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

/** 复制给 AI 的指令文本：只含稳定骨架（任务 + 链接 + 凭证提示），口径细节由链接文档实时承载 */
const shareText = computed(() => {
  if (!shareUrl.value) return ''
  return (
    `Analyze the resource usage of this HTC/HPC job (JobLens monitoring data, read-only).\n` +
    `Read the field-semantics doc first. Check availability, then consume the NDJSON stream incrementally in a narrow time window. Verify done.complete and truncated; missing done is a failure.\n` +
    `Docs: ${introUrl.value}\n` +
    `Stream: ${shareUrl.value}/stream\n` +
    `Availability: ${shareUrl.value}/availability\n` +
    `Legacy JSON (compatibility only): ${shareUrl.value}\n` +
    (expiresAt.value ? `Data link expires at ${expiresAt.value}. ` : '') +
    `Keep the links private.`
  )
})

async function loadShare(): Promise<void> {
  if (!props.jobId) return
  loading.value = true
  copied.value = false
  try {
    const data = await createJobShare({
      cluster_name: props.clusterName,
      job_id: String(props.jobId),
      user_groups: props.userGroups,
    })
    // URL 前端渲染（后端拼的 url 在反代后不可靠），token 才是后端权威输出
    shareUrl.value = `${apiBase.value}/share/${data.token}`
    introUrl.value = `${apiBase.value}/docs/data-intro`
    expiresAt.value = data.expires_at || ''
  } catch (err) {
    shareUrl.value = ''
    expiresAt.value = ''
    showError(err, 'Failed to create share link')
  } finally {
    loading.value = false
  }
}

watch(
  () => props.modelValue,
  (open) => {
    if (open) loadShare()
  }
)

async function handleCopy(): Promise<void> {
  const text = shareText.value
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
  } catch {
    const helper = document.createElement('textarea')
    helper.value = text
    document.body.appendChild(helper)
    helper.select()
    document.execCommand('copy')
    document.body.removeChild(helper)
  }
  copied.value = true
  ElMessage.success('Copied')
}
</script>

<style scoped>
.share-dialog-body {
  min-height: 120px;
}

.share-hint {
  margin: 0 0 var(--spacing-sm);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

.share-text :deep(textarea) {
  font-family: 'Courier New', monospace;
  font-size: var(--font-size-sm);
  line-height: 1.6;
}

.share-actions {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  margin-top: var(--spacing-md);
}

.copied-hint {
  color: var(--color-success);
  font-size: var(--font-size-sm);
}
</style>
