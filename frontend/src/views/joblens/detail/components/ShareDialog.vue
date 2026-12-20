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
          Copy this text to the destination AI Agent: it contains only the task and links;
          the Agent will fetch the latest field definitions and notes through the links.
        </p>
        <el-alert
          type="warning"
          :closable="false"
          show-icon
          class="share-warning"
          title="The link embeds your access token"
          description="Anyone who obtains it can query data and trigger collection as you. Do not forward it publicly; to revoke access, revoke or rotate the token in Agent API."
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

import { getApiBaseUrl } from '@/api/runtimeConfig'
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
const guideUrl = ref('')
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
  return `${window.location.origin}${getApiBaseUrl()}`
})

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

/** 复制给 AI 的指令文本：只含任务、凭证提示与两个链接（流程与 stream 链接由 guide 承载） */
const shareText = computed(() => {
  if (!shareUrl.value) return ''
  return (
    `Analyze the resource usage of this HTC/HPC job (JobLens monitoring data, read-only).\n` +
    `Read the guide at the URL below and follow it.\n` +
    `Guide: ${guideUrl.value}\n` +
    `Job: ${shareUrl.value}\n` +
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
    guideUrl.value = ''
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
  guideUrl.value = ''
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
  guideUrl.value = `${apiBase.value}/agent/${data.token}/guide`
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
