<template>
  <!--
    AccessCodesView - 分发密码管理（passwd 模式，仅管理员）
    功能：创建分发密码（指定权限/关联用户/TTL）、列表、吊销、修改管理员密码。
    明文密码只在创建响应中返回一次。
  -->
  <div class="access-codes-page">
    <div class="page-header">
      <h2>Access Codes</h2>
      <div class="header-actions">
        <el-button @click="showChangePassword = true">Change Admin Password</el-button>
        <el-button type="primary" @click="openCreateDialog">New Access Code</el-button>
      </div>
    </div>

    <el-alert
      v-if="createdCode"
      :title="`New password (shown only once): ${createdCode}`"
      type="success"
      show-icon
      :closable="true"
      class="code-alert"
      @close="createdCode = null"
    />

    <el-table :data="codes" v-loading="loading" empty-text="No access codes">
      <el-table-column prop="id" label="ID" width="60" />
      <el-table-column prop="label" label="Label" min-width="120" />
      <el-table-column label="Permissions" min-width="160">
        <template #default="{ row }">
          <el-tag v-for="p in row.permissions" :key="p" size="small" class="perm-tag">
            {{ p }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column prop="linked_username" label="Linked User" width="110">
        <template #default="{ row }">{{ row.linked_username || '-' }}</template>
      </el-table-column>
      <el-table-column label="Expires At" width="170">
        <template #default="{ row }">
          {{ row.expires_at ? new Date(row.expires_at * 1000).toLocaleString() : 'Never' }}
        </template>
      </el-table-column>
      <el-table-column label="Status" width="80">
        <template #default="{ row }">
          <el-tag :type="row.revoked ? 'info' : 'success'" size="small">
            {{ row.revoked ? 'Revoked' : 'Active' }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="Actions" width="90">
        <template #default="{ row }">
          <el-button
            v-if="!row.revoked"
            type="danger"
            size="small"
            text
            @click="handleRevoke(row)"
          >
            Revoke
          </el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="showCreate" title="New Access Code" width="420px">
      <el-form label-width="90px">
        <el-form-item label="Label">
          <el-input v-model="form.label" maxlength="64" placeholder="Purpose (optional)" />
        </el-form-item>
        <el-form-item label="Linked User">
          <el-input v-model="form.linked_username" maxlength="64" placeholder="Identity to display after login (optional)" />
        </el-form-item>
        <el-form-item label="Permissions">
          <el-checkbox-group v-model="form.permissions">
            <el-checkbox value="joblens:read">joblens:read (read-only)</el-checkbox>
            <el-checkbox value="joblens:user">joblens:user (user)</el-checkbox>
          </el-checkbox-group>
        </el-form-item>
        <el-form-item label="TTL">
          <el-input-number
            v-model="form.ttl_hours"
            :min="1"
            :max="8760"
            placeholder="Leave empty for permanent"
          />
          <span class="ttl-unit">hours (empty = permanent)</span>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="showCreate = false">Cancel</el-button>
        <el-button type="primary" :loading="creating" @click="handleCreate">Create</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="showChangePassword" title="Change Admin Password" width="400px">
      <el-form label-width="100px">
        <el-form-item label="Current Password">
          <el-input v-model="pwForm.current" type="password" show-password autocomplete="current-password" />
        </el-form-item>
        <el-form-item label="New Password">
          <el-input v-model="pwForm.next" type="password" show-password autocomplete="new-password" placeholder="At least 10 characters" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="showChangePassword = false">Cancel</el-button>
        <el-button type="primary" :loading="changingPw" @click="handleChangePassword">Confirm</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { getCsrfToken } from '@/api/auth'

interface AccessCode {
  id: number
  label: string
  permissions: string[]
  linked_username: string | null
  created_by: string
  created_at: number
  expires_at: number | null
  revoked: number
}

// 站点部署前缀（与 auth.ts 的 SITE_BASE 语义一致）
const SITE_BASE = import.meta.env.BASE_URL.replace(/\/$/, '')

const codes = ref<AccessCode[]>([])
const loading = ref(false)
const creating = ref(false)
const changingPw = ref(false)
const showCreate = ref(false)
const showChangePassword = ref(false)
const createdCode = ref<string | null>(null)

const form = reactive({
  label: '',
  linked_username: '',
  permissions: ['joblens:read'] as string[],
  ttl_hours: null as number | null,
})

const pwForm = reactive({ current: '', next: '' })

async function load() {
  loading.value = true
  try {
    const resp = await fetch(`${SITE_BASE}/auth/admin/access-codes`, {
      credentials: 'include',
    })
    if (!resp.ok) {
      ElMessage.error(`Failed to load: ${resp.status}`)
      return
    }
    codes.value = (await resp.json()).codes
  } finally {
    loading.value = false
  }
}

function openCreateDialog() {
  form.label = ''
  form.linked_username = ''
  form.permissions = ['joblens:read']
  form.ttl_hours = null
  createdCode.value = null
  showCreate.value = true
}

async function handleCreate() {
  creating.value = true
  try {
    const csrf = await getCsrfToken()
    const resp = await fetch(`${SITE_BASE}/auth/admin/access-codes`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
      credentials: 'include',
      body: JSON.stringify({
        label: form.label,
        permissions: form.permissions,
        linked_username: form.linked_username || null,
        ttl_hours: form.ttl_hours,
      }),
    })
    const data = await resp.json()
    if (!resp.ok) {
      ElMessage.error(data.detail ?? 'Failed to create')
      return
    }
    createdCode.value = data.code
    showCreate.value = false
    await load()
  } finally {
    creating.value = false
  }
}

async function handleRevoke(row: AccessCode) {
  try {
    await ElMessageBox.confirm(`Revoke #${row.id} (${row.label || 'No label'})?`, 'Confirm Revoke', {
      type: 'warning',
    })
  } catch {
    return
  }
  const csrf = await getCsrfToken()
  const resp = await fetch(`${SITE_BASE}/auth/admin/access-codes/${row.id}/revoke`, {
    method: 'POST',
    headers: { 'X-CSRF-Token': csrf },
    credentials: 'include',
  })
  if (!resp.ok) {
    ElMessage.error('Failed to revoke')
    return
  }
  ElMessage.success('Revoked')
  await load()
}

async function handleChangePassword() {
  if (pwForm.next.length < 10) {
    ElMessage.warning('Password must be at least 10 characters')
    return
  }
  changingPw.value = true
  try {
    const csrf = await getCsrfToken()
    const resp = await fetch(`${SITE_BASE}/auth/admin/password`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
      credentials: 'include',
      body: JSON.stringify({
        current_password: pwForm.current,
        new_password: pwForm.next,
      }),
    })
    const data = await resp.json()
    if (!resp.ok) {
      ElMessage.error(data.detail ?? 'Failed to update')
      return
    }
    ElMessage.success('Password updated. Please sign in again.')
    showChangePassword.value = false
    window.location.href = `${SITE_BASE}/login`
  } finally {
    changingPw.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.access-codes-page {
  padding: var(--spacing-lg, 24px);
  max-width: 1100px;
  margin: 0 auto;
}

.page-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: var(--spacing-md, 16px);
}

.page-header h2 {
  margin: 0;
}

.code-alert {
  margin-bottom: var(--spacing-md, 16px);
  font-weight: 600;
}

.perm-tag {
  margin-right: 4px;
}

.ttl-unit {
  margin-left: 8px;
  font-size: var(--font-size-sm, 12px);
  color: var(--text-color-secondary, #909399);
}
</style>
