<template>
  <!--
    AgentApiDialog - 用户级 Agent Token 管理弹窗（JobList 页）
    token 查看/复制/轮换/撤销 + 面向 Agent 的一键提示词（内嵌 token 的指南链接）。
  -->
  <el-dialog
    v-model="visible"
    title="Agent API"
    width="720px"
    :close-on-click-modal="false"
  >
    <div v-loading="loading" class="agent-api-body">
      <section class="agent-section">
        <h4 class="section-title">Agent Token</h4>
        <template v-if="activeToken">
          <el-input
            :model-value="activeToken.token"
            readonly
            data-testid="agent-token-value"
          >
            <template #append>
              <el-button data-testid="copy-agent-token" @click="copyToken">Copy</el-button>
            </template>
          </el-input>
          <p class="expires">
            Expires at: {{ expiryView.label }}
            <el-tag
              v-if="expiryView.expiring"
              type="warning"
              size="small"
              effect="plain"
              class="expiry-warning"
            >
              expiring soon — Rotate to extend
            </el-tag>
          </p>
          <div class="token-actions">
            <el-button
              data-testid="rotate-agent-token"
              :loading="rotating"
              @click="handleRotate"
            >
              Rotate
            </el-button>
            <el-button
              type="danger"
              plain
              data-testid="revoke-agent-token"
              :loading="revoking"
              @click="handleRevoke"
            >
              Revoke
            </el-button>
          </div>
        </template>
        <template v-else>
          <p class="empty">No Agent Token yet. Create one to let an AI Agent trigger collection and fetch data.</p>
          <el-button
            type="primary"
            data-testid="create-agent-token"
            :loading="creating"
            @click="handleCreate"
          >
            Create
          </el-button>
        </template>
      </section>

      <section v-if="activeToken" class="agent-section">
        <h4 class="section-title">MCP · Online profiling</h4>
        <p class="usage-hint">
          Connect via Streamable HTTP. Use the Agent Token above as the bearer token
          to profile your running Condor jobs.
        </p>
        <el-input :model-value="mcpEndpoint" readonly data-testid="mcp-endpoint">
          <template #append>
            <el-button @click="copyEndpoint">Copy URL</el-button>
          </template>
        </el-input>
      </section>

      <section v-if="activeToken" class="agent-section">
        <h4 class="section-title">API Usage</h4>
        <p class="usage-hint">
          Paste this prompt into your AI Agent — the link carries the token and returns the full guide.
        </p>
        <el-input
          v-model="usageText"
          type="textarea"
          :rows="3"
          readonly
          data-testid="agent-usage-text"
          class="usage-text"
        />
        <div class="usage-actions">
          <el-button
            type="primary"
            plain
            data-testid="copy-agent-usage"
            @click="copyUsage"
          >
            Copy usage
          </el-button>
          <el-link
            type="primary"
            :href="guideUrl"
            target="_blank"
            rel="noopener"
            data-testid="agent-guide-link"
          >
            Open guide
          </el-link>
          <span v-if="copiedUsage" class="copied-hint">Copied to clipboard</span>
        </div>
      </section>
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'

import { getApiBaseUrl } from '@/api/runtimeConfig'
import {
  getAgentToken,
  revokeAgentToken,
  upsertAgentToken,
  type AgentTokenData,
} from '@/api/share'
import { showError } from '@/utils/errors'
import { tokenExpiry } from './tokenExpiry'

const props = withDefaults(
  defineProps<{
    /** 弹窗可见性（v-model） */
    modelValue: boolean
  }>(),
  {
    modelValue: false,
  }
)

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
}>()

const loading = ref(false)
const creating = ref(false)
const rotating = ref(false)
const revoking = ref(false)
const copiedUsage = ref(false)
const token = ref<AgentTokenData | null>(null)

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

/**
 * 有效 Agent Token：撤销或已过期的记录视为「无 token」，UI 回到空态。
 * 后端 GET 会返回撤销行（计划契约），故在此过滤。
 */
const activeToken = computed<AgentTokenData | null>(() => {
  const current = token.value
  if (!current || current.revoked) return null
  if (current.expires_at && new Date(current.expires_at).getTime() <= Date.now()) return null
  return current
})

/** 到期视图：本地时间 + 相对描述；临期（≤7 天）附警示（过期 token 由 activeToken 过滤为空态） */
const expiryView = computed(() => tokenExpiry(activeToken.value?.expires_at ?? '', new Date()))

/** API 公共前缀（运行时注入，缺省 /joblens/api/v2，经 nginx 同源反代） */
const apiBase = computed(() => {
  return `${window.location.origin}${getApiBaseUrl()}`
})

const mcpEndpoint = computed(() => `${apiBase.value}/joblens/mcp`)

/** Agent 使用指南链接：token 内嵌于路径，访问即校验合法性 */
const guideUrl = computed(() => {
  const t = activeToken.value?.token ?? '<token>'
  return `${apiBase.value}/agent/${t}/guide`
})

const usageText = computed(
  () =>
    'Set up JobLens Agent access for me: read the guide at the URL below and follow it.\n' +
    'Prefer the share response stream_url for incremental NDJSON reads; check availability first, use narrow windows, and verify complete done before analysis. Do not poll full JSON data.\n' +
    'The URL embeds my access credential - keep it private.\n' +
    `Guide: ${guideUrl.value}`
)

async function loadToken(): Promise<void> {
  loading.value = true
  copiedUsage.value = false
  try {
    token.value = await getAgentToken()
  } catch (err) {
    showError(err, 'Failed to load agent token')
  } finally {
    loading.value = false
  }
}

watch(
  () => props.modelValue,
  (open) => {
    if (open) loadToken()
  }
)

async function handleCreate(): Promise<void> {
  creating.value = true
  try {
    token.value = await upsertAgentToken()
    ElMessage.success('Agent token created')
  } catch (err) {
    showError(err, 'Failed to create agent token')
  } finally {
    creating.value = false
  }
}

async function handleRotate(): Promise<void> {
  try {
    await ElMessageBox.confirm(
      'Rotate the Agent Token? The previous token will stop working immediately.',
      'Confirm Rotate',
      { type: 'warning' }
    )
  } catch {
    return
  }
  rotating.value = true
  try {
    token.value = await upsertAgentToken()
    ElMessage.success('Agent token rotated')
  } catch (err) {
    showError(err, 'Failed to rotate agent token')
  } finally {
    rotating.value = false
  }
}

async function handleRevoke(): Promise<void> {
  try {
    await ElMessageBox.confirm(
      'Revoke the Agent Token? All agents using it will lose access.',
      'Confirm Revoke',
      { type: 'warning' }
    )
  } catch {
    return
  }
  revoking.value = true
  try {
    await revokeAgentToken()
    token.value = await getAgentToken()
    ElMessage.success('Agent token revoked')
  } catch (err) {
    showError(err, 'Failed to revoke agent token')
  } finally {
    revoking.value = false
  }
}

async function writeClipboard(text: string): Promise<void> {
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
}

async function copyToken(): Promise<void> {
  if (!token.value) return
  await writeClipboard(token.value.token)
  ElMessage.success('Token copied')
}

async function copyEndpoint(): Promise<void> {
  await writeClipboard(mcpEndpoint.value)
  ElMessage.success('MCP URL copied')
}

async function copyUsage(): Promise<void> {
  await writeClipboard(usageText.value)
  copiedUsage.value = true
  ElMessage.success('Copied')
}
</script>

<style scoped>
.agent-api-body {
  min-height: 120px;
}

.agent-section + .agent-section {
  margin-top: var(--spacing-lg);
  padding-top: var(--spacing-md);
  border-top: 1px solid var(--border-color-lighter);
}

.section-title {
  margin: 0 0 var(--spacing-sm);
  font-size: var(--font-size-md);
  color: var(--text-color-primary);
}

.expires {
  margin: var(--spacing-sm) 0;
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

.expiry-warning {
  margin-left: var(--spacing-xs);
}

.empty {
  margin: 0 0 var(--spacing-sm);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

.usage-hint {
  margin: 0 0 var(--spacing-sm);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

.token-actions,
.usage-actions {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  margin-top: var(--spacing-sm);
}

.usage-text :deep(textarea) {
  font-family: 'Courier New', monospace;
  font-size: var(--font-size-sm);
  line-height: 1.6;
}

.copied-hint {
  color: var(--color-success);
  font-size: var(--font-size-sm);
}
</style>
