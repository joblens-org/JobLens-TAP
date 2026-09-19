<template>
  <!--
    ShareDialog - Job 数据分享弹窗
    统一令牌模型：分享文本直接内嵌用户访问令牌 + 作业路径构造链接（无服务端创建步骤）。
    令牌权限全集（查询/触发采集），弹窗须给出显著安全警告。
  -->
  <el-dialog
    v-model="visible"
    title="Share for AI Analysis"
    width="640px"
    :close-on-click-modal="false"
  >
    <div v-loading="loading" class="share-dialog-body">
      <template v-if="shareText">
        <p class="share-hint">
          将这段文本复制给对方 AI Agent：它只含任务与链接，字段口径等说明
          Agent 会通过链接自行拉取最新版。
        </p>
        <el-alert
          type="warning"
          :closable="false"
          show-icon
          class="share-warning"
          title="链接内嵌你的访问令牌"
          description="任何拿到它的人都能以你的身份查询数据并触发采集。请勿公开转发；如需撤回，请在 Agent API 中撤销或轮换令牌。"
        />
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
            :disabled="loading || rotating"
            @click="handleCopy"
          >
            Copy
          </el-button>
          <span v-if="copied" class="copied-hint">Copied to clipboard</span>
        </div>
      </template>
      <el-empty
        v-else-if="!loading"
        :description="emptyHint"
      />
      <div v-if="!loading" class="share-actions">
        <el-button
          :data-testid="tokenExists ? 'rotate-share-token-btn' : 'create-share-token-btn'"
          :loading="rotating"
          @click="handleTokenUpdate"
        >
          {{ tokenExists ? 'Rotate access token' : 'Create access token' }}
        </el-button>
      </div>
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'

import { getAgentToken, upsertAgentToken, type AgentTokenData } from '@/api/share'
import { showError } from '@/utils/errors'

const props = withDefaults(
  defineProps<{
    /** 弹窗可见性（v-model） */
    modelValue: boolean
    /** 集群名称 */
    clusterName?: string
    /** 作业 ID */
    jobId?: string | number | null
    /** 已废弃：令牌快照由服务端维护，保留 prop 以兼容既有调用方 */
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
const rotating = ref(false)
const tokenExists = ref(false)
let requestVersion = 0
const emptyHint = ref('Failed to build share link')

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
    (expiresAt.value ? `Access token expires at ${expiresAt.value}. ` : '') +
    `Keep the links private.`
  )
})

async function loadShare(): Promise<void> {
  if (!props.jobId) return
  const version = ++requestVersion
  loading.value = true
  copied.value = false
  emptyHint.value = 'Failed to build share link'
  try {
    const data = await getAgentToken()
    if (version === requestVersion) applyToken(data)
  } catch (err) {
    if (version !== requestVersion) return
    shareUrl.value = ''
    introUrl.value = ''
    expiresAt.value = ''
    showError(err, 'Failed to build share link')
  } finally {
    if (version === requestVersion) loading.value = false
  }
}

function applyToken(data: AgentTokenData | null): void {
  tokenExists.value = Boolean(data?.token)
  copied.value = false
  shareUrl.value = ''
  introUrl.value = ''
  expiresAt.value = ''
  if (!data?.token) {
    emptyHint.value = 'No access token yet. Create one to share this job.'
    return
  }
  if (data.revoked) {
    emptyHint.value = 'Access token revoked. Rotate it to generate working links.'
    return
  }
  const expiry = Date.parse(data.expires_at)
  if (!Number.isFinite(expiry) || expiry <= Date.now()) {
    emptyHint.value = 'Access token expired or invalid. Rotate it to generate working links.'
    return
  }
  const cluster = encodeURIComponent(props.clusterName)
  const job = encodeURIComponent(String(props.jobId))
  shareUrl.value = `${apiBase.value}/agent/${data.token}/jobs/${cluster}/${job}`
  introUrl.value = `${apiBase.value}/agent/${data.token}/data-intro`
  expiresAt.value = data.expires_at
}

async function handleTokenUpdate(): Promise<void> {
  if (rotating.value || loading.value) return
  rotating.value = true
  const version = ++requestVersion
  try {
    if (tokenExists.value) {
      await ElMessageBox.confirm(
        'Rotating invalidates ALL previously shared links and agents using this token immediately.',
        'Rotate access token',
        { type: 'warning', confirmButtonText: 'Rotate', cancelButtonText: 'Cancel' },
      )
    }
    const data = await upsertAgentToken()
    if (version !== requestVersion) return
    applyToken(data)
    ElMessage.success('Access token updated')
  } catch (err) {
    if (err !== 'cancel' && err !== 'close' && version === requestVersion) {
      showError(err, 'Failed to update access token')
    }
  } finally {
    rotating.value = false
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

.share-warning {
  margin-bottom: var(--spacing-sm);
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
